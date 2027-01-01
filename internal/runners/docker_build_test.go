package runners

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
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

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
)

const testBase = "ghcr.io/mayusuk/agent-loop-base:0.6.0"

// fakeImages is the fake docker's image store and builder. An image is local
// when the file image-<ref> exists, which holds its base label; an image that
// isn't an environment's is local and labelled unless "missing" exists. A
// build keeps a copy of its Dockerfile and context in built-<n>, and
// build-mode scripts it.
func fakeImages(dir string, args []string) int {
	file := func(ref string) string { return filepath.Join(dir, "image-"+strings.ReplaceAll(ref, "/", "_")) }
	read := func(n string) string { b, _ := os.ReadFile(filepath.Join(dir, n)); return string(b) }
	ref := args[len(args)-1]
	switch args[0] {
	case "pull":
		fmt.Println("Pulling " + ref)
		if read("pull-mode") == "daemon-dies" {
			os.WriteFile(filepath.Join(dir, "down"), nil, 0o600)
			return 1
		}
		os.WriteFile(file(ref), []byte(read("pulled-label")), 0o600)
		return 0
	case "image":
		if b, err := os.ReadFile(file(ref)); err == nil {
			fmt.Println(string(b))
			return 0
		}
		if _, err := os.Stat(filepath.Join(dir, "missing")); err == nil || strings.HasPrefix(ref, EnvironmentImage) {
			fmt.Fprintln(os.Stderr, "Error response from daemon: No such image: "+ref)
			return 1
		}
		fmt.Println("0.6.0")
		return 0
	}
	n := 1
	for ; os.Mkdir(filepath.Join(dir, "built-"+strconv.Itoa(n)), 0o700) != nil; n++ {
	}
	kept := filepath.Join(dir, "built-"+strconv.Itoa(n))
	df := args[slices.Index(args, "--file")+1]
	os.CopyFS(filepath.Join(kept, "dockerfile"), os.DirFS(filepath.Dir(df)))
	exec.Command("cp", "-Rp", ref, filepath.Join(kept, "context")).Run()
	config, _ := os.ReadFile(filepath.Join(os.Getenv("DOCKER_CONFIG"), "config.json"))
	os.WriteFile(filepath.Join(kept, "config.json"), config, 0o600)
	plugins, _ := os.Readlink(filepath.Join(os.Getenv("DOCKER_CONFIG"), "cli-plugins"))
	os.WriteFile(filepath.Join(kept, "cli-plugins"), []byte(plugins), 0o600)

	fmt.Println("#5 RUN make tools")
	switch read("build-mode") {
	case "fail":
		fmt.Fprintln(os.Stderr, "ERROR: make: no such command")
		return 1
	case "fail-17":
		return 17
	case "killed":
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	case "daemon-dies":
		os.WriteFile(filepath.Join(dir, "down"), nil, 0o600)
		return 1
	case "hang", "hang-plugin-ignores-term":
		// The handler comes first: the plugin's PID file tells the test that
		// this process is ready for SIGTERM too (#700).
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		// The buildx plugin: a process of its own.
		trap := `trap 'echo > "$0.term"; exit' TERM; `
		if read("build-mode") != "hang" {
			trap = `trap "" TERM; `
		}
		exec.Command("sh", "-c", trap+`echo $$ > "$0.tmp"; mv "$0.tmp" "$0"; while :; do sleep 0.05; done`, filepath.Join(dir, "plugin.pid")).Start()
		<-ch
		os.WriteFile(filepath.Join(dir, "build-term"), nil, 0o600)
		return 1
	case "slow":
		time.Sleep(300 * time.Millisecond)
	}
	label := "0.6.0"
	if read("build-mode") == "no-label" {
		label = ""
	}
	os.WriteFile(file(args[slices.Index(args, "--tag")+1]), []byte(label), 0o600)
	return 0
}

type buildFixture struct {
	*dockerFixture
	b ports.EnvironmentBuild
}

func newBuildFixture(t *testing.T) *buildFixture {
	f := &buildFixture{dockerFixture: newDockerFixture(t)}
	// A build's docker CLI gets none of the test's own variables.
	f.d.Command = []string{"env", "FAKE_DOCKER_DIR=" + f.fake, "GORACE=atexit_sleep_ms=0", f.self, "fake-docker"}
	owner := t.TempDir()
	os.Mkdir(filepath.Join(owner, "cli-plugins"), 0o700)
	os.WriteFile(filepath.Join(owner, "config.json"), []byte(`{"auths":{"ghcr.io":{"auth":"b3duZXI6bG9naW4="}},"credsStore":"osxkeychain","currentContext":"desktop-linux","cliPluginsExtraDirs":["/opt/plugins"],"proxies":{"default":{"httpProxy":"http://u:p@proxy"}}}`), 0o600)
	f.env["DOCKER_CONFIG"] = owner
	f.b = ports.EnvironmentBuild{RunID: "r-1", Project: "My_App", Tree: t.TempDir(), Dockerfile: "agent/Dockerfile", Context: ".",
		LogPath: filepath.Join(t.TempDir(), "run.log")}
	f.write("agent/Dockerfile", "FROM "+testBase+"\nCOPY . /src\n")
	f.write("tool.sh", "#!/bin/sh\n")
	return f
}

