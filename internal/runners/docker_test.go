package runners

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mayusuk/agent-loop/contract"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// fakeDocker is the fake docker CLI: it records every call (arguments and
// environment) in $FAKE_DOCKER_DIR/calls.jsonl and acts as the file
// $FAKE_DOCKER_DIR/start-mode says when a container is started attached.
// A call whose arguments start with the text of $FAKE_DOCKER_DIR/fail
// fails, with the text of $FAKE_DOCKER_DIR/fail-with if there is one, and
// one that starts with the text of $FAKE_DOCKER_DIR/hangs never returns.
func fakeDocker(args []string) int {
	dir := os.Getenv("FAKE_DOCKER_DIR")
	rec, _ := json.Marshal(map[string]any{"args": args, "env": os.Environ()})
	if f, err := os.OpenFile(filepath.Join(dir, "calls.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		f.Write(append(rec, '\n'))
		f.Close()
	}
	exists := func(n string) bool { _, err := os.Stat(filepath.Join(dir, n)); return err == nil }
	if len(args) == 0 {
		return 2
	}
	if fail, err := os.ReadFile(filepath.Join(dir, "fail")); err == nil && strings.HasPrefix(strings.Join(args, " "), string(fail)) {
		msg := "fake docker: failed"
		if b, err := os.ReadFile(filepath.Join(dir, "fail-with")); err == nil {
			msg = string(b)
		}
		fmt.Fprintln(os.Stderr, msg)
		return 1
	}
	go func() { // a fake left hanging ends with its test, or when released
		for exists("calls.jsonl") && !exists("release") {
			time.Sleep(50 * time.Millisecond)
		}
		os.Exit(1)
	}()
	if hangs, err := os.ReadFile(filepath.Join(dir, "hangs")); err == nil && strings.HasPrefix(strings.Join(args, " "), string(hangs)) {
		time.Sleep(time.Hour)
	}
	switch args[0] {
	case "version":
		if exists("down") {
			fmt.Fprintln(os.Stderr, "Cannot connect to the Docker daemon")
			return 1
		}
		if b, err := os.ReadFile(filepath.Join(dir, "version")); err == nil {
			fmt.Println(string(b))
			return 0
		}
		fmt.Println("29.0.0")
	case "image", "pull", "build":
		return fakeImages(dir, args)
	case "rm":
		for _, n := range args[1:] {
			os.WriteFile(filepath.Join(dir, "removed-"+n), nil, 0o600)
		}
	case "ps", "network", "create":
		// `ps -a` and `network ls` list the file ps-out or net-out.
		if args[0] == "ps" || (args[0] == "network" && len(args) > 1 && args[1] == "ls") {
			n := "ps-out"
			if args[0] == "network" {
				n = "net-out"
			}
			b, _ := os.ReadFile(filepath.Join(dir, n))
			fmt.Print(fakeListing(string(b), args))
			return 0
		}
		if args[0] == "network" {
			return 0
		}
		if args[0] == "create" {
			name := args[slices.Index(args, "--name")+1]
			b, _ := json.Marshal(args)
			os.WriteFile(filepath.Join(dir, "create-"+name+".json"), b, 0o600)
		}
		fmt.Println("0123abcd")
	case "cp":
		if args[len(args)-1] == "-" { // out of a container
			if exists("not-started") {
				fmt.Fprintln(os.Stderr, "Could not find the file")
				return 1
			}
			return 0
		}
		b, _ := io.ReadAll(os.Stdin)
		container, _, _ := strings.Cut(args[len(args)-1], ":")
		os.WriteFile(filepath.Join(dir, "cp-"+container+".tar"), b, 0o600)
	case "inspect":
		if strings.Contains(strings.Join(args, " "), "IPAddress") {
			fmt.Println("172.17.0.9")
			return 0
		}
		if strings.Contains(strings.Join(args, " "), "State.Status") {
			if b, err := os.ReadFile(filepath.Join(dir, "state")); err == nil {
				fmt.Println(string(b))
				return 0
			}
			b, _ := os.ReadFile(filepath.Join(dir, "exited"))
			fmt.Println("exited " + string(b))
			return 0
		}
		fmt.Println("true")
	case "exec":
		if slices.Contains(args, "test") {
			return 0
		}
		if i := slices.Index(args, ContainerDir+"/tunnel.js"); i >= 0 {
			return fakeTunnel(dir, args[i+1])
		}
		// The credential relay: pass on one request, keep the answer.
		if req, err := os.ReadFile(filepath.Join(dir, "relay-req")); err == nil {
			line, _ := json.Marshal(map[string]any{"id": 7, "req": string(req)})
			fmt.Println(string(line))
			resp, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			os.WriteFile(filepath.Join(dir, "relay-resp"), []byte(resp), 0o600)
			os.WriteFile(filepath.Join(dir, "relay-done"), nil, 0o600)
		}
		io.Copy(io.Discard, os.Stdin)
	case "kill":
		b, _ := os.ReadFile(filepath.Join(dir, "start.pid"))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		sig := syscall.SIGKILL
		if len(args) > 2 && args[1] == "--signal" && args[2] == "TERM" {
			sig = syscall.SIGTERM
		}
		if sig == syscall.SIGTERM && exists("term-hangs") {
			time.Sleep(time.Hour) // a daemon that doesn't answer
		}
		if pid > 0 {
			syscall.Kill(pid, sig)
		}
	case "start":
		if args[1] != "--attach" {
			return 0
		}
		if strings.HasSuffix(args[2], "-build-egress") {
			fmt.Println("agent-loop: the build asked for deb.debian.org")
			for !exists("removed-" + args[2]) {
				time.Sleep(5 * time.Millisecond)
			}
			return 0
		}
		code := fakeStart(dir, args[2])
		os.WriteFile(filepath.Join(dir, "exited"), []byte(strconv.Itoa(code)), 0o600)
		return code
	}
	return 0
}

// fakeListing applies the --filter label=... arguments to a listing file.
// A line is "id<TAB>run<TAB>instance" with an optional fourth column, the
// worker name; the fourth column is dropped from the output, and the output
// is just the IDs when --format is {{.ID}}.
func fakeListing(file string, args []string) string {
	var out strings.Builder
	for _, line := range strings.Split(file, "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		keep := true
		for i, a := range args {
			if a != "--filter" || i+1 >= len(args) {
				continue
			}
			kv := strings.TrimPrefix(args[i+1], "label=")
			if v, ok := strings.CutPrefix(kv, InstanceLabel+"="); ok && (len(f) < 3 || f[2] != v) {
				keep = false
			}
			if v, ok := strings.CutPrefix(kv, WorkerLabel+"="); ok && len(f) == 4 && f[3] != v {
				keep = false
			}
		}
		if !keep {
			continue
		}
		if slices.Contains(args, "{{.ID}}") {
			out.WriteString(f[0] + "\n")
			continue
		}
		if len(f) == 4 {
			f = f[:3]
		}
		out.WriteString(strings.Join(f, "\t") + "\n")
	}
	return out.String()
}

// fakeTunnel is one side of the egress tunnel: each side writes a line
// naming itself and keeps the line it reads, so a test sees that one side's
// stdout reaches the other's stdin. The line is renamed into place whole:
// the fake start exits as soon as both files exist, and the run then kills
// both sides, which could leave a file created but not yet written (#573).
func fakeTunnel(dir, mode string) int {
	fmt.Println("from " + mode)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	kept := filepath.Join(dir, "tunnel-"+mode)
	os.WriteFile(kept+".tmp", []byte(line), 0o600)
	os.Rename(kept+".tmp", kept)
	io.Copy(io.Discard, os.Stdin)
	return 0
}

// fakeStart is an attached container run, scripted by start-mode.
func fakeStart(dir, name string) int {
	os.WriteFile(filepath.Join(dir, "start.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	b, _ := os.ReadFile(filepath.Join(dir, "start-mode"))
	mode, rest, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	var create []string
	cb, _ := os.ReadFile(filepath.Join(dir, "create-"+name+".json"))
	json.Unmarshal(cb, &create)
	env := func(k string) string {
		for i, a := range create {
			if a == "--env" && strings.HasPrefix(create[i+1], k+"=") {
				return strings.TrimPrefix(create[i+1], k+"=")
			}
		}
		return ""
	}
	switch mode {
	case "exit":
		code, _ := strconv.Atoi(rest)
		return code
	case "print":
		fmt.Println(rest)
	case "result":
		os.WriteFile(env("AGENT_LOOP_RESULT"), []byte(rest), 0o644)
		out := env("AGENT_LOOP_OUT")
		os.MkdirAll(filepath.Join(out, "sub"), 0o755)
		os.WriteFile(filepath.Join(out, "sub", "body.md"), []byte("body"), 0o644)
		os.Symlink("/etc/passwd", filepath.Join(out, "link"))
	case "sh": // run rest in the run's tree
		c := exec.Command("sh", "-c", rest)
		c.Dir = os.Getenv("FAKE_DOCKER_TREE")
		if out, err := c.CombinedOutput(); err != nil {
			fmt.Printf("%v: %s", err, out)
			return 1
		}
	case "relay": // wait for the relay's exchange, then print rest
		for i := 0; i < 500; i++ {
			if _, err := os.Stat(filepath.Join(dir, "relay-done")); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		fmt.Println(rest)
	case "tunnel": // wait until both sides of the tunnel have read a line
		for i := 0; i < 500; i++ {
			_, e1 := os.Stat(filepath.Join(dir, "tunnel-dial"))
			_, e2 := os.Stat(filepath.Join(dir, "tunnel-listen"))
			if e1 == nil && e2 == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	case "hang":
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		os.WriteFile(filepath.Join(dir, "start.ready"), nil, 0o600)
		<-ch
		return 143
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		os.WriteFile(filepath.Join(dir, "start.ready"), nil, 0o600)
		time.Sleep(time.Hour)
	}
	return 0
}

type dockerFixture struct {
	*fixture
	fake     string // the fake docker's directory
	d        *Docker
	stateDir string
	env      map[string]string // the worker's environment for PassEnv
	logged   lockedBuffer      // what the runner logged for the owner
}

// lockedBuffer is a buffer safe to read while the runner logs to it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

const fakeContainer = "al-item-p-42-1-implement-1-a"

func newDockerFixture(t *testing.T) *dockerFixture {
	f := &dockerFixture{fixture: newFixture(t), fake: t.TempDir(), env: map[string]string{}}
	t.Setenv("FAKE_DOCKER_DIR", f.fake)
	t.Setenv("GORACE", "atexit_sleep_ms=0") // a race-enabled fake otherwise sleeps 1s at exit
	f.spec.Runner = profile.RunnerDocker
	f.spec.Image = "ghcr.io/o/project:1"
	f.spec.Command = []string{"agent-loop-claude", "implement", "--skill", "work-issue"}
	f.d = &Docker{
		Command:   []string{f.self, "fake-docker"},
		KillGrace: 300 * time.Millisecond,
		User:      "1000:1000",
		TempRoot:  t.TempDir(),
		StateDir:  f.state(),
		Getenv:    func(k string) (string, bool) { v, ok := f.env[k]; return v, ok },
	}
	f.d.Logger = slog.New(slog.NewTextHandler(&f.logged, nil))
	f.mode("exit 0")
	return f
}

func (f *dockerFixture) mode(m string) {
	os.WriteFile(filepath.Join(f.fake, "start-mode"), []byte(m), 0o600)
}

type dockerCall struct {
	Args []string `json:"args"`
	Env  []string `json:"env"`
}

func (f *dockerFixture) calls() []dockerCall {
	f.t.Helper()
	b, _ := os.ReadFile(filepath.Join(f.fake, "calls.jsonl"))
	var out []dockerCall
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var c dockerCall
		if err := json.Unmarshal([]byte(l), &c); err != nil {
			f.t.Fatalf("calls: %v", err)
		}
		out = append(out, c)
	}
	return out
}

// index is the position of the first call whose arguments start with
// prefix, or -1.
func (f *dockerFixture) index(prefix ...string) int {
	return slices.IndexFunc(f.calls(), func(c dockerCall) bool {
		return len(c.Args) >= len(prefix) && slices.Equal(c.Args[:len(prefix)], prefix)
	})
}

// lastIndex is the position of the last call whose arguments start with
// prefix, or -1.
func (f *dockerFixture) lastIndex(prefix ...string) int {
	calls := f.calls()
	for i := len(calls) - 1; i >= 0; i-- {
		if a := calls[i].Args; len(a) >= len(prefix) && slices.Equal(a[:len(prefix)], prefix) {
			return i
		}
	}
	return -1
}

func (f *dockerFixture) createArgs(name string) []string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.fake, "create-"+name+".json"))
	if err != nil {
		f.t.Fatalf("no docker create for %s: %v", name, err)
	}
	var args []string
	json.Unmarshal(b, &args)
	return args
}

// flagValues are the values of every occurrence of flag in args.
func flagValues(args []string, flag string) []string {
	var out []string
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			out = append(out, args[i+1])
		}
	}
	return out
}

