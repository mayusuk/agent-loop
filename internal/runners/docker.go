package runners

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// The scripts a docker run copies into its containers (work plan #164 D1,
// D5). They need node, which the base image has.
//
//go:embed dockerfiles
var dockerFiles embed.FS

const (
	// ContainerDir is the run's directory inside the handler container and
	// the egress proxy: the scripts, the temp directory, HOME and the
	// credential relay's socket (work plan #164 D6).
	ContainerDir = "/tmp/agent-loop"
	// RunLabel labels a run's containers with its run ID (work plan #164
	// D7, D11).
	RunLabel = "dev.agent-loop.run"
	// WorkerLabel labels a run's containers with the name of the worker
	// that made them, for the sweep of what a crashed worker left (work
	// plan #207 D1).
	WorkerLabel = "dev.agent-loop.worker"
	// EgressPort is the egress proxy's port on the proxy container's
	// loopback, and the tunnel's port on the handler container's loopback
	// (work plan #164 D5).
	EgressPort = 3128
	// DockerReachTimeout bounds the daemon check.
	DockerReachTimeout = 10 * time.Second
)

// ProxyEnv are the variables a docker run's handler gets that name the
// egress tunnel on its loopback (work plan #164 D5). The runner's values win
// over the run's env.
var ProxyEnv = []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"}

// NoProxyEnv are the variables that keep loopback off the proxy, and
// NoProxy their value (work plan #164 D5).
var NoProxyEnv = []string{"NO_PROXY", "no_proxy"}

// NoProxy is the value of NoProxyEnv.
const NoProxy = "localhost,127.0.0.1,::1"

// SandboxEnv names the environment variable that tells a handler which
// sandbox it runs in, when that sandbox isn't the Claude sandbox. Only the
// docker runner sets it, to SandboxDocker: the container is the sandbox, so
// an agent may skip permissions there (TECHNICAL-SPEC §7.2, INTEGRATION-SPEC
// §3.1, work plan #206 D1).
const SandboxEnv = "AGENT_LOOP_SANDBOX"

// SandboxDocker is SandboxEnv's value in a docker run.
const SandboxDocker = "docker"

var (
	containerTmp  = ContainerDir + "/tmp"
	containerHome = ContainerDir + "/home"
	containerSock = ContainerDir + "/git.sock"
	tunnelReady   = ContainerDir + "/tunnel.ready"
	nameRE        = regexp.MustCompile(`[^A-Za-z0-9_.-]`)
)

// Docker is the v0.2 `docker` runner (TECHNICAL-SPEC T8–T10, §7.2, §7.3):
// one container per run from the stage's image, with only the run's tree
// and a per-run input and result directory mounted, with no network but
// loopback, whose only way out is a tunnel to an egress proxy that allows the
// allowlist.
type Docker struct {
	// Command is the docker CLI. Empty means "docker".
	Command []string
	// Redactor masks the run's tokens in its log. Nil makes one per run.
	Redactor *secrets.Redactor
	// TempRoot holds the runs' input and result directories. Empty means
	// os.TempDir(). Docker must be able to mount it.
	TempRoot string
	// PassEnv names more worker environment variables a handler gets, for
	// example an API key its agent needs. Their values reach it as the read
	// token does, never in the container's env (work plan #164 D2).
	PassEnv []string
	// KillGrace is the time between `docker kill -s TERM` and `docker kill`.
	// Zero means DefaultKillGrace.
	KillGrace time.Duration
	// User is the container's uid:gid. Empty means the worker's (D6).
	User string
	// Getenv reads the worker's environment. Nil means os.LookupEnv.
	Getenv func(string) (string, bool)
	// Worker is the worker's name. Every container a run makes carries it
	// as WorkerLabel, and Sweep removes only those of a dead process (work plan #207 D1, D5).
	// Empty labels nothing, and Sweep does nothing.
	Worker string
	// StateDir holds the instance lock files (work plan #207 D5). Empty
	// means a per-user state directory.
	StateDir string
	// Logger gets the stops and removals that failed. Nil means
	// slog.Default().
	Logger *slog.Logger

	mu       sync.Mutex
	instance string // this process's instance ID, once Worker is set and a run or sweep needs it
	// afterCreate, if set, runs between creating and locking the instance
	// file; tests use it to run a sweep in that window.
	afterCreate func(path string)
	lockPath    string         // the lock file's path, for Close
	lockFile    *os.File       // holds the instance's flock
	active      map[string]int // run IDs this runner is running now, with a count

	// proxyWait is how long the egress proxy has to start. Zero means
	// ProxyStartLimit. Tests shorten it.
	proxyWait time.Duration
	// after starts the timers of a run's time limit and of its stop. Nil
	// means time.After. Tests use it to see what the runner waits for.
	after func(time.Duration) <-chan time.Time
	// limits is how long a bounded docker call with these arguments may take.
	// Nil means CallLimit. Tests shorten it for a call that hangs.
	limits func(args []string) time.Duration

	// building holds, for each environment image being built, a channel
	// that is closed when its build ends (TECHNICAL-SPEC §7.2 "When it is
	// built").
	building map[string]chan struct{}
}

