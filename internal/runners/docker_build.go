package runners

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// EnvironmentImage is the repository prefix of the images agent-loop builds
// (TECHNICAL-SPEC §7.2 "The image's name"). They exist only in the local
// image store and are never pulled.
const EnvironmentImage = "agent-loop-env/"

var (
	separatorsRE = regexp.MustCompile(`[._-]+`)
	envProjectRE = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// errNoBase is the refusal of an image without BaseLabel.
func errNoBase(ref string) error {
	return fmt.Errorf("image %s doesn't extend the agent-loop base image", ref)
}

var _ ports.EnvironmentBuilder = (*Docker)(nil)

// BuildEnvironment returns the name of the project environment's image for
// the tree, and builds it if the local image store doesn't have it
// (TECHNICAL-SPEC §7.2 "Project environments"). See ports.EnvironmentBuilder
// for the errors. ctx's end stops the build.
func (d *Docker) BuildEnvironment(ctx context.Context, b ports.EnvironmentBuild) (image string, err error) {
	defer d.track(b.RunID)()
	if d.Worker != "" {
		if _, err := d.held(); err != nil {
			return "", err
		}
	}
	logf, err := os.OpenFile(b.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return "", fmt.Errorf("run log: %w", err)
	}
	defer logf.Close()
	red := d.Redactor
	if red == nil {
		red = secrets.NewRedactor()
	}
	rw := red.Writer(logf)
	defer rw.Flush()
	log := &lockedWriter{w: rw}
	if b.Note != "" {
		fmt.Fprintf(log, "agent-loop: %s\n", b.Note)
	}
	image, err = d.buildEnvironment(ctx, b, log)
	switch {
	case err == nil:
		return image, nil
	case ctx.Err() != nil:
		err = fmt.Errorf("runner: the environment build was stopped: %w", ctx.Err())
	}
	var failed *dockerBuildError
	if errors.As(err, &failed) {
		// docker build's own last lines end the log.
		return "", &ports.EnvironmentError{Reason: failed.Error(), ExitCode: failed.err.ExitCode()}
	}
	fmt.Fprintf(log, "agent-loop: %v\n", err)
	return "", err
}

// dockerBuildError is a `docker build` that ran and failed.
type dockerBuildError struct{ err *exec.ExitError }

func (e *dockerBuildError) Error() string { return "docker build failed: " + e.err.Error() }

func (e *dockerBuildError) Unwrap() error { return e.err }

func envErr(format string, a ...any) error {
	return &ports.EnvironmentError{Reason: fmt.Sprintf(format, a...), ExitCode: contract.NoExitCode}
}

func (d *Docker) buildEnvironment(ctx context.Context, b ports.EnvironmentBuild, log io.Writer) (string, error) {
	project := strings.TrimSuffix(separatorsRE.ReplaceAllString(strings.ToLower(b.Project), "-"), "-")
	if !envProjectRE.MatchString(project) {
		return "", fmt.Errorf("runner: project name %q can't be used in an image's name", b.Project)
	}
	env := profile.Environment{Dockerfile: b.Dockerfile, Context: b.Context}
	sum, _, err := readEnvironment(ctx, b.Tree, env, "")
	if err != nil {
		return "", err
	}
	image := EnvironmentImage + project + ":" + sum

	done, err := d.lockBuild(ctx, image)
	if err != nil {
		return "", err
	}
	defer done()
	found, label, err := d.baseLabel(ctx, dockerEnv(), image)
	if err != nil {
		return "", err
	}
	if !found {
		if err := d.build(ctx, b, env, image, sum, log); err != nil {
			return "", err
		}
		if found, label, err = d.baseLabel(ctx, dockerEnv(), image); err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("runner: docker build made no image %s in the local image store", image)
		}
	}
	if label == "" {
		return "", envErr("%v", errNoBase(image))
	}
	return image, nil
}