// tarFiles are the files copied into a container, by name.
func (f *dockerFixture) tarFiles(container string) map[string]*tar.Header {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.fake, "cp-"+container+".tar"))
	if err != nil {
		f.t.Fatalf("nothing copied into %s: %v", container, err)
	}
	out := map[string]*tar.Header{}
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			f.t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		h.PAXRecords = map[string]string{"data": string(data)}
		out[h.Name] = h
	}
}

func TestT8_DockerRunMountsOnlyTheTreeAndTheIODir(t *testing.T) {
	f := newDockerFixture(t)
	f.mode(`result {"result":"implemented"}`)
	out, err := f.d.Run(context.Background(), f.spec)
	if err != nil {
		t.Fatal(err)
	}
	if out.TimedOut || out.ExitCode != 0 {
		t.Errorf("outcome = %+v", out)
	}
	args := f.createArgs(fakeContainer)
	if v := flagValues(args, "--volume"); len(v) > 0 || slices.Contains(args, "-v") {
		t.Errorf("volume flags %v, want only --mount", v)
	}
	mounts := flagValues(args, "--mount")
	if len(mounts) != 2 {
		t.Fatalf("mounts = %q, want the tree and the io directory", mounts)
	}
	wt, _ := filepath.EvalSymlinks(f.spec.Dir.Path)
	if want := "type=bind,source=" + f.spec.Dir.Path + ",target=" + f.spec.Dir.Path; mounts[0] != want {
		t.Errorf("mount 0 = %q, want %q (%s)", mounts[0], want, wt)
	}
	ioDir := strings.TrimPrefix(strings.Split(mounts[1], ",")[1], "source=")
	root, _ := filepath.EvalSymlinks(f.d.TempRoot)
	if filepath.Dir(ioDir) != root {
		t.Errorf("io directory %s isn't a fresh directory in the temp root %s", ioDir, root)
	}
	env := flagValues(args, "--env")
	for _, kv := range []string{"AGENT_LOOP_INPUT=" + ioDir + "/input.json", "AGENT_LOOP_RESULT=" + ioDir + "/result.json", "AGENT_LOOP_OUT=" + ioDir + "/out"} {
		if !slices.Contains(env, kv) {
			t.Errorf("env %q missing from %q", kv, env)
		}
	}
	if proxy := f.createArgs(fakeContainer + "-egress"); len(flagValues(proxy, "--mount")) != 0 {
		t.Errorf("the egress proxy has mounts: %q", proxy)
	}
	// The result and the out directory come back; a link doesn't.
	if b, err := os.ReadFile(f.spec.ResultPath); err != nil || string(b) != `{"result":"implemented"}` {
		t.Errorf("result = %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(f.spec.OutDir, "sub", "body.md")); err != nil || string(b) != "body" {
		t.Errorf("out/sub/body.md = %q, %v", b, err)
	}
	if _, err := os.Lstat(filepath.Join(f.spec.OutDir, "link")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a link in out was copied back: %v", err)
	}
	if _, err := os.Stat(ioDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("io directory left behind: %v", err)
	}
	if f.lastIndex("rm", "--force", fakeContainer, fakeContainer+"-egress") < f.index("start", "--attach", fakeContainer) {
		t.Errorf("the containers weren't removed after the run")
	}
}

func TestDockerRunContainerSettings(t *testing.T) {
	f := newDockerFixture(t)
	f.spec.Env = map[string]string{"FOO": "bar", "GOCACHE": "/cache/go"}
	f.spec.Caches = []string{"MY_CACHE"}
	f.spec.Author = ports.Signature{Name: "coder[bot]", Email: "1+coder[bot]@users.noreply.github.com"}
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	args := f.createArgs(fakeContainer)
	env := flagValues(args, "--env")
	for _, kv := range []string{
		"FOO=bar", "GOCACHE=/cache/go", "GOMODCACHE=/tmp/agent-loop/tmp/go-mod", "MY_CACHE=/tmp/agent-loop/tmp/caches/MY_CACHE",
		"HOME=/tmp/agent-loop/home", "TMPDIR=/tmp/agent-loop/tmp", "GIT_TERMINAL_PROMPT=0", "AGENT_LOOP_CONTRACT=" + contract.Version,
		"AGENT_LOOP_SANDBOX=docker",
		"HTTPS_PROXY=http://127.0.0.1:3128", "HTTP_PROXY=http://127.0.0.1:3128", "https_proxy=http://127.0.0.1:3128",
		"http_proxy=http://127.0.0.1:3128", "NO_PROXY=localhost,127.0.0.1,::1", "no_proxy=localhost,127.0.0.1,::1",
		"GIT_AUTHOR_NAME=coder[bot]", "GIT_COMMITTER_EMAIL=1+coder[bot]@users.noreply.github.com",
		"GIT_CONFIG_GLOBAL=/tmp/agent-loop/gitconfig", "GIT_CONFIG_NOSYSTEM=1",
	} {
		if !slices.Contains(env, kv) {
			t.Errorf("env %q missing from %q", kv, env)
		}
	}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if k == "PATH" || k == ClaudeSettingsEnv || k == "GH_TOKEN" {
			t.Errorf("container env has %s", kv)
		}
	}
	for _, want := range [][]string{
		{"--user", "1000:1000"}, {"--network", "none"}, {"--workdir", f.spec.Dir.Path},
		{"--cap-drop", "ALL"}, {"--security-opt", "no-new-privileges"}, {"--log-driver", "none"},
		{"--label", RunLabel + "=" + f.spec.RunID},
	} {
		if !slices.Contains(flagValues(args, want[0]), want[1]) {
			t.Errorf("create lacks %s %s: %q", want[0], want[1], args)
		}
	}
	if !slices.Contains(args, "--init") {
		t.Errorf("create lacks --init")
	}
	tail := append([]string{"--entrypoint", "sh", f.spec.Image, "/tmp/agent-loop/entry.sh"}, f.spec.Command...)
	if !slices.Equal(args[len(args)-len(tail):], tail) {
		t.Errorf("create ends %q, want %q", args[len(args)-len(tail):], tail)
	}
	files := f.tarFiles(fakeContainer)
	for _, n := range []string{"agent-loop/", "agent-loop/tmp/", "agent-loop/home/", "agent-loop/entry.sh", "agent-loop/credential.js", "agent-loop/relay.js", "agent-loop/tunnel.js", "agent-loop/gitconfig"} {
		h, ok := files[n]
		if !ok {
			t.Errorf("%s not copied in: %v", n, files)
			continue
		}
		if h.Uid != 1000 || h.Gid != 1000 {
			t.Errorf("%s owned by %d:%d, want the container's user", n, h.Uid, h.Gid)
		}
	}
	if _, ok := files["agent-loop/env"]; ok {
		t.Errorf("a secrets file with no secret in it")
	}
	if f.index("cp", "--archive", "-", fakeContainer+":/tmp") < 0 {
		t.Errorf("the run's files weren't copied in from stdin: %v", f.calls())
	}

	// A review run has no git identity.
	g := newDockerFixture(t)
	if _, err := g.d.Run(context.Background(), g.spec); err != nil {
		t.Fatal(err)
	}
	for _, kv := range flagValues(g.createArgs(fakeContainer), "--env") {
		if strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "GIT_TERMINAL_PROMPT=") {
			t.Errorf("review run env has %s", kv)
		}
	}
}

