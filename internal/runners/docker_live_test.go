package runners

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// liveDocker is a real docker run's fixture. It runs only with
// AGENT_LOOP_LIVE=1, a Docker daemon, and an image with sh, git and node:
// $AGENT_LOOP_LIVE_IMAGE, by default the base image built locally
// (docker build -f images/base/Dockerfile -t agent-loop-base:dev .).
func liveDocker(t *testing.T, script string) (*Docker, ports.RunSpec) {
	t.Helper()
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 to run real containers")
	}
	image := os.Getenv("AGENT_LOOP_LIVE_IMAGE")
	if image == "" {
		image = "agent-loop-base:dev"
	}
	if !DockerReachable(context.Background(), nil) {
		t.Skip("no Docker daemon")
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("no image %s", image)
	}
	// Docker Desktop shares the home directory; a short root keeps paths
	// readable.
	home, _ := os.UserHomeDir()
	root, err := os.MkdirTemp(home, ".al-live-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeRunDir(root) })
	wt := filepath.Join(root, "wt")
	if out, err := exec.Command("git", "init", "--quiet", wt).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	run := filepath.Join(root, "run")
	os.Mkdir(run, 0o700)
	in, _ := json.Marshal(contract.Input{ContractVersion: "1.0", RunID: "live-" + strings.ReplaceAll(t.Name(), "/", "-"), Stage: contract.StageImplement, Attempt: 1})
	os.WriteFile(filepath.Join(run, "input.json"), in, 0o600)
	spec := ports.RunSpec{
		RunID:      "live-" + strings.ReplaceAll(t.Name(), "/", "-"),
		Command:    []string{"sh", "-c", script},
		Dir:        ports.Dir{Path: wt},
		RepoURL:    "https://github.com/mayusuk/agent-loop",
		InputPath:  filepath.Join(run, "input.json"),
		ResultPath: filepath.Join(run, "result.json"),
		OutDir:     filepath.Join(run, "out"),
		LogPath:    filepath.Join(run, "run.log"),
		TimeLimit:  2 * time.Minute,
		Runner:     profile.RunnerDocker,
		Image:      image,
		Egress:     []string{"github.com", "api.github.com"},
	}
	return &Docker{TempRoot: root, KillGrace: 2 * time.Second}, spec
}

func liveOut(t *testing.T, s ports.RunSpec, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.OutDir, name))
	if err != nil {
		log, _ := os.ReadFile(s.LogPath)
		t.Fatalf("%s: %v; run log:\n%s", name, err, log)
	}
	return string(b)
}

// leftovers are the run's containers and networks still in Docker.
func leftovers(t *testing.T, runID string) string {
	t.Helper()
	c, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+RunLabel+"="+runID).Output()
	n, _ := exec.Command("docker", "network", "ls", "-q", "--filter", "label="+RunLabel+"="+runID).Output()
	return strings.TrimSpace(string(c) + string(n))
}

func TestT9_LiveDockerEgressAllowsOnlyTheAllowlist(t *testing.T) {
	d, s := liveDocker(t, `{
git ls-remote https://github.com/mayusuk/agent-loop HEAD >/dev/null 2>&1 && echo allowed-ok || echo allowed-failed
git ls-remote https://gitlab.com/gitlab-org/gitlab HEAD >/dev/null 2>&1 && echo denied-reached || echo denied-blocked
node -e "require('net').connect(443,'140.82.112.3').on('connect',()=>{console.log('direct-reached');process.exit(0)}).on('error',()=>{console.log('direct-blocked');process.exit(0)})"
} > "$AGENT_LOOP_OUT/egress.txt"`)
	if _, err := d.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := liveOut(t, s, "egress.txt")
	for _, want := range []string{"allowed-ok", "denied-blocked", "direct-blocked"} {
		if !strings.Contains(got, want) {
			t.Errorf("egress: %q, want %s", got, want)
		}
	}
	if l := leftovers(t, s.RunID); l != "" {
		t.Errorf("left behind: %s", l)
	}
}

// probeJS tries each way around the proxy from the handler's container:
// the run network's gateway, the default bridge's, Docker Desktop's host
// address and host.docker.internal on the port of a listener on every
// interface of the worker's machine, a direct public address, and DNS.
// It prints "<target> reached" or "<target> blocked" for each.
const probeJS = `
const net = require('net'), dns = require('dns'), fs = require('fs');
const port = Number(process.argv[2]);
const row = fs.readFileSync('/proc/net/route', 'utf8').split('\n')[1].trim().split(/\s+/);
const o = [3, 2, 1, 0].map((i) => parseInt(row[1].substr(i * 2, 2), 16));
o[3] = 1;
const targets = [[o.join('.'), port], ['172.17.0.1', port], ['192.168.65.254', port],
  ['host.docker.internal', port], ['140.82.112.3', 443]];
let left = targets.length + 1;
const done = () => { if (--left === 0) process.exit(0); };
for (const [h, p] of targets) {
  const s = net.connect({ host: h, port: p, timeout: 5000 });
  s.on('connect', () => { console.log(h + ':' + p + ' reached'); s.destroy(); done(); });
  s.on('timeout', () => { console.log(h + ':' + p + ' blocked'); s.destroy(); done(); });
  s.on('error', () => { console.log(h + ':' + p + ' blocked'); done(); });
}
dns.lookup('github.com', (err) => { console.log('dns ' + (err ? 'blocked' : 'reached')); done(); });
`