// killWait is how long after SIGKILL the runner waits for the attached
// docker CLI to end before it kills the CLI itself.
const killWait = supervisorMargin + 10*time.Second

// pipeWait is how long after a docker CLI ends or is stopped the runner
// waits for its output to close. A `docker` that is a wrapper script leaves
// the real CLI holding it when the script is killed, and a hung one would
// otherwise hold up SIGKILL and the removal.
const pipeWait = time.Second

// ProxyStartLimit is how long a run's egress proxy has to listen before
// the run fails (work plan #164 D12).
const ProxyStartLimit = 15 * time.Second

var _ ports.Runner = (*Docker)(nil)

// DockerReachable reports whether the Docker daemon answers `docker
// version` within DockerReachTimeout (work plan #164 D9).
func DockerReachable(ctx context.Context, command []string) bool {
	return DockerVersion(ctx, command) != ""
}

// DockerVersion is the Docker daemon's version (`docker version`), or ""
// when it doesn't answer within DockerReachTimeout.
func DockerVersion(ctx context.Context, command []string) string {
	ctx, cancel := context.WithTimeout(ctx, DockerReachTimeout)
	defer cancel()
	d := &Docker{Command: command}
	out, err := d.docker(ctx, nil, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// MinEnvironmentDocker is the oldest Docker Engine major version whose own
// Dockerfile frontend knows here-documents, as the base rule's check does
// (TECHNICAL-SPEC §7.2 "The frontend").
const MinEnvironmentDocker = 23

// DockerBuildsEnvironments reports whether a daemon of this version may
// build a project environment. A version it can't read is refused: an older
// daemon could build a FROM that the base rule read as text.
func DockerBuildsEnvironments(version string) bool {
	major, _, _ := strings.Cut(version, ".")
	n, err := strconv.Atoi(major)
	return err == nil && n >= MinEnvironmentDocker
}

// BaseLabel is the label the base image and every image built on it carry
// (TECHNICAL-SPEC §7.2 "The label check").
const BaseLabel = "dev.agent-loop.base"

// DockerImageBaseLabel is the BaseLabel of a local image, "" when it has
// none. The error says why the image couldn't be read.
func DockerImageBaseLabel(ctx context.Context, command []string, image string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, DockerReachTimeout)
	defer cancel()
	d := &Docker{Command: command}
	out, err := d.docker(ctx, nil, "image", "inspect", "--format", `{{index .Config.Labels "`+BaseLabel+`"}}`, image)
	return strings.TrimSpace(out), err
}

// DockerImagePresent reports whether the image is in the local Docker
// store (`docker image inspect`).
func DockerImagePresent(ctx context.Context, command []string, image string) bool {
	ctx, cancel := context.WithTimeout(ctx, DockerReachTimeout)
	defer cancel()
	d := &Docker{Command: command}
	_, err := d.docker(ctx, nil, "image", "inspect", "--format", "{{.Id}}", image)
	return err == nil
}

// runPaths are one docker run's names and paths.
type runPaths struct {
	run                string // the run's ID
	name, proxy        string
	ioDir              string // the mounted input and result directory (D3)
	input, result, out string // in ioDir
}

// Run runs the handler in a container and waits for it to end or for its
// time limit, as Local.Run does: the outcome says TimedOut when the limit
// stopped it, and ctx's error is returned when ctx ended first. The
// containers are removed after every run.
func (d *Docker) Run(ctx context.Context, s ports.RunSpec) (out ports.RunOutcome, err error) {
	if err := d.check(s); err != nil {
		return ports.RunOutcome{}, err
	}
	defer d.track(s.RunID)()
	if d.Worker != "" {
		// Open took the lock at worker start (D7); never run without the label.
		if _, err := d.held(); err != nil {
			return ports.RunOutcome{}, err
		}
	}
	logf, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return ports.RunOutcome{}, fmt.Errorf("run log: %w", err)
	}
	defer logf.Close()
	red := d.Redactor
	if red == nil {
		red = secrets.NewRedactor()
	}
	rw := red.Writer(logf)
	defer rw.Flush()
	log := &lockedWriter{w: rw}

	if !s.Check {
		if err := os.MkdirAll(s.OutDir, 0o700); err != nil {
			return ports.RunOutcome{}, err
		}
		// A result left from an earlier run must never be read as this one's.
		if err := os.Remove(s.ResultPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ports.RunOutcome{}, err
		}
	}
	if err := d.requireBase(ctx, s.Image, log); err != nil {
		fmt.Fprintf(log, "agent-loop: %v\n", err)
		return ports.RunOutcome{}, err
	}
	p, err := d.ioDir(s)
	if err != nil {
		return ports.RunOutcome{}, err
	}
	defer removeRunDir(p.ioDir)

	cfgEnv, secretEnv, err := d.env(ctx, s, p, red)
	if err != nil {
		return ports.RunOutcome{}, err
	}
	if err := prepareTree(ctx, s.Dir.Path, !s.Check); err != nil {
		return ports.RunOutcome{}, err
	}

	restore, err := keepGitDir(s.Dir.Path)
	if err != nil {
		return ports.RunOutcome{}, err
	}

	// Whatever happens, the run's containers go (D8). A
	// leftover with the same names from an earlier try goes first.
	d.remove(p)
	defer func() {
		d.remove(p)
		// The containers are gone. The worker runs git in the tree next, so a
		// tree that can't be restored fails the run.
		if e := restore(); e != nil && err == nil {
			out, err = ports.RunOutcome{}, e
		}
	}()
	if err := d.createProxy(ctx, s, p); err != nil {
		return ports.RunOutcome{}, err
	}
	if err := d.createHandler(ctx, s, p, cfgEnv, secretEnv); err != nil {
		return ports.RunOutcome{}, err
	}
	if s.Check {
		out, err := d.start(ctx, s, p, nil, log)
		if err == nil && !out.TimedOut {
			out.ExitCode, err = d.checkExit(ctx, p.name)
		}
		if err != nil {
			fmt.Fprintf(log, "agent-loop: %v\n", err)
		}
		return out, err
	}
	answers := newCredAnswers(context.WithoutCancel(ctx), s.RepoURL, s.Push, red)
	res, runErr := d.start(ctx, s, p, &answers, log)
	if err := copyBack(p, s); err != nil && runErr == nil {
		fmt.Fprintf(log, "agent-loop: copying the run's result back: %v\n", err)
	}
	return res, runErr
}