func TestT9_DockerRunNetworkAllowsOnlyTheAllowlist(t *testing.T) {
	f := newDockerFixture(t)
	f.spec.Egress = []string{"api.anthropic.com", "GitHub.com", "localhost", "*.example.com"}
	f.mode("tunnel")
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	// No network is made: the handler has none but loopback, and only the
	// proxy is on the default bridge (owner ruling on review R11, R12).
	if i := f.index("network"); i >= 0 {
		t.Errorf("docker %q: a docker run makes no network", f.calls()[i].Args)
	}
	if !slices.Equal(flagValues(f.createArgs(fakeContainer), "--network"), []string{"none"}) {
		t.Errorf("the handler has a network: %q", f.createArgs(fakeContainer))
	}
	proxy := f.createArgs(fakeContainer + "-egress")
	if !slices.Equal(flagValues(proxy, "--network"), []string{"bridge"}) {
		t.Errorf("proxy create = %q, want it on the default bridge only", proxy)
	}
	// The image's ENTRYPOINT doesn't wrap the proxy (review R1).
	if tail := []string{"--entrypoint", "node", f.spec.Image, "/tmp/agent-loop/egress.js", "/tmp/agent-loop/egress.json"}; !slices.Equal(proxy[len(proxy)-len(tail):], tail) {
		t.Errorf("proxy create ends %q, want %q", proxy[len(proxy)-len(tail):], tail)
	}
	// The tunnel: tunnel.js in both containers, listening in the handler's
	// and dialling only the proxy's port in the proxy's, each side's stdout
	// joined to the other's stdin.
	if _, ok := f.tarFiles(fakeContainer + "-egress")["agent-loop/tunnel.js"]; !ok {
		t.Error("tunnel.js not copied into the proxy")
	}
	if f.index("exec", "--interactive", fakeContainer+"-egress", "node", "/tmp/agent-loop/tunnel.js", "dial", "3128") < 0 {
		t.Errorf("no dial side in the proxy: %v", f.calls())
	}
	if f.index("exec", "--interactive", fakeContainer, "node", "/tmp/agent-loop/tunnel.js", "listen", "3128", "/tmp/agent-loop/tunnel.ready") < 0 {
		t.Errorf("no listen side in the handler: %v", f.calls())
	}
	for mode, want := range map[string]string{"dial": "from listen\n", "listen": "from dial\n"} {
		if got, err := os.ReadFile(filepath.Join(f.fake, "tunnel-"+mode)); err != nil || string(got) != want {
			t.Errorf("the %s side read %q (error %v), want %q", mode, got, err, want)
		}
	}
	var cfg struct {
		Port  int      `json:"port"`
		Allow []string `json:"allow"`
		Deny  []string `json:"deny"`
	}
	h := f.tarFiles(fakeContainer + "-egress")["agent-loop/egress.json"]
	if h == nil {
		t.Fatal("no egress config copied into the proxy")
	}
	if err := json.Unmarshal([]byte(h.PAXRecords["data"]), &cfg); err != nil {
		t.Fatal(err)
	}
	if want := []string{"api.anthropic.com", "github.com", "*.example.com"}; !slices.Equal(cfg.Allow, want) {
		t.Errorf("allow = %q, want %q", cfg.Allow, want)
	}
	if cfg.Port != EgressPort || !slices.Equal(cfg.Deny, LoopbackDomains) {
		t.Errorf("config = %+v", cfg)
	}
}

// The fake tunnel's record appears whole (#573): a file opened before the
// fake replaces it keeps its old content, which writing in place would change.
func TestT9_FakeTunnelRecordIsReplacedWhole(t *testing.T) {
	f := newDockerFixture(t)
	path := filepath.Join(f.fake, "tunnel-dial")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer before.Close()
	cmd := exec.Command(f.self, "fake-docker", "exec", ContainerDir+"/tunnel.js", "dial")
	cmd.Stdin = strings.NewReader("from listen\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fake docker: %v\n%s", err, out)
	}
	if got, err := io.ReadAll(before); err != nil || string(got) != "old" {
		t.Errorf("the record was written in place: the open file reads %q (error %v), want %q", got, err, "old")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "from listen\n" {
		t.Errorf("the record is %q (error %v), want %q", got, err, "from listen\n")
	}
}

func TestNFR4_DockerSecretsStayOutOfTheContainerEnvArgsAndLogs(t *testing.T) {
	const read, push, key = "ghs_READSECRET1111", "ghs_PUSHSECRET2222", "sk-ant-KEYSECRET3333"
	f := newDockerFixture(t)
	f.spec.Read = ports.StaticToken(ports.NewToken(read, ports.IdentityCoder, ports.Scope{}, time.Now().Add(time.Hour)))
	f.spec.Push = ports.StaticToken(ports.NewToken(push, ports.IdentityCoder, ports.Scope{}, time.Now().Add(time.Hour)))
	f.d.PassEnv = []string{"ANTHROPIC_API_KEY"}
	f.env["ANTHROPIC_API_KEY"] = key
	os.WriteFile(filepath.Join(f.fake, "relay-req"), []byte("get\nprotocol=https\nhost=github.com\n\n"), 0o600)
	// The handler prints both tokens, as a careless agent might.
	f.mode("relay token " + read + " and " + push)
	f.spec.Command = []string{"agent-loop-claude", "implement"}
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls() {
		for _, s := range []string{read, push, key} {
			if strings.Contains(strings.Join(c.Args, " "), s) {
				t.Errorf("docker %s has a secret in its arguments", c.Args[0])
			}
			if strings.Contains(strings.Join(c.Env, " "), s) {
				t.Errorf("docker %s has a secret in its environment", c.Args[0])
			}
		}
	}
	// The secrets reach the handler only through the copied file.
	env := f.tarFiles(fakeContainer)["agent-loop/env"]
	if env == nil {
		t.Fatal("no secrets file copied in")
	}
	if env.Mode != 0o600 {
		t.Errorf("secrets file mode %o", env.Mode)
	}
	if data := env.PAXRecords["data"]; !strings.Contains(data, "export GH_TOKEN='"+read+"'") || !strings.Contains(data, "export ANTHROPIC_API_KEY='"+key+"'") {
		t.Errorf("secrets file = %q", data)
	}
	// The push token is served through the relay's stdin.
	resp, _ := os.ReadFile(filepath.Join(f.fake, "relay-resp"))
	if !strings.Contains(string(resp), `"id":7`) || !strings.Contains(string(resp), "password="+push) {
		t.Errorf("relay answer = %q", resp)
	}
	log := f.log()
	if strings.Contains(log, read) || strings.Contains(log, push) {
		t.Errorf("run log has a token: %q", log)
	}
	if !strings.Contains(log, "token ") {
		t.Errorf("run log lacks the handler's output: %q", log)
	}
}

func TestDockerRelayAnswersOnlyTheRepositorysHost(t *testing.T) {
	f := newDockerFixture(t)
	f.spec.Push = ports.StaticToken(ports.NewToken("ghs_PUSHSECRET2222", ports.IdentityCoder, ports.Scope{}, time.Now().Add(time.Hour)))
	os.WriteFile(filepath.Join(f.fake, "relay-req"), []byte("get\nprotocol=https\nhost=evil.example\n\n"), 0o600)
	f.mode("relay done")
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	resp, _ := os.ReadFile(filepath.Join(f.fake, "relay-resp"))
	if string(resp) != `{"id":7,"resp":""}`+"\n" {
		t.Errorf("relay answer = %q, want an empty answer", resp)
	}
}