func (f *buildFixture) write(name, data string) {
	f.t.Helper()
	p := filepath.Join(f.b.Tree, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *buildFixture) set(name, data string) {
	os.WriteFile(filepath.Join(f.fake, name), []byte(data), 0o600)
}

func (f *buildFixture) build() (string, error) {
	return f.d.BuildEnvironment(context.Background(), f.b)
}

func (f *buildFixture) must() string {
	f.t.Helper()
	image, err := f.build()
	if err != nil {
		f.t.Fatal(err)
	}
	return image
}

func (f *buildFixture) log() string { b, _ := os.ReadFile(f.b.LogPath); return string(b) }

func (f *buildFixture) count(verb string) int {
	n := 0
	for _, c := range f.calls() {
		if c.Args[0] == verb {
			n++
		}
	}
	return n
}

// clean checks that a build left no container and no files.
func (f *buildFixture) clean() {
	f.t.Helper()
	if left, _ := os.ReadDir(f.d.TempRoot); len(left) != 0 {
		f.t.Errorf("left in the temp root: %v", left)
	}
	// Not after the last start: that call runs on its own and can come after
	// the removal, when there is no container left to start (#660).
	if f.lastIndex("rm", "--force", "al-r-1-build-egress") < f.lastIndex("create") {
		f.t.Error("the build's egress proxy wasn't removed")
	}
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	if len(f.d.building) != 0 || len(f.d.active) != 0 {
		f.t.Errorf("still building %v, active %v", f.d.building, f.d.active)
	}
}

// TestD53_TheImagesNameIsTheSpecsHash works the name out from TECHNICAL-SPEC
// §7.2 "The image's name" by hand.
func TestD53_TheImagesNameIsTheSpecsHash(t *testing.T) {
	f := newBuildFixture(t)
	f.b.Context = "ctx"
	f.write("ctx/b.txt", "bee")
	f.write("ctx/a/run", "x")
	os.Chmod(filepath.Join(f.b.Tree, "ctx/a/run"), 0o700)
	f.write("ctx/a.txt", "")
	os.Symlink("/etc/passwd", filepath.Join(f.b.Tree, "ctx/link"))
	f.write("ctx/.git/config", "secret")
	os.Mkdir(filepath.Join(f.b.Tree, "ctx/empty"), 0o755)
	df := "FROM " + testBase + "\nCOPY . /src\n"
	sum := sha256.Sum256([]byte("agent-loop-env 1\x00" +
		"dockerfile\x00" + strconv.Itoa(len(df)) + "\x00" + df +
		"file\x00a.txt\x00644\x000\x00" +
		"file\x00a/run\x00755\x001\x00x" +
		"file\x00b.txt\x00644\x003\x00bee" +
		"link\x00link\x0011\x00/etc/passwd"))
	want := "agent-loop-env/my-app:" + hex.EncodeToString(sum[:])
	if got := f.must(); got != want {
		t.Fatalf("image = %s\nwant    %s", got, want)
	}

	// The build got exactly those files, readable whatever the worker's umask.
	var got []string
	root := filepath.Join(f.fake, "built-1", "context")
	filepath.WalkDir(root, func(p string, e fs.DirEntry, _ error) error {
		rel, _ := filepath.Rel(root, p)
		fi, _ := e.Info()
		got = append(got, rel+" "+fi.Mode().String())
		return nil
	})
	if want := []string{". drwxr-xr-x", "a drwxr-xr-x", "a/run -rwxr-xr-x", "a.txt -rw-r--r--", "b.txt -rw-r--r--"}; !slices.Equal(got[:len(want)], want) || len(got) != len(want)+1 || !strings.HasPrefix(got[len(want)], "link L") {
		t.Errorf("context = %q", got)
	}
	f.clean()
}

func TestD53_ProjectNames(t *testing.T) {
	f := newBuildFixture(t)
	f.b.Project = "A.b__c-._D-"
	if got := f.must(); !strings.HasPrefix(got, "agent-loop-env/a-b-c-d:") {
		t.Errorf("image = %s", got)
	}
}

// TestD53_TheSameContentIsBuiltOnce: the same files need one build, and a
// change to the Dockerfile or the context another, which leaves the first
// image alone.
func TestD53_TheSameContentIsBuiltOnce(t *testing.T) {
	f := newBuildFixture(t)
	first := f.must()
	if again := f.must(); again != first || f.count("build") != 1 {
		t.Fatalf("again = %s, %d builds", again, f.count("build"))
	}
	f.write("tool.sh", "#!/bin/sh\necho\n")
	second := f.must()
	f.write("agent/Dockerfile", "FROM "+testBase+"\nCOPY . /src2\n")
	third := f.must()
	if first == second || second == third || f.count("build") != 3 {
		t.Fatalf("images %s %s %s, %d builds", first, second, third, f.count("build"))
	}
	if i := f.index("image", "rm"); i >= 0 {
		t.Error("an image was removed")
	}
}

// TestD53_ConcurrentRunsShareOneBuild: two runs that need the same missing
// image cause one build.
func TestD53_ConcurrentRunsShareOneBuild(t *testing.T) {
	f := newBuildFixture(t)
	f.set("build-mode", "slow")
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := f.b
			b.RunID = fmt.Sprintf("r-%d", i)
			if _, err := f.d.BuildEnvironment(context.Background(), b); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := f.count("build"); n != 1 {
		t.Errorf("%d builds, want 1", n)
	}
}

// TestD53_AWaitingRunCanBeStopped: a run that waits for another's build ends
// with its own context, and the build goes on.
func TestD53_AWaitingRunCanBeStopped(t *testing.T) {
	f := newBuildFixture(t)
	done, err := f.d.lockBuild(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := f.d.lockBuild(ctx, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	done()
	next, err := f.d.lockBuild(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	next()
}

// TestD53_NoSecretReachesTheBuild checks the whole command line and
// environment of every docker call that builds or pulls.
func TestD53_NoSecretReachesTheBuild(t *testing.T) {
	f := newBuildFixture(t)
	f.set("missing", "")
	f.set("pulled-label", "0.6.0")
	for k, v := range map[string]string{
		"AGENT_LOOP_SECRET_CODER": "s3cret", "GH_TOKEN": "s3cret", "GITHUB_TOKEN": "s3cret", "ANTHROPIC_API_KEY": "s3cret",
		"CLAUDE_CODE_OAUTH_TOKEN": "s3cret", "HTTPS_PROXY": "http://u:s3cret@proxy", "DOCKER_AUTH_CONFIG": "s3cret",
		"DOCKER_DEFAULT_PLATFORM": "linux/s390x", "BUILDX_BUILDER": "other", "BUILDX_CONFIG": "/other", "DOCKER_BUILDKIT": "0",
		"DOCKER_CONTEXT": "remote", "SSH_AUTH_SOCK": "/agent.sock", "XDG_RUNTIME_DIR": "/run/user/1",
	} {
		t.Setenv(k, v)
	}
	image := f.must()
	sum := strings.TrimPrefix(image, "agent-loop-env/my-app:")

	allowed := []string{"PATH", "HOME", "TMPDIR", "SSH_AUTH_SOCK", "DOCKER_CONTEXT", "XDG_RUNTIME_DIR", "DOCKER_CONFIG", "DOCKER_BUILDKIT",
		"FAKE_DOCKER_DIR", "GORACE", // the fake's own
		"__CF_USER_TEXT_ENCODING"} // set by macOS in every process
	checked := 0
	for _, c := range f.calls() {
		if c.Args[0] != "build" && c.Args[0] != "pull" {
			continue
		}
		checked++
		if s := strings.Join(slices.Concat(c.Args, c.Env), "\n"); strings.Contains(s, "s3cret") || strings.Contains(s, "AGENT_LOOP_SECRET") {
			t.Errorf("%s carries a secret:\n%s", c.Args[0], s)
		}
		for _, kv := range c.Env {
			k, v, _ := strings.Cut(kv, "=")
			if !slices.Contains(allowed, k) && !strings.HasPrefix(k, "XDG_") {
				t.Errorf("%s has the variable %s", c.Args[0], k)
			}
			if k == "DOCKER_BUILDKIT" && v != "1" || k == "DOCKER_CONFIG" && v == f.env["DOCKER_CONFIG"] {
				t.Errorf("%s has %s", c.Args[0], kv)
			}
		}
	}
	if checked != 2 {
		t.Fatalf("%d calls checked, want the pull and the build", checked)
	}

	args := f.calls()[f.index("build")].Args
	tmp := filepath.Dir(args[len(args)-1])
	proxy := "http://172.17.0.9:3128"
	want := []string{"build", "--progress", "plain", "--tag", image, "--file", tmp + "/dockerfile/Dockerfile",
		"--build-arg", "BUILDKIT_CACHE_MOUNT_NS=" + sum,
		"--build-arg", "HTTPS_PROXY=" + proxy, "--build-arg", "HTTP_PROXY=" + proxy,
		"--build-arg", "https_proxy=" + proxy, "--build-arg", "http_proxy=" + proxy,
		"--build-arg", "NO_PROXY=localhost,127.0.0.1,::1", "--build-arg", "no_proxy=localhost,127.0.0.1,::1", tmp + "/context"}
	if !slices.Equal(args, want) {
		t.Errorf("args = %q\nwant   %q", args, want)
	}

	// The Docker config names the owner's context and plugins, and no login.
	cfg, _ := os.ReadFile(filepath.Join(f.fake, "built-1", "config.json"))
	if want := `{"currentContext":"desktop-linux","cliPluginsExtraDirs":["/opt/plugins"],"auths":{"agent-loop.invalid":{}}}`; string(cfg) != want {
		t.Errorf("config.json = %s", cfg)
	}
	if l, _ := os.ReadFile(filepath.Join(f.fake, "built-1", "cli-plugins")); string(l) != filepath.Join(f.env["DOCKER_CONFIG"], "cli-plugins") {
		t.Errorf("cli-plugins leads to %q", l)
	}
	f.clean()
	if _, err := os.Stat(filepath.Join(f.env["DOCKER_CONFIG"], "cli-plugins")); err != nil {
		t.Errorf("the owner's plugins: %v", err)
	}
}

// TestD53_DockerBuildsTheBytesThatWereChecked: the tree changes after the
// copy was made and hashed; the build still gets what was checked.
func TestD53_DockerBuildsTheBytesThatWereChecked(t *testing.T) {
	f := newBuildFixture(t)
	good, _ := os.ReadFile(filepath.Join(f.b.Tree, "agent/Dockerfile"))
	f.set("version", "28.1.0")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // swap both files as soon as the daemon was asked
		defer wg.Done()
		for f.index("version") < 0 {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
		f.write("agent/Dockerfile", "FROM evil\n")
		f.write("tool.sh", "evil")
	}()
	f.must()
	close(stop)
	wg.Wait()
	if b, _ := os.ReadFile(filepath.Join(f.fake, "built-1/dockerfile/Dockerfile")); string(b) != string(good) {
		t.Errorf("built Dockerfile = %q", b)
	}
	for name, want := range map[string]string{"agent/Dockerfile": string(good), "tool.sh": "#!/bin/sh\n"} {
		if b, _ := os.ReadFile(filepath.Join(f.fake, "built-1/context", name)); string(b) != want {
			t.Errorf("built %s = %q", name, b)
		}
	}
}

func TestD53_IgnoreFiles(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"the context's own", map[string]string{".dockerignore": "# c\n*.log\nout\n!out/keep\n**/tmp\n"},
			[]string{".dockerignore", "agent/Dockerfile", "out/keep", "tool.sh"}},
		{"the Dockerfile's wins", map[string]string{".dockerignore": "*\n", "agent/Dockerfile.dockerignore": "agent\nout\n.dockerignore\n"},
			[]string{"a.log", "sub/tmp/x", "tool.sh"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBuildFixture(t)
			for _, n := range []string{"a.log", "out/keep", "out/drop", "sub/tmp/x"} {
				f.write(n, "x")
			}
			for n, s := range c.files {
				f.write(n, s)
			}
			f.must()
			var got []string
			root := filepath.Join(f.fake, "built-1", "context")
			filepath.WalkDir(root, func(p string, e fs.DirEntry, _ error) error {
				if rel, _ := filepath.Rel(root, p); !e.IsDir() {
					got = append(got, rel)
				}
				return nil
			})
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("context = %q, want %q", got, c.want)
			}
			// Docker finds this ignore file first, so it applies no other.
			if b, _ := os.ReadFile(filepath.Join(f.fake, "built-1/dockerfile/Dockerfile.dockerignore")); !strings.HasPrefix(string(b), "#") || strings.Count(string(b), "\n") != 1 {
				t.Errorf("the build's ignore file = %q", b)
			}
		})
	}
}

// TestD53_IgnoreFileLimits: a file at the limits still works, and the walk
// keeps the match results of the directories above its place only.
func TestD53_IgnoreFileLimits(t *testing.T) {
	f := newBuildFixture(t)
	f.write("a.log", "x")
	f.write(".dockerignore", strings.Repeat("*.none\n", maxIgnorePatterns-1)+"*.log\n")
	f.must()
	if _, err := os.Stat(filepath.Join(f.fake, "built-1/context/a.log")); !os.IsNotExist(err) {
		t.Errorf("a.log: %v, want it ignored", err)
	}

	var ps ignoredParents
	for _, p := range []string{"a", "a/b", "a/b/c", "a/d", "e", "e/f"} {
		ps.of(p)
		ps = append(ps, ignoredParent{dir: p})
	}
	if ps.of("e/f/x"); len(ps) != 2 || ps[0].dir != "e" || ps[1].dir != "e/f" {
		t.Errorf("kept %+v, want e and e/f", ps)
	}
	if ps.of("g"); len(ps) != 0 {
		t.Errorf("kept %+v in the root", ps)
	}
}

// TestD53_TheCopyNeverWritesThroughALink: where case doesn't count, the
// commit's link A and directory a are one name. The copy refuses the second
// one, whatever it is, so nothing is written outside it and nothing but the
// hashed names is built (TECHNICAL-SPEC §7.2 "The context").
func TestD53_TheCopyNeverWritesThroughALink(t *testing.T) {
	outside := t.TempDir()
	dir := t.TempDir()
	c, err := newBuildCopy(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.root.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(c.link("context/a", outside))
	must(c.file("context/f", []byte("one"), 0o644))
	must(c.file("context/sub/f", nil, 0o644))
	delete(c.made, "context/sub") // the directory of another name, such as Sub
	for name, err := range map[string]error{
		"a file under the link":        c.file("context/a/evil", []byte("x"), 0o644),
		"a link under the link":        c.link("context/a/evil", "/etc"),
		"a file at the link":           c.file("context/a", []byte("x"), 0o644),
		"a file at a file":             c.file("context/f", []byte("two"), 0o644),
		"a link at a file":             c.link("context/f", outside),
		"a file in another name's dir": c.file("context/sub/g", nil, 0o644),
	} {
		var ee *ports.EnvironmentError
		if !errors.As(err, &ee) || !strings.HasPrefix(ee.Reason, "the context has two names that are the same on the worker's host: ") {
			t.Errorf("%s: err = %v, want the change's fault", name, err)
		}
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Errorf("written outside the copy: %v", left)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "context/f")); string(b) != "one" {
		t.Errorf("f = %q", b)
	}
	if err := c.file("../x", nil, 0o644); err == nil {
		t.Error("a name outside the copy was written")
	}
}

// TestD53_SweepRemovesAKilledWorkersDirectories: the build directories and
// the runs' input and result directories, only those of an
// instance whose lock file proves it gone, and before that file goes.
func TestD53_SweepRemovesAKilledWorkersDirectories(t *testing.T) {
	f := newDockerFixture(t)
	f.d.Worker = "box-1"
	f.d.TempRoot = t.TempDir()
	me := f.ownInstance()
	_, alive := f.otherProcess()
	mk := func(name string) string {
		p := filepath.Join(f.d.TempRoot, name)
		if err := os.MkdirAll(filepath.Join(p, "context", "ro"), 0o700); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(p, "context", "ro", "f"), nil, 0o600)
		os.Chmod(filepath.Join(p, "context", "ro"), 0o500)
		t.Cleanup(func() { removeRunDir(p) })
		return p
	}
	dead := func(id string) string {
		os.WriteFile(f.lockPath(id), nil, 0o600) // no process holds it
		return mk("al-build-" + id + "-1")
	}
	// One dead worker left a container too, and the other only files.
	gone := []string{dead("dead1"), dead("dead2"), mk("al-build-dead2-2"), mk("al-io-dead1-1"), mk("al-io-dead2-1")}
	kept := []string{mk("al-build-" + me + "-1"), mk("al-build-" + alive + "-1"), mk("al-build-nolock-1"), mk("al-build-123"),
		mk("al-io-" + me + "-1"), mk("al-io-" + alive + "-1"), mk("al-io-nolock-1"), mk("al-io-123"), mk("al-other-dead1-1")}
	os.WriteFile(filepath.Join(f.fake, "ps-out"), []byte("c1\trun-x\tdead1\n"), 0o600)
	if _, err := f.d.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, p := range gone {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s stayed: %v", filepath.Base(p), err)
		}
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s went: %v", filepath.Base(p), err)
		}
	}
	for _, id := range []string{"dead1", "dead2"} {
		if _, err := os.Stat(f.lockPath(id)); !os.IsNotExist(err) {
			t.Errorf("%s's lock file stayed: %v", id, err)
		}
	}

	// A process that ends during a run or a build keeps its lock file, or no
	// sweep could tell that the directory is a dead one's.
	removeRunDir(filepath.Join(f.d.TempRoot, "al-build-"+me+"-1")) // the run's alone is enough
	f.d.Close()
	if _, err := os.Stat(f.lockPath(me)); err != nil {
		t.Errorf("the lock file went before the run's directory: %v", err)
	}
}