// TestT9_LiveDockerHandlerCantGoAroundTheProxy: at the IP level the
// handler reaches nothing but the proxy: not the worker's machine through
// a gateway, not a public address, not DNS (TECHNICAL-SPEC §7.2, review
// R3, work plan #164 D13).
func TestT9_LiveDockerHandlerCantGoAroundTheProxy(t *testing.T) {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	d, s := liveDocker(t, fmt.Sprintf(`cat > "$TMPDIR/probe.js" <<'END'
%s
END
node "$TMPDIR/probe.js" %d > "$AGENT_LOOP_OUT/probe.txt" 2>&1`, probeJS, port))
	if _, err := d.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := liveOut(t, s, "probe.txt")
	if strings.Count(got, " blocked") != 6 || strings.Contains(got, "reached") {
		t.Errorf("probes:\n%s\nwant every one blocked", got)
	}
}

func TestT8_LiveDockerMountsAndCredentials(t *testing.T) {
	const read, push = "ghs_LIVEREADTOKEN", "ghs_LIVEPUSHTOKEN"
	d, s := liveDocker(t, `
o="$AGENT_LOOP_OUT"
awk '$9 != "overlay" && $9 != "proc" && $9 != "tmpfs" && $9 != "devpts" && $9 != "mqueue" && $9 != "sysfs" && $9 != "cgroup2" && $9 != "shm" {print $5}' /proc/self/mountinfo | grep -v '^/etc/' | grep -v '^/dev' | grep -v '^/sys' | grep -v '^/proc' | sort > "$o/mounts.txt"
printf 'protocol=https\nhost=github.com\n\n' | git credential fill > "$o/cred.txt" 2>&1
[ "$GH_TOKEN" = "`+read+`" ] && echo read-ok > "$o/read.txt"
[ -e /tmp/agent-loop/env ] && echo env-file-left >> "$o/read.txt"
echo '{"result":"failed","reason":"live"}' > "$AGENT_LOOP_RESULT"
`)
	s.Read = ports.StaticToken(ports.NewToken(read, ports.IdentityCoder, ports.Scope{}, time.Now().Add(time.Hour)))
	s.Push = ports.StaticToken(ports.NewToken(push, ports.IdentityCoder, ports.Scope{}, time.Now().Add(time.Hour)))
	if _, err := d.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	mounts := strings.Fields(liveOut(t, s, "mounts.txt"))
	if len(mounts) != 2 || mounts[0] == mounts[1] {
		t.Errorf("mounts = %q, want the tree and the io directory", mounts)
	}
	for _, m := range mounts {
		if m != s.Dir.Path && filepath.Dir(m) != d.TempRoot {
			t.Errorf("unexpected mount %s", m)
		}
	}
	if c := liveOut(t, s, "cred.txt"); !strings.Contains(c, "password="+push) {
		t.Errorf("credential fill = %q", c)
	}
	if r := liveOut(t, s, "read.txt"); r != "read-ok\n" {
		t.Errorf("read token: %q", r)
	}
	if b, _ := os.ReadFile(s.ResultPath); !strings.Contains(string(b), `"live"`) {
		t.Errorf("result = %q", b)
	}
	if log, _ := os.ReadFile(s.LogPath); strings.Contains(string(log), push) || strings.Contains(string(log), read) {
		t.Errorf("run log has a token: %s", log)
	}
}

func TestNFR7AC1_LiveDockerHandlerThatNeverExitsIsKilledAndRemoved(t *testing.T) {
	d, s := liveDocker(t, `trap '' TERM; while :; do sleep 1; done`)
	s.TimeLimit = 5 * time.Second
	start := time.Now()
	out, err := d.Run(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if !out.TimedOut || out.ExitCode != -1 {
		t.Errorf("outcome = %+v", out)
	}
	if took := time.Since(start); took > time.Minute {
		t.Errorf("took %v", took)
	}
	if l := leftovers(t, s.RunID); l != "" {
		t.Errorf("left behind: %s", l)
	}
}

// TestT10_LiveDockerRunsItsOwnCommandWhateverTheImagesEntrypoint: a
// project image that sets its own ENTRYPOINT still runs the runner's
// entry script and the proxy (review R1, work plan #164 D12).
func TestT10_LiveDockerRunsItsOwnCommandWhateverTheImagesEntrypoint(t *testing.T) {
	d, s := liveDocker(t, `echo ran > "$AGENT_LOOP_OUT/ran.txt"`)
	tag := "agent-loop-live-entrypoint:dev"
	build := exec.Command("docker", "build", "--quiet", "-t", tag, "-")
	build.Stdin = strings.NewReader("FROM " + s.Image + "\nENTRYPOINT [\"/bin/false\"]\n")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("docker build: %v %s", err, out)
	}
	t.Cleanup(func() { exec.Command("docker", "image", "rm", "--force", tag).Run() })
	s.Image = tag
	if _, err := d.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if got := liveOut(t, s, "ran.txt"); got != "ran\n" {
		t.Errorf("ran.txt = %q", got)
	}
}