// TestNFR7AC1_DockerHandlerThatNeverExitsIsKilledAndRemoved checks what the
// runner waits for and the order of its docker calls, not how long Run took:
// most of that is launching the docker CLI some ten times, which has no
// bound on a busy machine (#547). A late stop is caught by a race that a busy
// machine slows down too: once the limit is over, SIGKILL and the removal
// (three launches) must come before a 5 s sleep and ten launches are done.
func TestNFR7AC1_DockerHandlerThatNeverExitsIsKilledAndRemoved(t *testing.T) {
	const short, long = 300 * time.Millisecond, time.Minute
	for _, tc := range []struct {
		name, mode string
		termHangs  bool
		wrapper    bool // docker is a script that doesn't exec the CLI
		grace      time.Duration
		waits      []time.Duration // after the time limit
		killed     bool            // SIGKILL was needed
	}{
		{name: "hang", mode: "hang", grace: long, waits: []time.Duration{long}},
		{name: "ignore-term", mode: "ignore-term", grace: short, waits: []time.Duration{short, killWait}, killed: true},
		{name: "term call never returns", mode: "hang", termHangs: true, grace: short, waits: []time.Duration{short, killWait}, killed: true},
		{name: "wrapped term call never returns", mode: "hang", termHangs: true, wrapper: true, grace: short, waits: []time.Duration{short, killWait}, killed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDockerFixture(t)
			f.mode(tc.mode)
			if tc.termHangs {
				os.WriteFile(filepath.Join(f.fake, "term-hangs"), nil, 0o600)
			}
			f.spec.TimeLimit = time.Second
			f.d.KillGrace = tc.grace
			if tc.wrapper {
				f.d.Command = append([]string{"/bin/sh", "-c", `"$@"; exit $?`, "docker"}, f.d.Command...)
			}
			raceCtx, stopRace := context.WithCancel(context.Background())
			raceDone := make(chan struct{})
			limitOver := make(chan struct{})
			go func() {
				defer close(raceDone)
				select {
				case <-raceCtx.Done():
				case <-limitOver:
				}
				select {
				case <-raceCtx.Done():
				case <-time.After(5 * time.Second):
				}
				for i := 0; i < 10 && raceCtx.Err() == nil; i++ {
					exec.Command(f.self, "fake-docker", "race", strconv.Itoa(i)).Run()
				}
				if raceCtx.Err() == nil { // lost: let a runner that is stuck go on
					os.WriteFile(filepath.Join(f.fake, "release"), nil, 0o600)
				}
			}()
			w := &waits{ready: []func() bool{func() bool {
				_, err := os.Stat(filepath.Join(f.fake, "start.ready"))
				if err == nil {
					close(limitOver)
				}
				return err == nil
			}, func() bool {
				b, _ := os.ReadFile(filepath.Join(f.fake, "calls.jsonl"))
				return bytes.Contains(b, []byte(`["kill","--signal","TERM"`))
			}}}
			f.d.after = w.after
			out, err := f.d.Run(context.Background(), f.spec)
			stopRace()
			if err != nil {
				t.Fatal(err)
			}
			<-raceDone
			if !out.TimedOut || out.ExitCode != -1 {
				t.Errorf("outcome = %+v, want TimedOut and exit code -1", out)
			}
			if want := append([]time.Duration{f.spec.TimeLimit}, tc.waits...); !slices.Equal(w.got(), want) {
				t.Errorf("the runner waited for %v, want %v", w.got(), want)
			}
			term := f.index("kill", "--signal", "TERM", fakeContainer)
			if term < 0 {
				t.Fatalf("no docker kill --signal TERM: %v", f.calls())
			}
			kill := f.index("kill", fakeContainer)
			if tc.killed && kill < term {
				t.Errorf("no docker kill after the grace")
			}
			if !tc.killed && kill >= 0 {
				t.Errorf("docker kill for a handler that ended on SIGTERM")
			}
			if f.lastIndex("rm", "--force", fakeContainer, fakeContainer+"-egress") < max(term, kill) {
				t.Errorf("the container wasn't removed after it was killed")
			}
			if f.index("race", "9") >= 0 {
				t.Errorf("the container was stopped and removed long after the limit and the grace")
			}
		})
	}
}

// TestDockerCallSucceedsWhenAProcessItLeftHoldsItsOutput: the runner stops
// waiting for the output, and the call's own success stands.
func TestDockerCallSucceedsWhenAProcessItLeftHoldsItsOutput(t *testing.T) {
	d := &Docker{Command: []string{"/bin/sh", "-c", "echo out; sleep 5 &"}}
	if out, err := d.docker(context.Background(), nil, "create"); err != nil || out != "out" {
		t.Errorf("docker = %q, %v, want out", out, err)
	}
}

func TestDockerRunStoppedWhenCancelled(t *testing.T) {
	f := newDockerFixture(t)
	f.mode("hang")
	f.d.KillGrace = time.Minute // the fake ends on SIGTERM, however slowly it is sent
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { // cancel once the container runs
		for i := 0; i < 1000; i++ {
			if _, err := os.Stat(filepath.Join(f.fake, "start.pid")); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	_, err := f.d.Run(ctx, f.spec)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	calls := f.calls()
	if c := calls[len(calls)-1].Args; !slices.Equal(c, []string{"rm", "--force", fakeContainer, fakeContainer + "-egress"}) {
		t.Errorf("last call = %q, want the containers removed", c)
	}
	if f.index("kill", "--signal", "TERM", fakeContainer) < 0 {
		t.Errorf("the container wasn't stopped")
	}
}

// TestDockerRunRemovesEverythingAfterAFailedStart: whichever step of the
// start fails, the run's containers are removed and its io
// directory goes (work plan #164 D8, review R4).
func TestDockerRunRemovesEverythingAfterAFailedStart(t *testing.T) {
	proxy := fakeContainer + "-egress"
	for name, fail := range map[string]string{
		"proxy create":   "create --name " + proxy,
		"proxy cp":       "cp --archive - " + proxy + ":/tmp",
		"proxy start":    "start " + proxy,
		"proxy ready":    "exec " + proxy + " test -e /tmp/agent-loop/ready",
		"handler create": "create --name " + fakeContainer,
		"handler cp":     "cp --archive - " + fakeContainer + ":/tmp",
	} {
		t.Run(name, func(t *testing.T) {
			f := newDockerFixture(t)
			f.d.proxyWait = 300 * time.Millisecond
			os.WriteFile(filepath.Join(f.fake, "fail"), []byte(fail), 0o600)
			out, err := f.d.Run(context.Background(), f.spec)
			if err == nil {
				t.Fatal("the run didn't fail")
			}
			if out != (ports.RunOutcome{}) {
				t.Errorf("outcome = %+v, want none", out)
			}
			if f.index("start", "--attach", fakeContainer) >= 0 {
				t.Errorf("the handler started")
			}
			calls := f.calls()
			n := len(calls)
			if n < 1 || !slices.Equal(calls[n-1].Args, []string{"rm", "--force", fakeContainer, proxy}) {
				t.Errorf("calls end %q, want the containers removed", calls[max(0, n-1):])
			}
			if left, _ := os.ReadDir(f.d.TempRoot); len(left) != 0 {
				t.Errorf("left in the temp root: %v", left)
			}
		})
	}
}

func TestDockerRunExitCode(t *testing.T) {
	f := newDockerFixture(t)
	f.mode("exit 3")
	out, err := f.d.Run(context.Background(), f.spec)
	if err != nil || out.ExitCode != 3 || out.TimedOut {
		t.Errorf("outcome = %+v, %v", out, err)
	}
}

func TestDockerRunRefusals(t *testing.T) {
	for name, edit := range map[string]func(f *dockerFixture){
		"local runner":     func(f *dockerFixture) { f.spec.Runner = profile.RunnerLocal },
		"no image":         func(f *dockerFixture) { f.spec.Image = "" },
		"no egress":        func(f *dockerFixture) { f.spec.Egress = []string{"localhost"} },
		"reserved env":     func(f *dockerFixture) { f.spec.Env = map[string]string{"GH_TOKEN": "x"} },
		"sandbox env":      func(f *dockerFixture) { f.spec.Env = map[string]string{SandboxEnv: "none"} },
		"sandbox pass-env": func(f *dockerFixture) { f.d.PassEnv = []string{SandboxEnv} },
		"secret pass-env":  func(f *dockerFixture) { f.d.PassEnv = []string{"AGENT_LOOP_SECRET_X"} },
		"reserved cache":   func(f *dockerFixture) { f.spec.Caches = []string{"TMPDIR"} },
		"unmountable tree": func(f *dockerFixture) { f.spec.Dir.Path = "/tmp/a,b" },
		"root user":        func(f *dockerFixture) { f.d.User = "0:0" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newDockerFixture(t)
			edit(f)
			if _, err := f.d.Run(context.Background(), f.spec); err == nil {
				t.Fatal("run not refused")
			}
			if f.index("create") >= 0 {
				t.Errorf("a container was created")
			}
		})
	}
}

// TestDockerRunMakesTheCloneSelfContained: the shared clone's objects come
// from a cache that isn't mounted, so the run's tree gets its own (#164 D4).
func TestDockerRunMakesTheCloneSelfContained(t *testing.T) {
	f := newDockerFixture(t)
	src := filepath.Join(f.dir, "src")
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(f.dir, "init", "--quiet", src)
	git(src, "-c", "user.name=a", "-c", "user.email=a@b", "commit", "--quiet", "--allow-empty", "-m", "one")
	wt := filepath.Join(f.dir, "shared")
	git(f.dir, "clone", "--quiet", "--shared", src, wt)
	f.spec.Dir.Path = wt
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".git", "objects", "info", "alternates")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("alternates kept: %v", err)
	}
	os.RemoveAll(src)
	git(wt, "cat-file", "-e", "HEAD^{commit}")
	if h := git(wt, "config", "--local", "--get-all", "credential.helper"); h != "\n!node /tmp/agent-loop/credential.js /tmp/agent-loop/git.sock" && !strings.HasSuffix(h, "!node /tmp/agent-loop/credential.js /tmp/agent-loop/git.sock") {
		t.Errorf("credential.helper = %q", h)
	}
}