// TestD53_ABuildsDirectoryNamesItsInstance is what the sweep relies on.
func TestD53_ABuildsDirectoryNamesItsInstance(t *testing.T) {
	f := newBuildFixture(t)
	f.d.Worker = "box-1"
	me := f.ownInstance()
	f.must()
	for _, c := range f.calls() {
		if c.Args[0] == "build" {
			if p := c.Args[len(c.Args)-1]; !strings.HasPrefix(filepath.Base(filepath.Dir(p)), "al-build-"+me+"-") {
				t.Errorf("built from %s", p)
			}
		}
	}
	f.clean()
}

// TestD53_WhatTheChangeBroke: each fault of the change is an
// EnvironmentError, and what docker build didn't say itself ends the log.
func TestD53_WhatTheChangeBroke(t *testing.T) {
	for _, c := range []struct {
		name   string
		setup  func(f *buildFixture)
		reason string
		noFile bool
		builds int
	}{
		{"no Dockerfile", func(f *buildFixture) { os.RemoveAll(filepath.Join(f.b.Tree, "agent")) }, "agent/Dockerfile doesn't exist in the repository", true, 0},
		{"a linked Dockerfile", func(f *buildFixture) {
			os.Remove(filepath.Join(f.b.Tree, "agent/Dockerfile"))
			os.Symlink("/etc/hosts", filepath.Join(f.b.Tree, "agent/Dockerfile"))
		}, "agent/Dockerfile is a symbolic link: it must be in the repository itself", false, 0},
		{"a Dockerfile behind a link to a directory without it", func(f *buildFixture) {
			os.RemoveAll(filepath.Join(f.b.Tree, "agent"))
			os.Symlink(f.t.TempDir(), filepath.Join(f.b.Tree, "agent"))
		}, "agent is a symbolic link: it must be in the repository itself", false, 0},
		{"a Dockerfile behind a file", func(f *buildFixture) { f.b.Dockerfile = "tool.sh/Dockerfile" }, "tool.sh/Dockerfile doesn't exist in the repository: tool.sh isn't a directory", true, 0},
		{"no context", func(f *buildFixture) { f.b.Context = "nope" }, "nope doesn't exist in the repository", false, 0},
		{"another base", func(f *buildFixture) { f.write("agent/Dockerfile", "ARG X\nFROM ubuntu:24.04\n") }, "agent/Dockerfile:2: ", false, 0},
		{"a bad ignore pattern", func(f *buildFixture) { f.write(".dockerignore", "[\n") }, ".dockerignore: ", false, 0},
		{"a linked ignore file", func(f *buildFixture) {
			f.write("rules", "*.log\n")
			os.Symlink("rules", filepath.Join(f.b.Tree, ".dockerignore"))
		}, ".dockerignore isn't a regular file", false, 0},
		{"a large ignore file", func(f *buildFixture) {
			f.write("agent/Dockerfile.dockerignore", strings.Repeat("#", maxIgnoreBytes+1))
		}, "agent/Dockerfile.dockerignore is larger than 256 KiB", false, 0},
		{"too many ignore patterns", func(f *buildFixture) { f.write(".dockerignore", strings.Repeat("*.log\n", maxIgnorePatterns+1)) },
			".dockerignore has 1001 patterns, more than 1000", false, 0},
		{"no base image", func(f *buildFixture) {
			f.set("missing", "")
			f.set("fail", "pull")
			f.set("fail-with", "manifest unknown")
		}, "the base image " + testBase + " can't be pulled: ", false, 0},
		{"an unlabelled base image", func(f *buildFixture) { f.set("missing", "") }, "the base image " + testBase + " doesn't extend the agent-loop base image", false, 0},
		{"a dropped label", func(f *buildFixture) { f.set("build-mode", "no-label") }, "image agent-loop-env/my-app:", false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBuildFixture(t)
			c.setup(f)
			_, err := f.build()
			var ee *ports.EnvironmentError
			if !errors.As(err, &ee) || !strings.HasPrefix(ee.Reason, c.reason) || ee.NoDockerfile != c.noFile || ee.ExitCode != contract.NoExitCode {
				t.Fatalf("err = %#v, want the reason %q and no exit code", err, c.reason)
			}
			if n := f.count("build"); n != c.builds {
				t.Errorf("%d builds, want %d", n, c.builds)
			}
			if l := strings.TrimSpace(f.log()); !strings.HasSuffix(l, "agent-loop: the project environment didn't build: "+ee.Reason) {
				t.Errorf("log = %q", l)
			}
			f.clean()
		})
	}
}