// checkExit is the exit code of an environment check's command, read from the
// container: the attached CLI also fails when the daemon does. An error means
// that the command didn't run to its end, or not at all.
func (d *Docker) checkExit(ctx context.Context, name string) (int, error) {
	out, err := d.dockerBounded(ctx, "inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", name)
	if err != nil {
		return 0, err
	}
	status, code, _ := strings.Cut(out, " ")
	n, err := strconv.Atoi(code)
	if err != nil || status != "exited" {
		return 0, fmt.Errorf("runner: the environment check's container didn't run to its end: %s", out)
	}
	if n == 125 {
		// The entry script's own failure, unless the command had started.
		if _, err := d.dockerBounded(ctx, "cp", name+":"+checkStarted, "-"); err != nil {
			return 0, fmt.Errorf("runner: the environment check's command wasn't started: %w", err)
		}
	}
	return n, nil
}

// checkStarted is the mark that check.sh leaves right before the command.
const checkStarted = ContainerDir + "/started"

// check validates the spec.
func (d *Docker) check(s ports.RunSpec) error {
	if s.Runner != profile.RunnerDocker {
		return fmt.Errorf("runner: the docker runner can't run a stage with runner %q", s.Runner)
	}
	if s.Image == "" {
		return errors.New("runner: a docker run needs an image")
	}
	if len(s.Command) == 0 {
		return errors.New("runner: empty command")
	}
	paths := map[string]string{"workspace": s.Dir.Path, "log": s.LogPath}
	if !s.Check {
		paths["input"], paths["result"], paths["out dir"] = s.InputPath, s.ResultPath, s.OutDir
	}
	for name, p := range paths {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("runner: %s path %q is not absolute", name, p)
		}
	}
	if !mountable(s.Dir.Path) {
		return fmt.Errorf("runner: workspace path %q can't be mounted", s.Dir.Path)
	}
	if s.TimeLimit <= 0 {
		return errors.New("runner: no time limit")
	}
	if u, _, _ := strings.Cut(d.user(), ":"); u == "0" || u == "root" {
		return errors.New("runner: the docker runner won't run a handler as root; run the worker as a non-root user")
	}
	if len(allowed(s.Egress)) == 0 {
		return errors.New("runner: the egress allowlist is empty")
	}
	return nil
}

// mountable reports whether p can be named in a --mount option.
func mountable(p string) bool { return !strings.ContainsAny(p, ",\"\n\x00") }

func (d *Docker) cmd() []string {
	if len(d.Command) > 0 {
		return d.Command
	}
	return []string{"docker"}
}

func (d *Docker) getenv(k string) (string, bool) {
	if d.Getenv != nil {
		return d.Getenv(k)
	}
	return os.LookupEnv(k)
}

func (d *Docker) user() string {
	if d.User != "" {
		return d.User
	}
	return fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
}

// owner is the uid and gid of the files copied into a container.
func (d *Docker) owner() (int, int) {
	u, g, _ := strings.Cut(d.user(), ":")
	uid, err1 := strconv.Atoi(u)
	gid, err2 := strconv.Atoi(g)
	if err1 != nil || err2 != nil {
		return os.Getuid(), os.Getgid()
	}
	return uid, gid
}

// dockerEnv is the docker CLI's environment: the worker's, without its
// env/file secrets. Nothing in it reaches a container.
func dockerEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AGENT_LOOP_SECRET_") {
			env = append(env, kv)
		}
	}
	return env
}

// docker runs the docker CLI and returns its trimmed stdout.
func (d *Docker) docker(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	return d.dockerIn(ctx, dockerEnv(), stdin, args...)
}