// lockBuild waits until no other build of the image runs in this worker,
// and returns the function that lets the next one go on.
func (d *Docker) lockBuild(ctx context.Context, image string) (func(), error) {
	for {
		d.mu.Lock()
		other, busy := d.building[image]
		if !busy {
			mine := make(chan struct{})
			if d.building == nil {
				d.building = map[string]chan struct{}{}
			}
			d.building[image] = mine
			d.mu.Unlock()
			return func() {
				d.mu.Lock()
				delete(d.building, image)
				d.mu.Unlock()
				close(mine)
			}, nil
		}
		d.mu.Unlock()
		select {
		case <-other:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// build runs one `docker build` of the image from a private copy of the
// files that were hashed, with the proxy hint.
func (d *Docker) build(ctx context.Context, b ports.EnvironmentBuild, env profile.Environment, image, sum string, log io.Writer) error {
	tmp, err := os.MkdirTemp(d.TempRoot, instanceDirs(buildDirs, d.instanceID())+"*")
	if err != nil {
		return err
	}
	defer removeRunDir(tmp)
	// Everything from here on, the base rule included, is about the copy, so
	// nothing that happens to the tree can change what is built.
	copied, base, err := readEnvironment(ctx, b.Tree, env, tmp)
	if err != nil {
		return err
	}
	if copied != sum {
		return errors.New("runner: the tree changed while the environment was read")
	}
	cliEnv, err := d.buildEnv(tmp)
	if err != nil {
		return err
	}
	version, err := d.daemonVersion(ctx, cliEnv)
	if err != nil {
		return err
	}
	if !DockerBuildsEnvironments(version) {
		return fmt.Errorf("environment builds need Docker Engine %d.0 or later; this daemon is %s", MinEnvironmentDocker, version)
	}
	if _, err := d.dockerIn(ctx, cliEnv, nil, "buildx", "version"); err != nil {
		return fmt.Errorf("runner: environment builds need Docker's buildx plugin: %w", err)
	}

	fmt.Fprintf(log, "agent-loop: building the project environment %s\n", image)
	if err := d.pullBase(ctx, cliEnv, base, log); err != nil {
		return err
	}
	proxy, stop, err := d.startBuildProxy(ctx, b.RunID, base, log)
	defer stop()
	if err != nil {
		return err
	}

	err = d.dockerGroup(ctx, tmp, cliEnv, log, buildArgs(image, sum, proxy, tmp)...)
	if err != nil && ctx.Err() == nil {
		if _, verr := d.daemonVersion(ctx, cliEnv); verr != nil {
			return verr // the host's fault, not the change's
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if !exit.Exited() {
				return fmt.Errorf("runner: docker build was killed: %w", err) // by the host
			}
			return &dockerBuildError{exit}
		}
	}
	return err
}

// The kinds of private directories in the temp root: a build's copy, and a
// run's input and result directory.
const (
	buildDirs = "al-build-"
	runDirs   = "al-io-"
)

// instanceDirs is the start of the names of an instance's private
// directories of a kind. The instance is what lets a sweep remove those of a
// worker that was killed.
func instanceDirs(kind, instance string) string {
	if instance == "" {
		return kind // no worker name, so nothing is swept
	}
	return kind + instance + "-"
}

// dirsLeft lists the private directories of an instance.
func (d *Docker) dirsLeft(instance string) ([]string, error) {
	root := d.TempRoot
	if root == "" {
		root = os.TempDir()
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if instance != "" && e.IsDir() && (strings.HasPrefix(e.Name(), instanceDirs(buildDirs, instance)) ||
			strings.HasPrefix(e.Name(), instanceDirs(runDirs, instance))) {
			out = append(out, filepath.Join(root, e.Name()))
		}
	}
	return out, nil
}

// removeDirs removes what a dead instance left. The caller holds the
// instance's lock, which proves that its process is gone.
func (d *Docker) removeDirs(instance string) error {
	dirs, err := d.dirsLeft(instance)
	errs := []error{err}
	for _, p := range dirs {
		errs = append(errs, removeRunDir(p))
	}
	return errors.Join(errs...)
}

// buildArgs is the `docker build` command line (TECHNICAL-SPEC §7.2 "How it
// is built"). It must never carry a secret.
func buildArgs(image, sum, proxy, tmp string) []string {
	args := []string{"build", "--progress", "plain", "--tag", image,
		"--file", filepath.Join(tmp, buildFile),
		"--build-arg", "BUILDKIT_CACHE_MOUNT_NS=" + sum}
	for _, k := range ProxyEnv {
		args = append(args, "--build-arg", k+"="+proxy)
	}
	for _, k := range NoProxyEnv {
		args = append(args, "--build-arg", k+"="+NoProxy)
	}
	return append(args, filepath.Join(tmp, buildContext))
}

// The parts of a build's private directory. The Dockerfile is outside the
// context, with an ignore file of its own that ignores nothing: the ignore
// rules were applied before the files were hashed, and Docker must not apply
// a second set to them.
const (
	buildContext = "context"
	buildFile    = "dockerfile/Dockerfile"
	buildConfig  = "config"
)

// readEnvironment checks the environment in the tree and returns the hash in
// its image's name and its base image (TECHNICAL-SPEC §7.2). With a dir it
// also writes there the very bytes it checked and hashed, for the build.
func readEnvironment(ctx context.Context, tree string, env profile.Environment, dir string) (sum, base string, err error) {
	// The paths. The Dockerfile's content is checked below, as it is read.
	if _, probs := env.CheckTree(tree); len(probs) > 0 && probs[0].Code != profile.CodeEnvironmentBase {
		return "", "", &ports.EnvironmentError{Reason: probs[0].Message, ExitCode: contract.NoExitCode,
			NoDockerfile: probs[0].Key == "environment.dockerfile" && probs[0].Absent}
	}
	// A Root keeps every read inside the tree.
	root, err := os.OpenRoot(tree)
	if err != nil {
		return "", "", err
	}
	defer root.Close()
	dockerfile, err := root.ReadFile(filepath.FromSlash(env.Dockerfile))
	if err != nil {
		return "", "", err
	}
	base, err = profile.CheckDockerfile(dockerfile)
	if err != nil {
		var re *profile.BaseRuleError
		if errors.As(err, &re) {
			return "", "", envErr("%s:%d: %s", env.Dockerfile, re.Line, re.Message)
		}
		return "", "", envErr("%s: %v", env.Dockerfile, err)
	}
	ignore, err := ignoreRules(root, env)
	if err != nil {
		return "", "", err
	}
	croot, err := root.OpenRoot(filepath.FromSlash(env.Context))
	if err != nil {
		return "", "", err
	}
	defer croot.Close()
	files, err := contextFiles(ctx, croot, ignore)
	if err != nil {
		return "", "", err
	}

	var out *buildCopy // nil hashes only
	if dir != "" {
		if out, err = newBuildCopy(dir); err != nil {
			return "", "", err
		}
		defer out.root.Close()
		if err := out.file(buildFile, dockerfile, 0o644); err != nil {
			return "", "", err
		}
		if err := out.file(buildFile+".dockerignore", []byte("# The ignore rules are applied already.\n"), 0o644); err != nil {
			return "", "", err
		}
		if err := out.dir(buildContext); err != nil {
			return "", "", err
		}
	}
	h := sha256.New()
	io.WriteString(h, "agent-loop-env 1\x00")
	entry(h, "dockerfile", dockerfile)
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		if err := f.add(croot, h, out); err != nil {
			return "", "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), base, nil
}

// entry hashes head\0<len>\0<data>.
func entry(h hash.Hash, head string, data []byte) {
	fmt.Fprintf(h, "%s\x00%d\x00", head, len(data))
	h.Write(data)
}

// contextFile is a file or a symbolic link of the context.
type contextFile struct {
	path string // relative to the context, with / separators
	link bool
}

// add hashes the file and, when out is set, writes what it hashed there.
func (f contextFile) add(root *os.Root, h hash.Hash, out *buildCopy) error {
	name, to := filepath.FromSlash(f.path), path.Join(buildContext, f.path)
	if f.link {
		target, err := root.Readlink(name)
		if err != nil {
			return err
		}
		entry(h, "link\x00"+f.path, []byte(target))
		if out == nil {
			return nil
		}
		return out.link(to, target)
	}
	in, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("runner: %s isn't a regular file", f.path)
	}
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if fi.Mode()&0o100 != 0 {
		mode = 0o755
	}
	entry(h, fmt.Sprintf("file\x00%s\x00%o", f.path, mode), data)
	if out == nil {
		return nil
	}
	return out.file(to, data, mode)
}

// buildCopy writes a build's private directory. Every name is made by it, new:
// a name that is already there is another name of the same commit that this
// file system can't tell apart, such as a and A where case doesn't count. To
// use it would build other files than the ones hashed or, when it is a
// symbolic link, write through it, so it is the change's fault. The Root also
// keeps every write inside the directory.
type buildCopy struct {
	root *os.Root
	made map[string]bool // the directories made
}

func newBuildCopy(dir string) (*buildCopy, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &buildCopy{root: root, made: map[string]bool{".": true}}, nil
}

// file, link and dir take slash paths and make the directories on the way.
// They set the modes whatever the umask, since COPY keeps them.
func (c *buildCopy) file(p string, data []byte, mode os.FileMode) error {
	if err := c.dir(path.Dir(p)); err != nil {
		return err
	}
	f, err := c.root.OpenFile(filepath.FromSlash(p), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return collision(p, err)
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Chmod(mode), f.Close())
}

func (c *buildCopy) link(p, target string) error {
	if err := c.dir(path.Dir(p)); err != nil {
		return err
	}
	return collision(p, c.root.Symlink(target, filepath.FromSlash(p)))
}

func (c *buildCopy) dir(p string) error {
	if c.made[p] {
		return nil
	}
	if err := c.dir(path.Dir(p)); err != nil {
		return err
	}
	name := filepath.FromSlash(p)
	if err := c.root.Mkdir(name, 0o700); err != nil {
		return collision(p, err)
	}
	c.made[p] = true
	return c.root.Chmod(name, 0o755)
}

func collision(p string, err error) error {
	if errors.Is(err, fs.ErrExist) {
		return envErr("the context has two names that are the same on the worker's host: %s", strings.TrimPrefix(p, buildContext+"/"))
	}
	return err
}

// The limits of an ignore file. Each pattern is matched against every path of
// the context, in the worker that serves every project.
const (
	maxIgnoreBytes    = 256 << 10
	maxIgnorePatterns = 1000
)

// ignoreRules reads the ignore file Docker would choose:
// <Dockerfile>.dockerignore, else .dockerignore in the context's root. Nil
// means there is none.
func ignoreRules(root *os.Root, env profile.Environment) (*patternmatcher.PatternMatcher, error) {
	for _, p := range []string{env.Dockerfile + ".dockerignore", path.Join(env.Context, ".dockerignore")} {
		fi, err := root.Lstat(filepath.FromSlash(p))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			return nil, envErr("%s isn't a regular file", p)
		}
		if fi.Size() > maxIgnoreBytes {
			return nil, envErr("%s is larger than %d KiB", p, maxIgnoreBytes>>10)
		}
		data, err := root.ReadFile(filepath.FromSlash(p))
		if err != nil {
			return nil, err
		}
		patterns, err := ignorefile.ReadAll(bytes.NewReader(data))
		if err != nil {
			return nil, envErr("%s: %v", p, err)
		}
		if len(patterns) > maxIgnorePatterns {
			return nil, envErr("%s has %d patterns, more than %d", p, len(patterns), maxIgnorePatterns)
		}
		m, err := patternmatcher.New(patterns)
		if err != nil {
			return nil, envErr("%s: %v", p, err)
		}
		return m, nil
	}
	return nil, nil
}

// ignoredParents are the match results of the directories above the walk's
// place, outermost first. One holds a value for each pattern, so those of the
// directories the walk has left are dropped.
type ignoredParents []ignoredParent

type ignoredParent struct {
	dir  string
	info patternmatcher.MatchInfo
}

// of is the result of p's directory, the zero one for the context's root. It
// drops the directories that p isn't in.
func (ps *ignoredParents) of(p string) patternmatcher.MatchInfo {
	dir := path.Dir(p)
	for n := len(*ps); n > 0; n-- {
		if last := (*ps)[n-1]; last.dir == dir {
			return last.info
		}
		(*ps)[n-1] = ignoredParent{}
		*ps = (*ps)[:n-1]
	}
	return patternmatcher.MatchInfo{}
}

// contextFiles lists the context's files after the ignore rules, sorted by
// their paths' bytes. .git is always left out.
func contextFiles(ctx context.Context, root *os.Root, ignore *patternmatcher.PatternMatcher) ([]contextFile, error) {
	var out []contextFile
	var parents ignoredParents
	err := fs.WalkDir(root.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if strings.EqualFold(e.Name(), ".git") {
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ignore != nil {
			skip, info, err := ignore.MatchesUsingParentResults(filepath.FromSlash(p), parents.of(p))
			if err != nil {
				return envErr("the ignore file: %v", err)
			}
			if e.IsDir() {
				parents = append(parents, ignoredParent{p, info})
				if skip && !ignore.Exclusions() {
					return fs.SkipDir // no ! pattern can bring a file back
				}
			}
			if skip {
				return nil
			}
		}
		switch t := e.Type(); {
		case t.IsDir():
		case t.IsRegular(), t&fs.ModeSymlink != 0:
			out = append(out, contextFile{path: p, link: !t.IsRegular()})
		default:
			return fmt.Errorf("runner: %s isn't a file, a directory or a symbolic link", p)
		}
		return nil
	})
	slices.SortFunc(out, func(a, b contextFile) int { return strings.Compare(a.path, b.path) })
	return out, err
}

// buildEnv is the environment of the docker calls of a build: a fixed list
// of the worker's variables, and a Docker config directory in dir with the
// owner's contexts and plugins but no registry login (TECHNICAL-SPEC §7.2
// "How it is built", "No registry login").
func (d *Docker) buildEnv(dir string) ([]string, error) {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); buildVariable(k) {
			env = append(env, kv)
		}
	}
	owner, _ := d.getenv("DOCKER_CONFIG")
	if owner == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		owner = filepath.Join(home, ".docker")
	}
	owner, err := filepath.Abs(owner)
	if err != nil {
		return nil, err
	}
	config := filepath.Join(dir, buildConfig)
	if err := os.Mkdir(config, 0o700); err != nil {
		return nil, err
	}
	for _, n := range []string{"contexts", "cli-plugins"} {
		if _, err := os.Stat(filepath.Join(owner, n)); err != nil {
			continue
		}
		if err := os.Symlink(filepath.Join(owner, n), filepath.Join(config, n)); err != nil {
			return nil, err
		}
	}
	// Only these two keys are read from the owner's file.
	var cfg struct {
		CurrentContext      string                    `json:"currentContext,omitempty"`
		CLIPluginsExtraDirs []string                  `json:"cliPluginsExtraDirs,omitempty"`
		Auths               map[string]map[string]any `json:"auths"`
	}
	data, err := os.ReadFile(filepath.Join(owner, "config.json"))
	if err == nil {
		err = json.Unmarshal(data, &cfg)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return nil, fmt.Errorf("runner: the Docker config of this host: %w", err)
	}
	// With no login named at all, the CLI would look for the platform's
	// credential store itself.
	cfg.Auths = map[string]map[string]any{"agent-loop.invalid": {}}
	if data, err = json.Marshal(cfg); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(config, "config.json"), data, 0o600); err != nil {
		return nil, err
	}
	return append(env, "DOCKER_CONFIG="+config, "DOCKER_BUILDKIT=1"), nil
}