// TestINT36_AFailedBuildHasDockerBuildsExitCode: exit_code is docker build's
// own (INTEGRATION-SPEC §3.6).
func TestINT36_AFailedBuildHasDockerBuildsExitCode(t *testing.T) {
	for mode, code := range map[string]int{"fail": 1, "fail-17": 17} {
		f := newBuildFixture(t)
		f.set("build-mode", mode)
		_, err := f.build()
		var ee *ports.EnvironmentError
		if !errors.As(err, &ee) || ee.ExitCode != code {
			t.Errorf("%s: err = %#v, want exit code %d", mode, err, code)
		}
	}
}

func TestD53_AFailedBuildEndsTheLogWithItsOutput(t *testing.T) {
	f := newBuildFixture(t)
	f.set("build-mode", "fail")
	_, err := f.build()
	var ee *ports.EnvironmentError
	if !errors.As(err, &ee) || err.Error() != "the project environment didn't build: docker build failed: exit status 1" {
		t.Fatalf("err = %v", err)
	}
	// Two lines may still come from the proxy, which writes on its own.
	if l := f.log(); !strings.Contains(l, "#5 RUN make tools\n") || !strings.Contains(l, "ERROR: make: no such command\n") || strings.Contains(l, "didn't build") {
		t.Errorf("log = %q", l)
	}
	f.clean()
	// A failed build is no image: the next run builds again.
	f.set("build-mode", "")
	f.must()
}