func TestDockerReachable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FAKE_DOCKER_DIR", dir)
	self, _ := os.Executable()
	cmd := []string{self, "fake-docker"}
	if !DockerReachable(context.Background(), cmd) {
		t.Errorf("an answering daemon isn't reachable")
	}
	os.WriteFile(filepath.Join(dir, "down"), nil, 0o600)
	if DockerReachable(context.Background(), cmd) {
		t.Errorf("a daemon that doesn't answer is reachable")
	}
	if DockerReachable(context.Background(), []string{filepath.Join(dir, "no-such-docker")}) {
		t.Errorf("a missing docker CLI is reachable")
	}
}

type recordingRunner struct{ got *[]string }

func (r recordingRunner) Run(_ context.Context, s ports.RunSpec) (ports.RunOutcome, error) {
	*r.got = append(*r.got, s.Runner)
	return ports.RunOutcome{}, nil
}

func TestFR14AC2_ByRunnerRunsDockerStagesWithTheDockerRunner(t *testing.T) {
	var local, docker []string
	b := ByRunner{Local: recordingRunner{&local}, Docker: recordingRunner{&docker}}
	for _, r := range []string{"", profile.RunnerLocal, profile.RunnerLocalUnsandboxed, profile.RunnerDocker} {
		if _, err := b.Run(context.Background(), ports.RunSpec{Runner: r}); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(docker, []string{profile.RunnerDocker}) || len(local) != 3 {
		t.Errorf("local ran %q, docker ran %q", local, docker)
	}
	if _, err := (ByRunner{Local: recordingRunner{&local}}).Run(context.Background(), ports.RunSpec{Runner: profile.RunnerDocker}); err == nil {
		t.Errorf("a docker stage ran on a worker with no docker runner")
	}
}

func (f *dockerFixture) rmCalls() [][]string {
	var out [][]string
	for _, c := range f.calls() {
		if c.Args[0] == "network" && c.Args[1] == "rm" || c.Args[0] == "rm" && c.Args[1] == "--force" && len(c.Args) > 2 {
			out = append(out, c.Args)
		}
	}
	return out
}

func TestNFR7AC1_RunsContainersCarryTheWorkersName(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	f.ownInstance()
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.createArgs(fakeContainer), InstanceLabel+"="+f.d.instance) || f.d.instance == "" {
		t.Errorf("instance label missing")
	}
	// The input and result directory names the instance too, which is what
	// the sweep relies on.
	mount := flagValues(f.createArgs(fakeContainer), "--mount")[1]
	if dir := strings.TrimPrefix(strings.Split(mount, ",")[1], "source="); !strings.HasPrefix(filepath.Base(dir), "al-io-"+f.d.instance+"-") {
		t.Errorf("the run's directory is %s", dir)
	}
	for _, name := range []string{fakeContainer, fakeContainer + "-egress"} {
		args := f.createArgs(name)
		if !slices.Contains(args, WorkerLabel+"=box-1") || !slices.Contains(args, RunLabel+"="+f.spec.RunID) {
			t.Errorf("%s: labels missing: %q", name, args)
		}
	}
}

func TestNFR7AC1_NoWorkerNameNoWorkerLabel(t *testing.T) {
	f := newDockerFixture(t)
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	for _, a := range f.createArgs(fakeContainer) {
		if strings.HasPrefix(a, WorkerLabel) {
			t.Errorf("label %q with no worker name", a)
		}
	}
	if n, err := f.d.Sweep(context.Background()); n != 0 || err != nil || f.index("ps") >= 0 {
		t.Errorf("a worker with no name swept: %d %v", n, err)
	}
}

func TestNFR7AC1_SweepRemovesLeftoversOfItsOwnNameWhoseRunsAreNotActive(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	me := f.ownInstance()
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\trun-a\t"+me+"\nc2\trun-live\t"+me+"\nc3\trun-b\t"+me+"\n"), 0o600)
	os.WriteFile(filepath.Join(f.fake, "net-out"), []byte("n1\trun-a\t"+me+"\nn2\trun-live\t"+me+"\n"), 0o600)
	done := f.d.track("run-live")
	n, err := f.d.Sweep(context.Background())
	if err != nil || n != 3 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	if got := f.rmCalls(); len(got) != 2 ||
		!slices.Equal(got[0], []string{"rm", "--force", "c1", "c3"}) ||
		!slices.Equal(got[1], []string{"network", "rm", "n1"}) {
		t.Errorf("removed %q", got)
	}
	// Only this worker's resources are asked for.
	i := f.index("ps")
	if want := "label=" + WorkerLabel + "=box-1"; !slices.Contains(f.calls()[i].Args, want) {
		t.Errorf("ps wasn't filtered by %q: %q", want, f.calls()[i].Args)
	}
	// A run that ended is no longer protected.
	done()
	if n, _ := f.d.Sweep(context.Background()); n != 5 {
		t.Errorf("after the run ended, Sweep = %d, want 5", n)
	}
}

func TestNFR7AC1_SweepWithNothingLeftRemovesNothing(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	f.ownInstance()
	if n, err := f.d.Sweep(context.Background()); n != 0 || err != nil || len(f.rmCalls()) != 0 {
		t.Errorf("Sweep = %d, %v, rm %q", n, err, f.rmCalls())
	}
}

func TestNFR7AC1_SweepReportsADaemonFailureAndStillTriesTheNetworks(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	os.WriteFile(filepath.Join(f.fake, "net-out"), []byte("n1\trun-a\t"+f.ownInstance()+"\n"), 0o600)
	os.WriteFile(filepath.Join(f.fake, "fail"), []byte("ps"), 0o600)
	n, err := f.d.Sweep(context.Background())
	if err == nil || n != 1 {
		t.Errorf("Sweep = %d, %v; want 1 and an error", n, err)
	}
}

func TestNFR7AC1_ARunInProgressIsNotSwept(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	me := f.ownInstance()
	f.mode("hang")
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { f.d.Run(ctx, f.spec); close(ended) }()
	for i := 0; i < 500; i++ {
		if _, err := os.Stat(filepath.Join(f.fake, "start.pid")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\t"+f.spec.RunID+"\t"+me+"\nc2\tother\t"+me+"\n"), 0o600)
	n, err := f.d.Sweep(context.Background())
	cancel()
	<-ended
	if err != nil || n != 1 {
		t.Errorf("Sweep = %d, %v, want 1", n, err)
	}
	for _, c := range f.rmCalls() {
		if slices.Contains(c, "c1") {
			t.Errorf("the running run's container was removed: %q", c)
		}
	}
	if len(f.d.active) != 0 {
		t.Errorf("active runs after the run ended: %v", f.d.active)
	}
}

func TestNFR7AC1_SweepEverySweepsAtOnceAndReports(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\trun-a\t"+f.ownInstance()+"\n"), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	var msgs []string
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		f.d.SweepEvery(ctx, 10*time.Millisecond, func(m string) { mu.Lock(); msgs = append(msgs, m); mu.Unlock() })
		close(done)
	}()
	for i := 0; i < 500; i++ {
		mu.Lock()
		n := len(msgs)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(msgs) == 0 || !strings.Contains(msgs[0], "removed 1") {
		t.Errorf("reports = %q", msgs)
	}
}

// ownInstance gives f.d its instance (and lock file), as a first run would.
func (f *dockerFixture) ownInstance() string {
	f.t.Helper()
	id, err := f.d.ensureInstance()
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { f.d.Close() })
	return id
}

func (f *dockerFixture) state() string {
	if f.stateDir == "" {
		f.stateDir = f.t.TempDir()
	}
	return f.stateDir
}

// otherProcess is a second Docker of the same worker name, as another
// worker process started with the same --name would be.
func (f *dockerFixture) otherProcess() (*Docker, string) {
	f.t.Helper()
	o := &Docker{Command: f.d.Command, Worker: f.d.Worker, StateDir: f.state(), Getenv: f.d.Getenv}
	id, err := o.ensureInstance()
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { o.Close() })
	return o, id
}

func (f *dockerFixture) lockPath(id string) string { return filepath.Join(f.state(), id+".lock") }