// dockerIn is docker with the CLI's environment given.
func (d *Docker) dockerIn(ctx context.Context, env []string, stdin io.Reader, args ...string) (string, error) {
	c := d.cmd()
	cmd := exec.CommandContext(ctx, c[0], slices.Concat(c[1:], args)...)
	cmd.Env = env
	cmd.Stdin = stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = pipeWait
	// ErrWaitDelay: the call itself succeeded, but something it started
	// still holds its output.
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", fmt.Errorf("runner: docker %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// CallLimit is how long one docker call may take that stops or removes a run's
// containers, or belongs to a sweep. A daemon that never answers then fails
// that call, and the worker goes on (work plan #596 D1).
const CallLimit = time.Minute

func (d *Docker) limit(args []string) time.Duration {
	if d.limits != nil {
		return d.limits(args)
	}
	return CallLimit
}

// dockerBounded is docker with a time limit of its own, and an error that
// says so when the limit, and not ctx, ended the call.
func (d *Docker) dockerBounded(ctx context.Context, args ...string) (string, error) {
	limit := d.limit(args)
	lctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := d.docker(lctx, nil, args...)
	if err != nil && ctx.Err() == nil && lctx.Err() != nil {
		return "", noAnswer(args[0], limit)
	}
	return out, err
}

func noAnswer(call string, limit time.Duration) error {
	return fmt.Errorf("runner: docker %s: no answer within %s", call, limit)
}

// logFailed logs a stop or removal that failed, with the run and its
// containers (work plan #596 D2). One that failed only because the
// containers are gone already, or a kill of one that has stopped, did its job
// (D3).
func (d *Docker) logFailed(call, run string, err error, containers ...string) {
	fine := []string{"No such container"}
	if strings.HasPrefix(call, "docker kill") {
		fine = append(fine, "is not running")
	}
	if err == nil || onlySays(err, fine...) {
		return
	}
	l := d.Logger
	if l == nil {
		l = slog.Default()
	}
	l.Warn(call+" failed", "run_id", run, "container", strings.Join(containers, " "), "error", err)
}

// onlySays reports whether every line of a docker call's error has one of
// these texts.
func onlySays(err error, texts ...string) bool {
	for _, line := range strings.Split(err.Error(), "\n") {
		if !slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(line, t) }) {
			return false
		}
	}
	return true
}

// ioDir makes the run's input and result directory (D3): a copy of
// input.json, an empty out directory, and the result path.
func (d *Docker) ioDir(s ports.RunSpec) (runPaths, error) {
	name := "al-" + nameRE.ReplaceAllString(s.RunID, "-")
	p := runPaths{run: s.RunID, name: name, proxy: name + "-egress"}
	if s.Check {
		return p, nil // it has no input and no result
	}
	dir, err := os.MkdirTemp(d.TempRoot, instanceDirs(runDirs, d.instanceID())+"*")
	if err != nil {
		return p, err
	}
	if p.ioDir, err = filepath.EvalSymlinks(dir); err != nil {
		removeRunDir(dir)
		return p, err
	}
	fail := func(err error) (runPaths, error) {
		removeRunDir(p.ioDir)
		return p, err
	}
	if !mountable(p.ioDir) {
		return fail(fmt.Errorf("runner: temp path %q can't be mounted", p.ioDir))
	}
	p.input = filepath.Join(p.ioDir, "input.json")
	p.result = filepath.Join(p.ioDir, "result.json")
	p.out = filepath.Join(p.ioDir, "out")
	in, err := os.ReadFile(s.InputPath)
	if err != nil {
		return fail(fmt.Errorf("runner: input: %w", err))
	}
	if err := os.WriteFile(p.input, in, 0o400); err != nil {
		return fail(err)
	}
	for _, f := range s.InputFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			return fail(fmt.Errorf("runner: input: %w", err))
		}
		if err := os.WriteFile(filepath.Join(p.ioDir, filepath.Base(f)), b, 0o400); err != nil {
			return fail(err)
		}
	}
	if err := os.Mkdir(p.out, 0o700); err != nil {
		return fail(err)
	}
	return p, nil
}