// TestD53_HostFaultsAreNotTheChanges: these are no EnvironmentError.
func TestD53_HostFaultsAreNotTheChanges(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(f *buildFixture)
		want  string
	}{
		{"an old daemon", func(f *buildFixture) { f.set("version", "20.10.24") }, "environment builds need Docker Engine 23.0 or later; this daemon is 20.10.24"},
		{"no daemon", func(f *buildFixture) { f.set("down", "") }, "the Docker daemon doesn't answer"},
		{"a daemon that ends during the build", func(f *buildFixture) { f.set("build-mode", "daemon-dies") }, "the Docker daemon doesn't answer"},
		{"a daemon that ends during the pull of the base image", func(f *buildFixture) { f.set("missing", ""); f.set("pull-mode", "daemon-dies") }, "the Docker daemon doesn't answer"},
		{"a docker build that is killed", func(f *buildFixture) { f.set("build-mode", "killed") }, "docker build was killed: signal: killed"},
		{"no buildx", func(f *buildFixture) { f.set("fail", "buildx") }, "buildx plugin"},
		{"a proxy that isn't made", func(f *buildFixture) { f.set("fail", "create") }, "docker create"},
		{"a proxy that doesn't listen", func(f *buildFixture) { f.set("fail", "exec"); f.d.proxyWait = 50 * time.Millisecond }, "the egress proxy didn't start"},
		{"a proxy that is removed before its start call", func(f *buildFixture) { f.d.proxyWait = time.Nanosecond }, "the egress proxy didn't start"},
		{"an inspect that fails", func(f *buildFixture) { f.set("fail", "image") }, "docker image"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBuildFixture(t)
			c.setup(f)
			_, err := f.build()
			var ee *ports.EnvironmentError
			if err == nil || errors.As(err, &ee) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want a host fault with %q", err, c.want)
			}
			if !strings.Contains(f.log(), c.want) {
				t.Errorf("log = %q", f.log())
			}
			if c.name != "a daemon that ends during the build" && c.name != "a docker build that is killed" && f.count("build") != 0 {
				t.Error("docker build ran")
			}
			f.clean()
		})
	}
}