func TestNFR7AC1_SweepKeepsALiveSameNamedWorkersContainers(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	me := f.ownInstance()
	_, other := f.otherProcess() // alive: holds its lock
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\trun-x\t"+other+"\nc2\trun-y\t"+me+"\n"), 0o600)
	os.WriteFile(filepath.Join(f.fake, "net-out"), []byte("n1\trun-x\t"+other+"\n"), 0o600)
	n, err := f.d.Sweep(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	if got := f.rmCalls(); len(got) != 1 || !slices.Equal(got[0], []string{"rm", "--force", "c2"}) {
		t.Errorf("removed %q", got)
	}
	if _, err := os.Stat(f.lockPath(other)); err != nil {
		t.Errorf("a live instance's lock file went: %v", err)
	}
}

func TestNFR7AC1_SweepRemovesADeadInstancesContainersAndItsLockFile(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	f.ownInstance()
	o, other := f.otherProcess()
	o.Close() // the other process is gone; its lock file stays
	os.WriteFile(f.lockPath(other), nil, 0o600)
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\trun-x\t"+other+"\n"), 0o600)
	os.WriteFile(filepath.Join(f.fake, "net-out"), []byte("n1\trun-x\t"+other+"\n"), 0o600)
	n, err := f.d.Sweep(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	if _, err := os.Stat(f.lockPath(other)); !os.IsNotExist(err) {
		t.Errorf("the stale lock file stayed: %v", err)
	}
}

func TestNFR7AC1_SweepKeepsContainersWithNoInstanceOrNoLockFile(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	f.ownInstance()
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\trun-x\t\nc2\trun-y\tnosuchinstance\nc3\trun-z\t../x\n"), 0o600)
	if n, err := f.d.Sweep(context.Background()); n != 0 || err != nil || len(f.rmCalls()) != 0 {
		t.Errorf("Sweep = %d, %v, rm %q", n, err, f.rmCalls())
	}
}

func TestNFR7AC1_SweepSkipsMalformedLines(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	me := f.ownInstance()
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte(
		"no-tab-at-all\n"+
			"c1\trun-a\n"+ // instance column missing
			"c2\t\t"+me+"\n"+ // run label missing
			"\trun-b\t"+me+"\n"+ // no ID
			"c3\trun-c\t"+me+"\textra\n"+
			"\n"+
			"c4\trun-d\t"+me+"\n"), 0o600)
	n, err := f.d.Sweep(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	if got := f.rmCalls(); len(got) != 1 || !slices.Equal(got[0], []string{"rm", "--force", "c4"}) {
		t.Errorf("removed %q", got)
	}
}

func TestNFR7AC1_SweepEveryReportsAFailure(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	f.ownInstance()
	os.WriteFile(filepath.Join(f.fake, "fail"), []byte("ps"), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	var msgs []string
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		f.d.SweepEvery(ctx, time.Hour, func(m string) { mu.Lock(); msgs = append(msgs, m); mu.Unlock() })
		close(done)
	}()
	for i := 0; i < 500; i++ {
		mu.Lock()
		n := len(msgs)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "sweeping the containers a crashed worker left") {
		t.Errorf("reports = %q", msgs)
	}
}

func TestNFR7AC1_ARunNeedingNoInstanceWithoutAWorkerName(t *testing.T) {
	f := newDockerFixture(t)
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	if f.d.instance != "" {
		t.Errorf("an unnamed worker took an instance %q", f.d.instance)
	}
}

// blockedState is a state directory that can't be made: its parent is a
// regular file.
func blockedState(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	return filepath.Join(file, "instances")
}

func TestNFR7AC1_OpenFailsWhenTheInstanceLockCantBeTaken(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	f.d.StateDir = blockedState(t)
	if err := f.d.Open(); err == nil || !strings.Contains(err.Error(), "instance lock") {
		t.Fatalf("Open = %v", err)
	}
}

func TestNFR7AC1_NoContainerRunsWithoutTheInstanceLock(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	f.d.StateDir = blockedState(t)
	if _, err := f.d.Run(context.Background(), f.spec); err == nil || !strings.Contains(err.Error(), "instance lock") {
		t.Fatalf("Run = %v", err)
	}
	if n, err := f.d.Sweep(context.Background()); n != 0 || err == nil || !strings.Contains(err.Error(), "instance lock") {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	for _, c := range f.calls() {
		if c.Args[0] == "create" || c.Args[0] == "run" || c.Args[0] == "ps" {
			t.Errorf("docker ran %q without the lock", c.Args)
		}
	}
}

func TestNFR7AC1_OpenWithoutAWorkerNameTakesNoLock(t *testing.T) {
	f := newDockerFixture(t)
	if err := f.d.Open(); err != nil || f.d.instance != "" {
		t.Fatalf("Open = %v, instance %q", err, f.d.instance)
	}
}

func TestNFR7AC1_SweepKeepsADeadInstancesLockFileWhenARemovalFails(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	f.ownInstance()
	o, other := f.otherProcess()
	o.Close()
	os.WriteFile(f.lockPath(other), nil, 0o600)
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\trun-x\t"+other+"\n"), 0o600)
	os.WriteFile(filepath.Join(f.fake, "fail"), []byte("rm --force"), 0o600)
	if _, err := f.d.Sweep(context.Background()); err == nil {
		t.Fatal("Sweep hid the failed removal")
	}
	if _, err := os.Stat(f.lockPath(other)); err != nil {
		t.Errorf("the lock file went with its containers still there: %v", err)
	}
}

func TestNFR7AC1_CloseRemovesTheOwnLockFile(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	id := f.ownInstance()
	if _, err := os.Stat(f.lockPath(id)); err != nil {
		t.Fatal(err)
	}
	if err := f.d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.lockPath(id)); !os.IsNotExist(err) {
		t.Errorf("Close left its lock file: %v", err)
	}
}

func TestNFR7AC1_SweepDeletesUnheldLockFilesWithNoContainersAndKeepsHeldOnes(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	me := f.ownInstance()
	_, alive := f.otherProcess()
	gone := "0123456789abcdef0123456789abcdef"
	os.WriteFile(f.lockPath(gone), nil, 0o600)
	if _, err := f.d.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.lockPath(gone)); !os.IsNotExist(err) {
		t.Errorf("a gone process's lock file stayed: %v", err)
	}
	for _, id := range []string{me, alive} {
		if _, err := os.Stat(f.lockPath(id)); err != nil {
			t.Errorf("a live lock file went: %v", err)
		}
	}
}

func TestNFR7AC1_ALockFileReplacedUnderASweeperIsNotDead(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.lock")
	os.WriteFile(p, nil, 0o600)
	if l, ok := lockFileDead(p); !ok {
		t.Fatal("an unheld file was not dead")
	} else {
		l.f.Close()
	}
	// The path now names a different file than the one held.
	f, _ := os.Open(p)
	defer f.Close()
	os.Remove(p)
	os.WriteFile(p, nil, 0o600)
	if sameFile(p, f) {
		t.Errorf("a replaced file counted as the same")
	}
	if sameFile(filepath.Join(dir, "none"), f) {
		t.Errorf("a missing path counted as the same")
	}
}

// The tests below prove work plan #227.

func TestNFR7AC1_SweepKeepsTheLockFileOfACrashedWorkerWithAnotherName(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-A"
	f.ownInstance()
	b := &Docker{Command: f.d.Command, Worker: "box-B", StateDir: f.state(), Getenv: f.d.Getenv}
	bid, err := b.ensureInstance()
	if err != nil {
		t.Fatal(err)
	}
	b.lockFile.Close() // B crashes: its lock is no longer held, its file stays
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("cb\trun-b\t"+bid+"\tbox-B\n"), 0o600)
	n, err := f.d.Sweep(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("A's sweep = %d, %v", n, err)
	}
	if _, err := os.Stat(f.lockPath(bid)); err != nil {
		t.Fatalf("A's sweep deleted B's lock file: %v", err)
	}
	// B restarts under the same name: its sweep removes the containers,
	// then the stale lock file.
	b2 := &Docker{Command: f.d.Command, Worker: "box-B", StateDir: f.state(), Getenv: f.d.Getenv}
	if _, err := b2.ensureInstance(); err != nil {
		t.Fatal(err)
	}
	defer b2.Close()
	n, err = b2.Sweep(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("B's sweep = %d, %v", n, err)
	}
	if _, err := os.Stat(f.lockPath(bid)); !os.IsNotExist(err) {
		t.Errorf("the old lock file stayed: %v", err)
	}
}

func TestNFR7AC1_SweepKeepsALockFileWhoseInstanceListingFails(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-A"
	f.ownInstance()
	gone := "0123456789abcdef0123456789abcdef"
	os.WriteFile(f.lockPath(gone), nil, 0o600)
	os.WriteFile(filepath.Join(f.fake, "fail"), []byte("ps -a --filter label="+InstanceLabel), 0o600)
	if _, err := f.d.Sweep(context.Background()); err == nil {
		t.Fatal("Sweep hid the failed listing")
	}
	if _, err := os.Stat(f.lockPath(gone)); err != nil {
		t.Errorf("the lock file went though its containers couldn't be checked: %v", err)
	}
}

func TestNFR7AC1_StartingWorkerLockIsNeverProbeableBeforeItIsHeld(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-A"
	id := f.ownInstance()
	// The lock file is created under a name no sweep looks at and then
	// renamed: no *.lock file ever exists unlocked, and none is left over.
	if _, ok := lockFileDead(f.lockPath(id)); ok {
		t.Fatal("a started worker's lock file was probeable")
	}
	if m, _ := filepath.Glob(filepath.Join(f.state(), "*.starting")); len(m) != 0 {
		t.Errorf("temporary files left: %q", m)
	}
}

func TestNFR7AC1_ConcurrentSweepsNeverFailAStartingWorker(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-A"
	f.ownInstance()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				f.d.Sweep(context.Background())
			}
		}
	}()
	for i := 0; i < 20; i++ {
		w := &Docker{Command: f.d.Command, Worker: "box-B", StateDir: f.state(), Getenv: f.d.Getenv}
		if _, err := w.ensureInstance(); err != nil {
			t.Fatalf("start %d failed beside a sweep: %v", i, err)
		}
		w.Close()
	}
	close(stop)
	<-done
}

func TestNFR7AC1_CloseKeepsItsLockFileWhileAContainerRemains(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	id := f.ownInstance()
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\trun-x\t"+id+"\tbox-1\n"), 0o600)
	if err := f.d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.lockPath(id)); err != nil {
		t.Fatalf("Close deleted its lock file with a container left: %v", err)
	}
	// The lock is released, so a later sweep (a restarted worker) removes
	// the container and then the file.
	g := &Docker{Command: f.d.Command, Worker: "box-1", StateDir: f.state(), Getenv: f.d.Getenv}
	if _, err := g.ensureInstance(); err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if n, err := g.Sweep(context.Background()); err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	if _, err := os.Stat(f.lockPath(id)); !os.IsNotExist(err) {
		t.Errorf("the old lock file stayed: %v", err)
	}
}

func TestNFR7AC1_CloseKeepsItsLockFileWhenTheCheckFails(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	id := f.ownInstance()
	os.WriteFile(filepath.Join(f.fake, "fail"), []byte("ps -a"), 0o600)
	f.d.Close()
	if _, err := os.Stat(f.lockPath(id)); err != nil {
		t.Errorf("Close deleted its lock file without checking: %v", err)
	}
}