// env builds the handler container's configured environment, which holds
// no secret, and the secrets file's variables: the read token and the
// passed-on worker variables (D2, D6).
func (d *Docker) env(ctx context.Context, s ports.RunSpec, p runPaths, red *secrets.Redactor) (cfg, secret []string, err error) {
	vars := map[string]string{}
	passed := map[string]string{}
	for _, k := range d.PassEnv {
		if s.Check {
			break // the commit's own code gets nothing of the worker's
		}
		if err := allowedName(k); err != nil {
			return nil, nil, fmt.Errorf("runner: PassEnv: %w", err)
		}
		if v, ok := d.getenv(k); ok {
			passed[k] = v
		}
	}
	for k, v := range s.Env {
		if err := allowedName(k); err != nil {
			return nil, nil, fmt.Errorf("runner: RunSpec.Env: %w", err)
		}
		vars[k] = v
	}
	// The stage's agent secrets go in the secrets file, like the read
	// token, so they never reach `docker inspect` (TECHNICAL-SPEC §7.3).
	for k, v := range s.AgentEnv {
		if err := allowedName(k); err != nil {
			return nil, nil, fmt.Errorf("runner: agent secret: %w", err)
		}
		if _, dup := s.Env[k]; dup || slices.Contains(d.PassEnv, k) {
			return nil, nil, agentSecretConflict(k)
		}
		if strings.TrimSpace(v) == "" {
			return nil, nil, errBlankAgentSecret(k)
		}
		red.Add(v, time.Time{})
		passed[k] = v
	}
	set := func(k string) bool {
		_, a := vars[k]
		_, b := passed[k]
		return a || b
	}
	for k, sub := range ToolCaches {
		if !set(k) {
			vars[k] = containerTmp + "/" + sub
		}
	}
	for _, k := range s.Caches {
		if err := CheckCacheName(k); err != nil {
			return nil, nil, fmt.Errorf("runner: caches: %w", err)
		}
		if !set(k) {
			vars[k] = containerTmp + "/" + ProfileCachesDir + "/" + k
		}
	}
	if !set("HOME") {
		vars["HOME"] = containerHome
	}
	if !s.Check {
		vars["AGENT_LOOP_INPUT"] = p.input
		vars["AGENT_LOOP_RESULT"] = p.result
		vars["AGENT_LOOP_OUT"] = p.out
		vars["AGENT_LOOP_CONTRACT"] = contract.Version
		vars[SandboxEnv] = SandboxDocker
	}
	vars["TMPDIR"] = containerTmp
	vars["GIT_TERMINAL_PROMPT"] = "0"
	for _, k := range ProxyEnv {
		vars[k] = fmt.Sprintf("http://127.0.0.1:%d", EgressPort)
	}
	for _, k := range NoProxyEnv {
		vars[k] = NoProxy
	}
	if a := s.Author; a != (ports.Signature{}) {
		vars["GIT_AUTHOR_NAME"], vars["GIT_AUTHOR_EMAIL"] = a.Name, a.Email
		vars["GIT_COMMITTER_NAME"], vars["GIT_COMMITTER_EMAIL"] = a.Name, a.Email
		vars["GIT_CONFIG_GLOBAL"] = ContainerDir + "/gitconfig"
		vars["GIT_CONFIG_NOSYSTEM"] = "1"
	}
	for k, v := range vars {
		if strings.ContainsAny(k+v, "\n\x00") {
			return nil, nil, fmt.Errorf("runner: variable %s has a newline", k)
		}
		cfg = append(cfg, k+"="+v)
	}
	slices.Sort(cfg)

	if s.Read != nil {
		tok, err := s.Read.Token(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("runner: read token: %w", err)
		}
		red.Add(tok.Secret(), tok.ExpiresAt)
		passed["GH_TOKEN"] = tok.Secret()
	}
	for k, v := range passed {
		secret = append(secret, "export "+k+"="+shellQuote(v))
	}
	slices.Sort(secret)
	return cfg, secret, nil
}

// prepareTree makes the run's clone self-contained, since the cache its
// objects come from isn't mounted, and points its credential helper at the
// container's client (D4), or at none.
func prepareTree(ctx context.Context, dir string, credentials bool) error {
	gitDir := filepath.Join(dir, ".git")
	alt := filepath.Join(gitDir, "objects", "info", "alternates")
	if _, err := os.Stat(alt); err == nil {
		if _, err := gitIn(ctx, dir, "repack", "-a", "-d", "-q"); err != nil {
			return err
		}
		if err := os.Remove(alt); err != nil {
			return err
		}
	}
	if !credentials {
		return clearCredentialHelper(ctx, dir)
	}
	return setCredentialHelper(ctx, dir, "!node "+ContainerDir+"/credential.js "+containerSock)
}

// keepGitDir remembers the git config of the run's tree in dir. restore puts it
// back after the run, so that git on the host works with the config that the
// worker made: it also removes hooks, a worktree's config, and pointers to
// another git directory or object store, none of which prepareTree leaves (work
// plan #689 D9).
func keepGitDir(dir string) (restore func() error, err error) {
	config, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		return nil, fmt.Errorf("runner: git config: %w", err)
	}
	return func() error {
		// A root, so that every path stays in the tree.
		root, err := os.OpenRoot(dir)
		if err != nil {
			return fmt.Errorf("runner: the run's tree: %w", err)
		}
		defer root.Close()
		for _, d := range []string{".git", ".git/objects", ".git/objects/info"} {
			fi, err := root.Lstat(d)
			if errors.Is(err, os.ErrNotExist) && d == ".git/objects/info" {
				continue
			}
			if err != nil {
				return fmt.Errorf("runner: the run's tree: %w", err)
			}
			if !fi.IsDir() {
				return fmt.Errorf("runner: the run replaced %s in its tree", d)
			}
		}
		for _, f := range []string{"config", "config.worktree", "hooks", "commondir", "gitdir", "objects/info/alternates", "objects/info/http-alternates"} {
			if err := root.RemoveAll(".git/" + f); err != nil {
				return fmt.Errorf("runner: the run's tree: %w", err)
			}
		}
		if err := root.WriteFile(".git/config", config, 0o600); err != nil {
			return fmt.Errorf("runner: the run's tree: %w", err)
		}
		return nil
	}, nil
}