// TestD53_AStoppedBuildLeavesNothing: the end of the run's context, its time
// limit included, ends the docker CLI and the plugin it started: with
// SIGTERM, and with SIGKILL after the grace.
func TestD53_AStoppedBuildLeavesNothing(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		grace      time.Duration
		term       bool // the CLI and the plugin have the time to handle SIGTERM
	}{
		// Everything ends on SIGTERM, however slowly a busy machine runs it
		// (#700), so the grace is never used up.
		{"on SIGTERM", "hang", time.Minute, true},
		// The plugin uses up the grace, so it is short. The CLI may get
		// SIGKILL before it has handled SIGTERM.
		{"on SIGKILL", "hang-plugin-ignores-term", 300 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuildFixture(t)
			f.set("build-mode", tc.mode)
			f.d.KillGrace = tc.grace
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var pid int
			go func() {
				for pid == 0 {
					b, _ := os.ReadFile(filepath.Join(f.fake, "plugin.pid"))
					pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
					time.Sleep(5 * time.Millisecond)
				}
				cancel()
			}()
			_, err := f.d.BuildEnvironment(ctx, f.b)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v", err)
			}
			if _, err := os.Stat(filepath.Join(f.fake, "build-term")); tc.term && err != nil {
				t.Error("docker build got no SIGTERM")
			}
			// buildx is what cancels the build in the daemon.
			if _, err := os.Stat(filepath.Join(f.fake, "plugin.pid.term")); tc.term && err != nil {
				t.Error("the plugin got no SIGTERM")
			}
			for end := time.Now().Add(30 * time.Second); syscall.Kill(pid, 0) == nil; {
				if time.Now().After(end) {
					syscall.Kill(pid, syscall.SIGKILL)
					t.Fatal("the plugin still runs")
				}
				time.Sleep(10 * time.Millisecond)
			}
			f.clean()
		})
	}
}