func TestNFR7AC1_SweepBetweenCreateAndLockDoesNotFailTheStartingWorker(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-A"
	f.ownInstance()
	ran := false
	b := &Docker{Command: f.d.Command, Worker: "box-B", StateDir: f.state(), Getenv: f.d.Getenv}
	b.afterCreate = func(path string) {
		ran = true
		if _, err := f.d.Sweep(context.Background()); err != nil {
			t.Errorf("sweep in the window: %v", err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the sweep removed the starting file: %v", err)
		}
	}
	id, err := b.ensureInstance()
	if err != nil {
		t.Fatalf("a sweep between create and lock failed the starting worker: %v", err)
	}
	defer b.Close()
	if !ran {
		t.Fatal("hook did not run")
	}
	// The lock is held: another process cannot take it.
	if _, dead := lockFileDead(f.lockPath(id)); dead {
		t.Error("the starting worker's lock file is not held")
	}
}

func TestNFR7AC1_SweepLeavesAnUnlockedStartingFileAlone(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-A"
	f.ownInstance()
	p := filepath.Join(f.state(), "0123456789abcdef0123456789abcdef.starting")
	os.WriteFile(p, nil, 0o600)
	if _, err := f.d.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	fh, err := os.Open(p)
	if err != nil {
		t.Fatalf("the sweep removed an unlocked .starting file: %v", err)
	}
	defer fh.Close()
	if err := syscall.Flock(int(fh.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the sweep held a lock on the .starting file: %v", err)
	}
}

func TestNFR7AC1_SweepKeepsALockFileWhoseInstanceHasOnlyANetwork(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-A"
	f.ownInstance()
	b := &Docker{Command: f.d.Command, Worker: "box-B", StateDir: f.state(), Getenv: f.d.Getenv}
	bid, err := b.ensureInstance()
	if err != nil {
		t.Fatal(err)
	}
	b.lockFile.Close()
	os.WriteFile(filepath.Join(f.fake, "net-out"), []byte("n1\trun-b\t"+bid+"\tbox-B\n"), 0o600)
	if n, err := f.d.Sweep(context.Background()); err != nil || n != 0 {
		t.Fatalf("sweep = %d, %v", n, err)
	}
	if _, err := os.Stat(f.lockPath(bid)); err != nil {
		t.Errorf("the sweep deleted the lock file of an instance with a network: %v", err)
	}
}

func TestNFR7AC1_CloseKeepsItsLockFileWhileANetworkRemains(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	id := f.ownInstance()
	os.WriteFile(filepath.Join(f.fake, "net-out"), []byte("n1\trun-x\t"+id+"\tbox-1\n"), 0o600)
	if err := f.d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.lockPath(id)); err != nil {
		t.Errorf("Close deleted its lock file with a network left: %v", err)
	}
}

// TestD13_DockerAgentSecretsStayOutOfTheContainerEnv: the stage's agent
// secrets reach the handler through the secrets file, never the container's
// configured env or the docker arguments, and are redacted from the log.
func TestD13_DockerAgentSecretsStayOutOfTheContainerEnv(t *testing.T) {
	const key = "sk-ant-DOCKERKEYSECRET4444"
	f := newDockerFixture(t)
	f.spec.AgentEnv = map[string]string{"ANTHROPIC_API_KEY": key}
	f.mode("print the key is " + key)
	f.spec.Command = []string{"agent-loop-claude", "implement"}
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls() {
		for _, s := range []string{key} {
			if strings.Contains(strings.Join(c.Args, " "), s) || strings.Contains(strings.Join(c.Env, " "), s) {
				t.Errorf("docker %s has %q in its arguments or environment", c.Args[0], s)
			}
		}
	}
	env := f.tarFiles(fakeContainer)["agent-loop/env"]
	if env == nil || !strings.Contains(env.PAXRecords["data"], "export ANTHROPIC_API_KEY='"+key+"'") {
		t.Fatalf("secrets file lacks the agent secret")
	}
	if log := f.log(); strings.Contains(log, key) {
		t.Errorf("run log has the key: %q", log)
	}
}

func TestD13_DockerRefusesAReservedAgentSecret(t *testing.T) {
	f := newDockerFixture(t)
	f.spec.AgentEnv = map[string]string{"GH_TOKEN": "x"}
	if _, err := f.d.Run(context.Background(), f.spec); err == nil {
		t.Fatal("a reserved agent secret was accepted")
	}
}

// TestD13_DockerRefusesAnAgentSecretAlsoInEnvOrPassEnv: a name in both
// agent_secrets and the run's Env or PassEnv is refused (work plan #283 D6).
func TestD13_DockerRefusesAnAgentSecretAlsoInEnvOrPassEnv(t *testing.T) {
	const key = "sk-ant-DOCKERCONFLICT4444"
	f := newDockerFixture(t)
	f.spec.AgentEnv = map[string]string{"ANTHROPIC_API_KEY": key}
	f.spec.Env = map[string]string{"ANTHROPIC_API_KEY": "other"}
	_, err := f.d.Run(context.Background(), f.spec)
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY is an agent secret") || strings.Contains(err.Error(), key) {
		t.Errorf("Env conflict: %v", err)
	}
	f = newDockerFixture(t)
	f.spec.AgentEnv = map[string]string{"ANTHROPIC_API_KEY": key}
	f.d.PassEnv = []string{"ANTHROPIC_API_KEY"}
	_, err = f.d.Run(context.Background(), f.spec)
	if err == nil || !strings.Contains(err.Error(), "agent secret") || strings.Contains(err.Error(), key) {
		t.Errorf("PassEnv conflict: %v", err)
	}
}

func TestD13_DockerRefusesABlankAgentSecret(t *testing.T) {
	f := newDockerFixture(t)
	f.spec.AgentEnv = map[string]string{"ANTHROPIC_API_KEY": " "}
	if _, err := f.d.Run(context.Background(), f.spec); err == nil {
		t.Fatal("a blank agent secret was accepted")
	}
}

// TestNFR7AC1_ASweepCallThatNeverReturnsIsGivenUpAndTheNextSweepRuns: each
// docker call of a sweep has its own time limit, whichever call hangs. The
// timeout is reported, and a later sweep removes what is left (#596 R4).
func TestNFR7AC1_ASweepCallThatNeverReturnsIsGivenUpAndTheNextSweepRuns(t *testing.T) {
	for _, tc := range []struct{ name, hangs, call string }{
		{"container listing", "ps -a --filter label=" + WorkerLabel, "docker ps"},
		{"network listing", "network ls", "docker network"},
		{"container removal", "rm --force", "docker rm"},
		{"lock file check", "ps -a --filter label=" + InstanceLabel, "docker ps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDockerFixture(t)
			f.d.Worker = "box-1"
			me := f.ownInstance()
			stale := f.lockPath("0123456789abcdef0123456789abcdef")
			os.WriteFile(stale, nil, 0o600)
			os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\trun-x\t"+me+"\n"), 0o600)
			hangs := filepath.Join(f.fake, "hangs")
			os.WriteFile(hangs, []byte(tc.hangs), 0o600)
			// Only the call that hangs is cut short, so a slow machine can't
			// fail the others.
			f.d.limits = func(args []string) time.Duration {
				if _, err := os.Stat(hangs); err == nil && strings.HasPrefix(strings.Join(args, " "), tc.hangs) {
					return 300 * time.Millisecond
				}
				return time.Minute
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			msgs := make(chan string, 100)
			done := make(chan struct{})
			go func() {
				defer close(done)
				f.d.SweepEvery(ctx, 10*time.Millisecond, func(m string) {
					select {
					case msgs <- m:
					default:
					}
				})
			}()
			timeout := time.After(time.Minute)
			select {
			case m := <-msgs:
				if !strings.Contains(m, tc.call+": no answer within 300ms") {
					t.Errorf("report = %q, want the call that timed out", m)
				}
			case <-timeout:
				t.Fatal("a docker call that never returns blocked the sweep")
			}
			os.Remove(hangs)
			for { // a later sweep finishes the work
				_, err := os.Stat(stale)
				if os.IsNotExist(err) && f.index("rm", "--force", "c1") >= 0 {
					break
				}
				select {
				case <-timeout:
					t.Fatal("no later sweep removed the leftovers")
				case <-time.After(20 * time.Millisecond):
				}
			}
			cancel()
			<-done
		})
	}
}

// TestNFR7AC1_FailedKillAndRemoveCallsAreLogged: a `docker kill` or `docker
// rm` that fails is logged with the run and the container (#596 R5).
func TestNFR7AC1_FailedKillAndRemoveCallsAreLogged(t *testing.T) {
	for _, tc := range []struct {
		name, mode, fail, msg string
	}{
		{"SIGTERM", "ignore-term", "kill --signal TERM", "docker kill --signal TERM failed"},
		{"SIGKILL", "ignore-term", "kill " + fakeContainer, "docker kill failed"},
		{"removal", "exit 0", "rm --force", "docker rm failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDockerFixture(t)
			f.mode(tc.mode)
			os.WriteFile(filepath.Join(f.fake, "fail"), []byte(tc.fail), 0o600)
			f.spec.TimeLimit = time.Second
			if tc.mode == "exit 0" {
				f.spec.TimeLimit = time.Minute
			}
			if tc.name == "SIGTERM" {
				f.d.KillGrace = 5 * time.Second // time for the call itself to fail
			}
			f.d.after = func(d time.Duration) <-chan time.Time {
				if d == killWait {
					d = 100 * time.Millisecond // the fake CLI then goes, though SIGKILL failed
				}
				return time.After(d)
			}
			if _, err := f.d.Run(context.Background(), f.spec); err != nil {
				t.Fatal(err)
			}
			got := f.logged.String()
			for _, want := range []string{tc.msg, "run_id=" + f.spec.RunID, fakeContainer, "fake docker: failed"} {
				if !strings.Contains(got, want) {
					t.Errorf("log has no %q:\n%s", want, got)
				}
			}
		})
	}
}