// buildVariable reports whether a build's docker CLI gets the worker's
// variable k.
func buildVariable(k string) bool {
	switch k {
	case "PATH", "HOME", "TMPDIR", "SSH_AUTH_SOCK":
		return true
	case "DOCKER_AUTH_CONFIG", "DOCKER_DEFAULT_PLATFORM", "BUILDX_CONFIG", "BUILDX_BUILDER", // never given
		"DOCKER_CONFIG", "DOCKER_BUILDKIT": // set by buildEnv
		return false
	}
	return slices.ContainsFunc([]string{"DOCKER_", "BUILDX_", "BUILDKIT_", "XDG_"}, func(p string) bool { return strings.HasPrefix(k, p) })
}

// daemonVersion is the version of the daemon this environment reaches.
func (d *Docker) daemonVersion(ctx context.Context, env []string) (string, error) {
	vctx, cancel := context.WithTimeout(ctx, DockerReachTimeout)
	defer cancel()
	v, err := d.dockerIn(vctx, env, nil, "version", "--format", "{{.Server.Version}}")
	if err == nil && v == "" {
		err = errors.New("no version")
	}
	if err != nil {
		return "", fmt.Errorf("runner: the Docker daemon doesn't answer: %w", err)
	}
	return v, nil
}

// baseLabel reads the image's BaseLabel. found is false when the image isn't
// in the local store.
func (d *Docker) baseLabel(ctx context.Context, env []string, ref string) (found bool, label string, err error) {
	ictx, cancel := context.WithTimeout(ctx, CallLimit)
	defer cancel()
	out, err := d.dockerIn(ictx, env, nil, "image", "inspect", "--format", `{{index .Config.Labels "`+BaseLabel+`"}}`, ref)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such image") {
			return false, "", nil
		}
		return false, "", err
	}
	return true, out, nil
}