func TestD53_TheBuildsEgressProxy(t *testing.T) {
	f := newBuildFixture(t)
	f.d.Worker = "w"
	if err := f.d.Open(); err != nil {
		t.Fatal(err)
	}
	defer f.d.Close()
	f.must()
	args := f.createArgs("al-r-1-build-egress")
	if got := flagValues(args, "--network"); !slices.Equal(got, []string{"bridge"}) {
		t.Errorf("network = %q", got)
	}
	labels := flagValues(args, "--label")
	if !slices.Contains(labels, RunLabel+"=r-1") || !slices.Contains(labels, WorkerLabel+"=w") || len(labels) != 3 {
		t.Errorf("labels = %q", labels)
	}
	if !slices.Contains(args, testBase) || !slices.Equal(flagValues(args, "--pull"), []string{"never"}) {
		t.Errorf("args = %q", args)
	}
	if l := f.log(); !strings.Contains(l, "agent-loop: the build asked for deb.debian.org\n") {
		t.Errorf("log = %q", l)
	}
}

// TestD53_LabelCheckBeforeEveryRun: an image without the base label is
// refused before any container is made; one that isn't local is pulled first,
// but never an environment's.
func TestD53_LabelCheckBeforeEveryRun(t *testing.T) {
	t.Run("no label", func(t *testing.T) {
		f := newDockerFixture(t)
		os.WriteFile(filepath.Join(f.fake, "image-ghcr.io_o_project:1"), nil, 0o600)
		_, err := f.d.Run(context.Background(), f.spec)
		if err == nil || err.Error() != "image ghcr.io/o/project:1 doesn't extend the agent-loop base image" {
			t.Fatalf("err = %v", err)
		}
		if f.index("create") >= 0 || f.index("pull") >= 0 {
			t.Error("a container was made, or a local image pulled")
		}
	})
	t.Run("pulled", func(t *testing.T) {
		f := newDockerFixture(t)
		os.WriteFile(filepath.Join(f.fake, "missing"), nil, 0o600)
		os.WriteFile(filepath.Join(f.fake, "pulled-label"), []byte("0.6.0"), 0o600)
		if _, err := f.d.Run(context.Background(), f.spec); err != nil {
			t.Fatal(err)
		}
		if p, c := f.index("pull", "ghcr.io/o/project:1"), f.index("create"); p < 0 || p > c {
			t.Errorf("pull at %d, create at %d", p, c)
		}
	})
	t.Run("pulled with no label", func(t *testing.T) {
		f := newDockerFixture(t)
		os.WriteFile(filepath.Join(f.fake, "missing"), nil, 0o600)
		_, err := f.d.Run(context.Background(), f.spec)
		if err == nil || err.Error() != "image ghcr.io/o/project:1 doesn't extend the agent-loop base image" {
			t.Fatalf("err = %v", err)
		}
		if f.index("pull", "ghcr.io/o/project:1") < 0 || f.index("create") >= 0 {
			t.Error("want a pull and no container")
		}
	})
	t.Run("a lost environment", func(t *testing.T) {
		f := newDockerFixture(t)
		f.spec.Image = EnvironmentImage + "p:0123"
		if _, err := f.d.Run(context.Background(), f.spec); err == nil || f.index("pull") >= 0 || f.index("create") >= 0 {
			t.Errorf("err = %v; it must not be pulled or run", err)
		}
	})
}