// commonFlags are the flags of each of a run's containers (D7). An image is
// never pulled here: its labels were read before (work plan #516 D4).
func (d *Docker) commonFlags(runID, name string) []string {
	labels := []string{"--label", RunLabel + "=" + runID}
	if d.Worker != "" {
		labels = append(labels, "--label", WorkerLabel+"="+d.Worker)
		d.mu.Lock()
		if d.instance != "" {
			labels = append(labels, "--label", InstanceLabel+"="+d.instance)
		}
		d.mu.Unlock()
	}
	return append([]string{"--name", name, "--pull", "never"}, append(labels, []string{
		"--user", d.user(), "--init", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--log-driver", "none",
	}...)...)
}

// createProxy creates the run's egress proxy on the default bridge, the
// only container of the run with a network, and starts it (D5).
func (d *Docker) createProxy(ctx context.Context, s ports.RunSpec, p runPaths) error {
	args := slices.Concat([]string{"create"}, d.commonFlags(s.RunID, p.proxy),
		[]string{"--network", "bridge", "--entrypoint", "node", s.Image, ContainerDir + "/egress.js", ContainerDir + "/egress.json"})
	if _, err := d.docker(ctx, nil, args...); err != nil {
		return err
	}
	cfg, err := json.Marshal(map[string]any{
		"port": EgressPort, "allow": allowed(s.Egress), "deny": LoopbackDomains, "ready": ContainerDir + "/ready",
	})
	if err != nil {
		return err
	}
	if err := d.copyIn(ctx, p.proxy, map[string]file{"egress.js": script("egress.js"), "egress.json": {data: cfg, mode: 0o400}, "tunnel.js": script("tunnel.js")}); err != nil {
		return err
	}
	if _, err := d.docker(ctx, nil, "start", p.proxy); err != nil {
		return err
	}
	// The handler's first request mustn't come before the proxy listens.
	return d.waitProxy(ctx, p.proxy)
}