// requireBase makes the label check before a run (TECHNICAL-SPEC §7.2 "The
// label check"). A pre-built image that isn't local is pulled first, with
// the owner's registry login.
func (d *Docker) requireBase(ctx context.Context, ref string, log io.Writer) error {
	found, label, err := d.baseLabel(ctx, dockerEnv(), ref)
	if err != nil {
		return err
	}
	if !found {
		if strings.HasPrefix(ref, EnvironmentImage) {
			// It exists only where it was built: a registry's image of that
			// name would be someone else's.
			return fmt.Errorf("runner: the environment image %s is gone from this host", ref)
		}
		fmt.Fprintf(log, "agent-loop: pulling %s\n", ref)
		if err := d.dockerGroup(ctx, "", dockerEnv(), log, "pull", ref); err != nil {
			return fmt.Errorf("image %s can't be pulled: %w", ref, err)
		}
		if _, label, err = d.baseLabel(ctx, dockerEnv(), ref); err != nil {
			return err
		}
	}
	if label == "" {
		return errNoBase(ref)
	}
	return nil
}

// pullBase pulls the Dockerfile's base image when it isn't local, with no
// registry login, and checks its label.
func (d *Docker) pullBase(ctx context.Context, env []string, base string, log io.Writer) error {
	found, label, err := d.baseLabel(ctx, env, base)
	if err != nil {
		return err
	}
	if !found {
		if err := d.dockerGroup(ctx, "", env, log, "pull", base); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if _, verr := d.daemonVersion(ctx, env); verr != nil {
				return verr
			}
			return envErr("the base image %s can't be pulled: %v", base, err)
		}
		if _, label, err = d.baseLabel(ctx, env, base); err != nil {
			return err
		}
	}
	if label == "" {
		return envErr("the base %v", errNoBase(base))
	}
	return nil
}