// TestD53_TheBuildProxyIsOpenButNotToLocalAddresses runs egress.js as a
// build does.
func TestD53_TheBuildProxyIsOpenButNotToLocalAddresses(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	addr := startEgressWith(t, map[string]any{"listen": "0.0.0.0", "open": true, "allow": []string{}, "deny": LoopbackDomains}, out)
	_, port, _ := net.SplitHostPort(addr)
	if port == "" {
		t.Fatal(addr)
	}
	for _, line := range []string{"CONNECT 10.0.0.1:443 HTTP/1.1", "GET http://169.254.169.254/latest HTTP/1.1", "CONNECT localhost:80 HTTP/1.1"} {
		if code, _ := proxyStatus(t, addr, line); code != "403" {
			t.Errorf("%s: %s, want 403", line, code)
		}
	}
	// Not in any allowlist, and refused only because the name doesn't exist.
	if code, body := proxyStatus(t, addr, "CONNECT mirror.invalid:443 HTTP/1.1"); code != "502" {
		t.Errorf("an unlisted host: %s %s, want 502", code, body)
	}
	proxyStatus(t, addr, "CONNECT mirror.invalid:443 HTTP/1.1")
	b, _ := os.ReadFile(out)
	if strings.Count(string(b), "agent-loop: the build asked for mirror.invalid\n") != 1 || !strings.Contains(string(b), "asked for 10.0.0.1\n") {
		t.Errorf("log = %q", b)
	}
}