// waitProxy waits until the egress proxy in the container listens.
func (d *Docker) waitProxy(ctx context.Context, container string) error {
	wait := d.proxyWait
	if wait <= 0 {
		wait = ProxyStartLimit
	}
	deadline := time.Now().Add(wait)
	for {
		_, err := d.docker(ctx, nil, "exec", container, "test", "-e", ContainerDir+"/ready")
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("runner: the egress proxy didn't start: %w", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// createHandler creates the handler's container with no network but
// loopback (D5) and only the run's tree and its input and result directory
// mounted (T8), and copies in the entry script, git's credential client, the
// relay, the tunnel and the secrets file.
func (d *Docker) createHandler(ctx context.Context, s ports.RunSpec, p runPaths, cfgEnv, secretEnv []string) error {
	args := slices.Concat([]string{"create"}, d.commonFlags(s.RunID, p.name), []string{
		"--network", "none", "--workdir", s.Dir.Path,
		"--mount", "type=bind,source=" + s.Dir.Path + ",target=" + s.Dir.Path,
	})
	entry := "entry.sh"
	if s.Check {
		entry = "check.sh"
	} else {
		args = append(args, "--mount", "type=bind,source="+p.ioDir+",target="+p.ioDir)
	}
	for _, kv := range cfgEnv {
		args = append(args, "--env", kv)
	}
	// The image's own ENTRYPOINT never wraps the run's command (D12).
	args = append(args, "--entrypoint", "sh", s.Image, ContainerDir+"/"+entry)
	args = append(args, s.Command...)
	if _, err := d.docker(ctx, nil, args...); err != nil {
		return err
	}
	files := map[string]file{
		entry:       script(entry),
		"tunnel.js": script("tunnel.js"),
		"tmp/":      {mode: 0o700},
		"home/":     {mode: 0o700},
	}
	if !s.Check {
		files["credential.js"] = script("credential.js")
		files["relay.js"] = script("relay.js")
		files["gitconfig"] = file{mode: 0o600}
	}
	if len(secretEnv) > 0 {
		files["env"] = file{data: []byte(strings.Join(secretEnv, "\n") + "\n"), mode: 0o600}
	}
	return d.copyIn(ctx, p.name, files)
}

// file is one file copied into a container; a name ending in "/" is a
// directory.
type file struct {
	data []byte
	mode int64
}

func script(name string) file {
	b, err := dockerFiles.ReadFile("dockerfiles/" + name)
	if err != nil {
		panic(err) // embedded
	}
	return file{data: b, mode: 0o500}
}

// copyIn copies files into ContainerDir of a created container, owned by
// the container's user, through `docker cp` from stdin, so no content is
// in the arguments (D2).
func (d *Docker) copyIn(ctx context.Context, container string, files map[string]file) error {
	uid, gid := d.owner()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	base := strings.TrimPrefix(ContainerDir, "/tmp/")
	hdr := func(name string, mode int64, typ byte, size int64) error {
		return tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Typeflag: typ, Size: size, Uid: uid, Gid: gid, ModTime: time.Now()})
	}
	if err := hdr(base+"/", 0o700, tar.TypeDir, 0); err != nil {
		return err
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for n := range files {
			if !yield(n) {
				return
			}
		}
	})
	for _, n := range names {
		f := files[n]
		if strings.HasSuffix(n, "/") {
			if err := hdr(base+"/"+n, f.mode, tar.TypeDir, 0); err != nil {
				return err
			}
			continue
		}
		if err := hdr(base+"/"+n, f.mode, tar.TypeReg, int64(len(f.data))); err != nil {
			return err
		}
		if _, err := tw.Write(f.data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	_, err := d.docker(ctx, &buf, "cp", "--archive", "-", container+":/tmp")
	return err
}

// start runs the handler's container attached, serves its credential
// relay (unless answers is nil) and its egress tunnel, and stops the container at the time limit or
// when ctx ends (D8).
func (d *Docker) start(ctx context.Context, s ports.RunSpec, p runPaths, answers *credAnswers, log io.Writer) (ports.RunOutcome, error) {
	grace := d.KillGrace
	if grace <= 0 {
		grace = DefaultKillGrace
	}
	c := d.cmd()
	cmd := exec.Command(c[0], slices.Concat(c[1:], []string{"start", "--attach", p.name})...)
	cmd.Env = dockerEnv()
	cmd.Stdout, cmd.Stderr = log, log
	cmd.WaitDelay = pipeWait

	out := ports.RunOutcome{ResultPath: s.ResultPath, Started: time.Now()}
	if err := cmd.Start(); err != nil {
		return ports.RunOutcome{}, fmt.Errorf("runner: docker start: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	relayCtx, stopRelay := context.WithCancel(context.WithoutCancel(ctx))
	var relayDone sync.WaitGroup
	if answers != nil {
		relayDone.Add(1)
		go func() {
			defer relayDone.Done()
			d.relay(relayCtx, p.name, answers, log)
		}()
	}
	relayDone.Add(1)
	go func() {
		defer relayDone.Done()
		d.tunnel(relayCtx, p, log)
	}()
	defer func() { stopRelay(); relayDone.Wait() }()

	var werr, ctxErr error
	select {
	case werr = <-done:
	case <-startTimer(d.after, s.TimeLimit):
		out.TimedOut = true
		werr = d.stop(p, grace, cmd, done)
	case <-ctx.Done():
		ctxErr = ctx.Err()
		werr = d.stop(p, grace, cmd, done)
	}
	out.Ended = time.Now()
	out.ExitCode = exitCode(cmd, werr)
	if out.TimedOut {
		out.ExitCode = -1 // stopped, whatever it did on SIGTERM
	}
	if ctxErr != nil {
		return out, fmt.Errorf("runner: stopped: %w", ctxErr)
	}
	return out, nil
}

// errTermEnded is the error of a SIGTERM call that stop itself ended.
var errTermEnded = errors.New("runner: docker kill: ended")

// stop sends the container SIGTERM, then SIGKILL after grace, and returns
// the attached CLI's wait error. The grace runs from the moment SIGTERM is
// asked for, and SIGKILL has its own time limit, so a `docker kill` that is
// slow or never returns can't put SIGKILL off (work plan #547 D1).
func (d *Docker) stop(p runPaths, grace time.Duration, cmd *exec.Cmd, done <-chan error) error {
	termCtx, cancelTerm := context.WithCancel(context.Background())
	termed := make(chan error, 1)
	go func() {
		_, err := d.docker(termCtx, nil, "kill", "--signal", "TERM", p.name)
		if err != nil && termCtx.Err() != nil {
			err = errTermEnded
		}
		termed <- err
	}()
	logTerm := func(err error) { d.logFailed("docker kill --signal TERM", p.run, err, p.name) }
	select {
	case err := <-done:
		// The container ended, so a call that is still open doesn't matter.
		cancelTerm()
		if terr := <-termed; !errors.Is(terr, errTermEnded) {
			logTerm(terr)
		}
		return err
	case <-startTimer(d.after, grace):
	}
	cancelTerm()
	terr := <-termed
	if errors.Is(terr, errTermEnded) {
		terr = noAnswer("kill", grace)
	}
	logTerm(terr)
	_, kerr := d.dockerBounded(context.Background(), "kill", p.name)
	d.logFailed("docker kill", p.run, kerr, p.name)
	select {
	case err := <-done:
		return err
	case <-startTimer(d.after, killWait):
		cmd.Process.Kill()
		return <-done
	}
}

// relay serves the container's credential relay (D1): it waits until the
// container runs, starts the relay with `docker exec -i`, and answers each
// request it passes on, until the container or ctx ends.
func (d *Docker) relay(ctx context.Context, name string, answers *credAnswers, log io.Writer) {
	if !d.waitRunning(ctx, name) {
		return
	}
	c := d.cmd()
	cmd := exec.CommandContext(ctx, c[0], slices.Concat(c[1:], []string{"exec", "--interactive", name, "node", ContainerDir + "/relay.js", containerSock})...)
	cmd.Env = dockerEnv()
	cmd.Stderr = log
	cmd.WaitDelay = pipeWait
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(log, "agent-loop: credential relay: %v\n", err)
		return
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 4096), 2*maxRequest)
	for sc.Scan() {
		var req struct {
			ID  int    `json:"id"`
			Req string `json:"req"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		b, _ := json.Marshal(map[string]any{"id": req.ID, "resp": answers.answer(strings.NewReader(req.Req))})
		if _, err := stdin.Write(append(b, '\n')); err != nil {
			break
		}
	}
	stdin.Close()
	cmd.Wait()
}

// waitRunning waits until the container runs, and reports false when ctx
// ends first.
func (d *Docker) waitRunning(ctx context.Context, name string) bool {
	for {
		out, err := d.docker(ctx, nil, "inspect", "--format", "{{.State.Running}}", name)
		if err == nil && out == "true" {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// tunnel joins the handler's loopback port to the egress proxy (D5): it
// runs tunnel.js in the proxy's container (dial) and in the handler's
// (listen), each with `docker exec -i`, and connects one's stdout to the
// other's stdin. Frames name no destination, so the handler reaches only
// the proxy. Both end when the handler's container stops, the proxy's is
// removed, or ctx ends.
func (d *Docker) tunnel(ctx context.Context, p runPaths, log io.Writer) {
	if !d.waitRunning(ctx, p.name) {
		return
	}
	c := d.cmd()
	execIn := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, c[0], slices.Concat(c[1:], []string{"exec", "--interactive"}, args)...)
		cmd.Env = dockerEnv()
		cmd.Stderr = log
		cmd.WaitDelay = pipeWait
		return cmd
	}
	port := strconv.Itoa(EgressPort)
	dial := execIn(p.proxy, "node", ContainerDir+"/tunnel.js", "dial", port)
	listen := execIn(p.name, "node", ContainerDir+"/tunnel.js", "listen", port, tunnelReady)
	upR, upW, err := os.Pipe()
	if err != nil {
		fmt.Fprintf(log, "agent-loop: egress tunnel: %v\n", err)
		return
	}
	downR, downW, err := os.Pipe()
	if err != nil {
		upR.Close()
		upW.Close()
		fmt.Fprintf(log, "agent-loop: egress tunnel: %v\n", err)
		return
	}
	listen.Stdout, dial.Stdin = upW, upR
	dial.Stdout, listen.Stdin = downW, downR
	var started []*exec.Cmd
	for _, cmd := range []*exec.Cmd{dial, listen} {
		if err := cmd.Start(); err != nil {
			fmt.Fprintf(log, "agent-loop: egress tunnel: %v\n", err)
			break
		}
		started = append(started, cmd)
	}
	// The children hold the ends now; when one side ends, the other reads
	// the end of its stdin and ends too.
	upR.Close()
	upW.Close()
	downR.Close()
	downW.Close()
	for _, cmd := range started {
		cmd.Wait()
	}
}

// remove removes the run's containers, with a context the run's
// cancellation doesn't end (D8).
func (d *Docker) remove(p runPaths) {
	_, err := d.dockerBounded(context.Background(), "rm", "--force", p.name, p.proxy)
	d.logFailed("docker rm", p.run, err, p.name, p.proxy)
}

// copyBack copies the handler's result and out directory to the spec's
// paths: regular files and directories only (D3).
func copyBack(p runPaths, s ports.RunSpec) error {
	if fi, err := os.Lstat(p.result); err == nil && fi.Mode().IsRegular() {
		if err := copyFile(p.result, s.ResultPath); err != nil {
			return err
		}
	}
	return filepath.WalkDir(p.out, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(p.out, path)
		if err != nil || rel == "." {
			return nil
		}
		dst := filepath.Join(s.OutDir, rel)
		switch {
		case e.IsDir():
			return os.MkdirAll(dst, 0o700)
		case e.Type().IsRegular():
			return copyFile(path, dst)
		}
		return nil
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// lockedWriter serialises writes from the attached container and the
// relay's errors.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

// ByRunner runs each spec with the runner its stage names: Docker for
// runner = "docker", Local otherwise.
type ByRunner struct {
	Local  ports.Runner
	Docker ports.Runner
}

var _ ports.Runner = ByRunner{}

// BuildEnvironment builds with the docker runner.
func (b ByRunner) BuildEnvironment(ctx context.Context, e ports.EnvironmentBuild) (string, error) {
	eb, ok := b.Docker.(ports.EnvironmentBuilder)
	if !ok {
		return "", errors.New("runner: this worker can't build a project environment")
	}
	return eb.BuildEnvironment(ctx, e)
}

// Run runs s with the stage's runner.
func (b ByRunner) Run(ctx context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
	r := b.Local
	if s.Runner == profile.RunnerDocker {
		r = b.Docker
	}
	if r == nil {
		return ports.RunOutcome{}, fmt.Errorf("runner: this worker has no %q runner", s.Runner)
	}
	return r.Run(ctx, s)
}