// startBuildProxy starts the build's egress proxy (TECHNICAL-SPEC §7.2 "The
// proxy hint") and returns its URL. stop removes it and must be called also
// after an error.
func (d *Docker) startBuildProxy(ctx context.Context, runID, base string, log io.Writer) (url string, stop func(), err error) {
	name := "al-" + nameRE.ReplaceAllString(runID, "-") + "-build-egress"
	remove := func() {
		_, err := d.dockerBounded(context.WithoutCancel(ctx), "rm", "--force", name)
		d.logFailed("docker rm", runID, err, name)
	}
	remove() // one left by an earlier try
	actx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	attached := make(chan struct{})
	close(attached)
	stop = func() {
		remove()
		cancel()
		<-attached
	}
	args := slices.Concat([]string{"create"}, d.commonFlags(runID, name),
		[]string{"--network", "bridge", "--entrypoint", "node", base, ContainerDir + "/egress.js", ContainerDir + "/egress.json"})
	if _, err := d.docker(ctx, nil, args...); err != nil {
		return "", stop, err
	}
	cfg, err := json.Marshal(map[string]any{
		"port": EgressPort, "listen": "0.0.0.0", "open": true, "allow": []string{}, "deny": LoopbackDomains, "ready": ContainerDir + "/ready",
	})
	if err != nil {
		return "", stop, err
	}
	if err := d.copyIn(ctx, name, map[string]file{"egress.js": script("egress.js"), "egress.json": {data: cfg, mode: 0o400}}); err != nil {
		return "", stop, err
	}
	// Attached, because the container keeps no log of its own and prints the
	// hosts it is asked for.
	attached = make(chan struct{})
	go func(ended chan struct{}) {
		defer close(ended)
		_ = d.dockerGroup(actx, "", dockerEnv(), log, "start", "--attach", name)
	}(attached)
	if !d.waitRunningFor(ctx, name) {
		if ctx.Err() != nil {
			return "", stop, ctx.Err()
		}
		return "", stop, errors.New("runner: the egress proxy didn't start")
	}
	if err := d.waitProxy(ctx, name); err != nil {
		return "", stop, err
	}
	out, err := d.docker(ctx, nil, "inspect", "--format", `{{with index .NetworkSettings.Networks "bridge"}}{{.IPAddress}}{{end}}`, name)
	if err != nil {
		return "", stop, err
	}
	addr, err := netip.ParseAddr(out)
	if err != nil {
		return "", stop, fmt.Errorf("runner: the build's egress proxy has no address on Docker's bridge network: %q", out)
	}
	return "http://" + netip.AddrPortFrom(addr, EgressPort).String(), stop, nil
}