// TestNFR7AC1_ASigtermCallThatNeverReturnsIsLogged: it is given up at the
// grace, and the log says so (#596 R5).
func TestNFR7AC1_ASigtermCallThatNeverReturnsIsLogged(t *testing.T) {
	f := newDockerFixture(t)
	f.mode("hang")
	os.WriteFile(filepath.Join(f.fake, "term-hangs"), nil, 0o600)
	f.spec.TimeLimit = time.Second
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	if got := f.logged.String(); !strings.Contains(got, "docker kill --signal TERM failed") || !strings.Contains(got, "no answer within 300ms") {
		t.Errorf("log = %q", got)
	}
}

// TestNFR7AC1_AKillOrRemoveThatNeverReturnsIsGivenUpAndLogged: the run's
// outcome doesn't change (#596 D2).
func TestNFR7AC1_AKillOrRemoveThatNeverReturnsIsGivenUpAndLogged(t *testing.T) {
	for _, tc := range []struct {
		name, mode, hangs, msg string
		timedOut               bool
	}{
		{"SIGKILL", "ignore-term", "kill " + fakeContainer, "docker kill failed", true},
		{"removal", "exit 0", "rm --force", "docker rm failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDockerFixture(t)
			f.mode(tc.mode)
			os.WriteFile(filepath.Join(f.fake, "hangs"), []byte(tc.hangs), 0o600)
			f.spec.TimeLimit = time.Minute
			if tc.timedOut {
				f.spec.TimeLimit = time.Second
			}
			f.d.limits = func(args []string) time.Duration {
				if strings.HasPrefix(strings.Join(args, " "), tc.hangs) {
					return 300 * time.Millisecond
				}
				return time.Minute
			}
			f.d.after = func(d time.Duration) <-chan time.Time {
				if d == killWait {
					d = 100 * time.Millisecond // the fake CLI then goes, though SIGKILL hung
				}
				return time.After(d)
			}
			out, err := f.d.Run(context.Background(), f.spec)
			if err != nil || out.TimedOut != tc.timedOut {
				t.Fatalf("timed out %v, err %v, want timed out %v", out.TimedOut, err, tc.timedOut)
			}
			got := f.logged.String()
			for _, want := range []string{tc.msg, "run_id=" + f.spec.RunID, fakeContainer, "no answer within 300ms"} {
				if !strings.Contains(got, want) {
					t.Errorf("log has no %q:\n%s", want, got)
				}
			}
		})
	}
}

// TestNFR7AC1_BoundedDockerCallsGetOneMinute: the limit a real worker uses
// (#596 D1).
func TestNFR7AC1_BoundedDockerCallsGetOneMinute(t *testing.T) {
	if got := (&Docker{}).limit([]string{"ps"}); got != time.Minute {
		t.Errorf("limit = %s, want 1m", got)
	}
}

// TestNFR7AC1_OnlyAKillMayFindTheContainerStopped: a container that exits
// just before the kill is no failure, but one that rm leaves is (#596 D3).
func TestNFR7AC1_OnlyAKillMayFindTheContainerStopped(t *testing.T) {
	f := newDockerFixture(t)
	err := errors.New("Error response from daemon: cannot kill container: a: container 1f is not running")
	f.d.logFailed("docker kill", "r", err, "a")
	f.d.logFailed("docker kill --signal TERM", "r", err, "a")
	if got := f.logged.String(); got != "" {
		t.Errorf("a kill logged %q", got)
	}
	f.d.logFailed("docker rm", "r", err, "a")
	if f.logged.String() == "" {
		t.Error("a failed rm was not logged")
	}
}

// TestNFR7AC1_StoppingAndRemovingLogsNothingWhenNothingFailed: neither a
// clean stop, nor a container that is already gone, is a failure.
func TestNFR7AC1_StoppingAndRemovingLogsNothingWhenNothingFailed(t *testing.T) {
	t.Run("clean stop", func(t *testing.T) {
		f := newDockerFixture(t)
		f.mode("hang")
		f.spec.TimeLimit = time.Second
		f.d.KillGrace = time.Minute
		if _, err := f.d.Run(context.Background(), f.spec); err != nil {
			t.Fatal(err)
		}
		if got := f.logged.String(); got != "" {
			t.Errorf("logged %q", got)
		}
	})
	for _, tc := range []struct {
		name, stderr string
		logs         bool
	}{
		{"already gone", "Error response from daemon: No such container: a\nError: No such container: b", false},
		{"one gone, one stuck", "Error: No such container: a\nError: driver failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDockerFixture(t)
			os.WriteFile(filepath.Join(f.fake, "fail"), []byte("rm --force"), 0o600)
			os.WriteFile(filepath.Join(f.fake, "fail-with"), []byte(tc.stderr), 0o600)
			if _, err := f.d.Run(context.Background(), f.spec); err != nil {
				t.Fatal(err)
			}
			if got := f.logged.String(); (got != "") != tc.logs {
				t.Errorf("logged %q, want a message: %v", got, tc.logs)
			}
		})
	}
}

// TestIssue689_ADockerRunKeepsTheTreesGitConfig: after a run, git on the host
// works with the tree's config from before it, whatever the run changed.
func TestIssue689_ADockerRunKeepsTheTreesGitConfig(t *testing.T) {
	const missing = "1111111111111111111111111111111111111111"
	f := newDockerFixture(t)
	tree := f.spec.Dir.Path
	t.Setenv("FAKE_DOCKER_TREE", tree)
	ran := filepath.Join(t.TempDir(), "ran")
	change := fmt.Sprintf(`cat >> .git/config <<'X'
[extensions]
	partialClone = other
[remote "other"]
	url = ext::touch %s
	promisor = true
[protocol "ext"]
	allow = always
[core]
	fsmonitor = touch %s
X
git config core.repositoryformatversion 1
mkdir -p .git/hooks .git/objects/info
printf '#!/bin/sh\ntouch %s\n' > .git/hooks/pre-push; chmod +x .git/hooks/pre-push
echo /nowhere/objects > .git/objects/info/alternates
echo x > .git/config.worktree`, ran, ran, ran)
	host := func() {
		for _, args := range [][]string{{"cat-file", "-e", missing}, {"status"}} {
			c := exec.Command("git", append([]string{"-C", tree}, args...)...)
			c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
			c.Run()
		}
	}

	// Without the runner, git uses the changed config.
	config, err := os.ReadFile(filepath.Join(tree, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", change)
	c.Dir = tree
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	host()
	if err := os.Remove(ran); err != nil {
		t.Fatalf("git didn't use the changed config, so this test proves nothing: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tree, ".git", "config"), config, 0o600); err != nil {
		t.Fatal(err)
	}

	f.mode("sh " + change)
	if out, err := f.d.Run(context.Background(), f.spec); err != nil || out.ExitCode != 0 {
		log, _ := os.ReadFile(f.spec.LogPath)
		t.Fatalf("Run = %+v, %v\n%s", out, err, log)
	}
	host()
	if _, err := os.Stat(ran); err == nil {
		t.Error("git on the host used the config that the run wrote")
	}
	for _, p := range []string{"hooks", "config.worktree", "objects/info/alternates"} {
		if _, err := os.Lstat(filepath.Join(tree, ".git", p)); err == nil {
			t.Errorf(".git/%s is still there", p)
		}
	}
	if out, err := exec.Command("git", "-C", tree, "config", "--local", "--get", "credential.helper", "credential").CombinedOutput(); err != nil {
		t.Errorf("the run's own git config is gone: %v %s", err, out)
	}
}

// TestIssue689_ADockerRunThatReplacesItsGitDirectoryFails: the config is only
// put back in the tree's own .git, never in another repository.
func TestIssue689_ADockerRunThatReplacesItsGitDirectoryFails(t *testing.T) {
	other := filepath.Join(t.TempDir(), "other")
	if out, err := exec.Command("git", "init", "--quiet", other).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	config, err := os.ReadFile(filepath.Join(other, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		".git is a link":         "rm -rf .git && ln -s " + other + "/.git .git",
		".git is a file":         "rm -rf .git && echo 'gitdir: " + other + "/.git' > .git",
		".git is gone":           "rm -rf .git",
		"the objects are a link": "rm -rf .git/objects && ln -s " + other + "/.git/objects .git/objects",
	} {
		t.Run(name, func(t *testing.T) {
			f := newDockerFixture(t)
			t.Setenv("FAKE_DOCKER_TREE", f.spec.Dir.Path)
			f.mode("sh " + script)
			if out, err := f.d.Run(context.Background(), f.spec); err == nil || !strings.Contains(err.Error(), "the run") {
				t.Errorf("Run = %+v, %v; want an error", out, err)
			}
			if got, _ := os.ReadFile(filepath.Join(other, ".git", "config")); !bytes.Equal(got, config) {
				t.Errorf("the other repository's config is now %q", got)
			}
			if _, err := os.Stat(filepath.Join(other, ".git", "hooks")); err != nil {
				t.Errorf("the other repository's hooks: %v", err)
			}
		})
	}
}