// waitRunningFor is waitRunning with the egress proxy's time limit.
func (d *Docker) waitRunningFor(ctx context.Context, name string) bool {
	wait := d.proxyWait
	if wait <= 0 {
		wait = ProxyStartLimit
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	return d.waitRunning(wctx, name)
}

// dockerGroup runs a docker call with its output in log. The CLI runs the
// buildx plugin as a process of its own, so the call has a process group,
// and when ctx ends the whole group gets SIGTERM, on which buildx cancels
// the build in the daemon, and SIGKILL after the grace.
func (d *Docker) dockerGroup(ctx context.Context, dir string, env []string, log io.Writer, args ...string) error {
	c := d.cmd()
	cmd := exec.CommandContext(ctx, c[0], slices.Concat(c[1:], args)...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = d.KillGrace
	if cmd.WaitDelay <= 0 {
		cmd.WaitDelay = DefaultKillGrace
	}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("runner: docker %s: %w", args[0], err)
	}
	err := cmd.Wait()
	if ctx.Err() != nil {
		// The CLI may end before its plugin does: give what is left of the
		// group the rest of a grace, then end it.
		for end := time.Now().Add(cmd.WaitDelay); time.Now().Before(end) && syscall.Kill(-cmd.Process.Pid, 0) == nil; {
			time.Sleep(procPoll)
		}
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		return nil // it succeeded, but something it started held its output
	}
	return err
}
