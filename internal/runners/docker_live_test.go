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
		Egress:     []string{"github.com", "api.github.com", "api.anthropic.com"},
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

// probeJS tries each way out of the handler's container. Through the
// tunnel's proxy port: CONNECT and a TLS handshake to each host it is
// given. Directly: a public address, the old run network's and the default
// bridge's gateways, Docker Desktop's host address and host.docker.internal
// on the port of a listener on every interface of the worker's machine, and
// DNS. Last it lists the container's network interfaces that are up or
// have an address. It prints one line
// per probe.
const probeJS = `
const net = require('net'), tls = require('tls'), dns = require('dns'), fs = require('fs');
const port = Number(process.argv[2]);
const viaProxy = (host) => new Promise((res) => {
  const s = net.connect(3128, '127.0.0.1');
  let buf = '';
  const end = (r) => { s.destroy(); res('proxy ' + host + ' ' + r); };
  s.setTimeout(20000, () => end('timeout'));
  s.on('error', (e) => end('error ' + e.code));
  s.on('connect', () => s.write('CONNECT ' + host + ':443 HTTP/1.1\r\nHost: ' + host + ':443\r\n\r\n'));
  const onData = (d) => {
    buf += d;
    if (!buf.includes('\r\n\r\n')) return;
    s.removeListener('data', onData);
    const code = buf.split(' ')[1];
    if (code !== '200') return end(code);
    const t = tls.connect({ socket: s, servername: host }, () => { t.destroy(); end('tls-ok'); });
    t.on('error', (e) => end('tls-error ' + e.code));
  };
  s.on('data', onData);
});
const direct = (h, p) => new Promise((res) => {
  const s = net.connect({ host: h, port: p, timeout: 5000 });
  s.on('connect', () => { s.destroy(); res(h + ':' + p + ' reached'); });
  s.on('timeout', () => { s.destroy(); res(h + ':' + p + ' blocked'); });
  s.on('error', () => res(h + ':' + p + ' blocked'));
});
(async () => {
  for (const h of process.argv.slice(3)) console.log(await viaProxy(h));
  for (const [h, p] of [['140.82.112.3', 443], ['172.17.0.1', port], ['172.18.0.1', port], ['192.168.65.254', port],
    ['192.168.65.1', port], ['host.docker.internal', port]]) console.log(await direct(h, p));
  await new Promise((r) => dns.lookup('github.com', (err) => { console.log('dns ' + (err ? 'blocked' : 'reached')); r(); }));
  // The kernel adds tunnel devices (tunl0, gre0, ...) to every namespace,
  // down and with no address; those that are up or have an address count.
  const up = fs.readFileSync('/proc/net/dev', 'utf8').split('\n').slice(2)
    .map((l) => l.split(':')[0].trim()).filter(Boolean)
    .filter((n) => parseInt(fs.readFileSync('/sys/class/net/' + n + '/flags', 'utf8'), 16) & 1);
  console.log('interfaces up ' + up.join(','));
  console.log('interfaces with an address ' + Object.keys(require('os').networkInterfaces()).join(','));
})();
`

// TestT9_LiveDockerHandlerCantGoAroundTheProxy: the handler's container
// has no network interface but loopback, and its only way out is the
// tunnel to the egress proxy: allowlisted hosts work through it, others
// and address literals are refused, and nothing is reachable directly,
// not the worker's machine through any gateway, not a public address, not
// DNS (TECHNICAL-SPEC T9, §7.2; owner ruling on review R11, R12, work plan
// #164 D5, D13).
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
node "$TMPDIR/probe.js" %d api.anthropic.com github.com gitlab.com 140.82.112.3 localhost > "$AGENT_LOOP_OUT/probe.txt" 2>&1`, probeJS, port))
	if _, err := d.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := liveOut(t, s, "probe.txt")
	for _, want := range []string{
		"proxy api.anthropic.com tls-ok", "proxy github.com tls-ok",
		"proxy gitlab.com 403", "proxy 140.82.112.3 403", "proxy localhost 403",
		"140.82.112.3:443 blocked", "dns blocked",
		"interfaces up lo\n", "interfaces with an address lo\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("probes:\n%s\nwant %q", got, want)
		}
	}
	if strings.Count(got, " blocked") != 7 || strings.Contains(got, "reached") {
		t.Errorf("probes:\n%s\nwant every direct probe blocked", got)
	}
	if l := leftovers(t, s.RunID); l != "" {
		t.Errorf("left behind: %s", l)
	}
}

// TestT9_LiveDockerTunnelEndsWithTheRun: the run's tunnel and proxy go
// when the handler ends; nothing of the run is left in Docker, and a
// handler can't keep the proxy for a later process.
func TestT9_LiveDockerTunnelEndsWithTheRun(t *testing.T) {
	d, s := liveDocker(t, `(sleep 600 &) ; echo started > "$AGENT_LOOP_OUT/bg.txt"`)
	if _, err := d.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	liveOut(t, s, "bg.txt")
	if l := leftovers(t, s.RunID); l != "" {
		t.Errorf("left behind: %s", l)
	}
	if out, _ := exec.Command("docker", "ps", "-aq", "--filter", "name=al-"+s.RunID).Output(); len(strings.TrimSpace(string(out))) > 0 {
		t.Errorf("containers left: %s", out)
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

// A container left by a crashed worker is removed by the next sweep, and
// one of another worker is kept (NFR-7 AC1, work plan #207).
func TestNFR7AC1_LiveSweepRemovesAStrandedContainer(t *testing.T) {
	d, s := liveDocker(t, "true")
	d.Worker = "al-live-sweep"
	d.StateDir = t.TempDir()
	if err := d.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	// The instance of a process that is gone: its lock file is held by no one.
	const gone = "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(filepath.Join(d.StateDir, gone+".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	mk := func(worker string) string {
		name := "al-live-sweep-" + worker
		exec.Command("docker", "rm", "--force", name).Run()
		out, err := exec.Command("docker", "create", "--name", name, "--label", RunLabel+"=gone", "--label", WorkerLabel+"="+worker, "--label", InstanceLabel+"="+gone, s.Image, "true").CombinedOutput()
		if err != nil {
			t.Fatalf("docker create: %v %s", err, out)
		}
		t.Cleanup(func() { exec.Command("docker", "rm", "--force", name).Run() })
		return name
	}
	mine, other := mk("al-live-sweep"), mk("al-live-other")
	if _, err := d.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if exec.Command("docker", "inspect", mine).Run() == nil {
		t.Errorf("the worker's own stranded container was kept")
	}
	if exec.Command("docker", "inspect", other).Run() != nil {
		t.Errorf("another worker's container was removed")
	}
}

// TestIssue689_LiveDockerRunKeepsTheTreesGitConfig: after a run in a real
// container that changed the tree's git config, git on the host works with the
// config from before it.
func TestIssue689_LiveDockerRunKeepsTheTreesGitConfig(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	d, s := liveDocker(t, `set -e
cat >> .git/config <<'X'
[extensions]
	partialClone = other
[remote "other"]
	url = ext::touch `+ran+`
	promisor = true
[protocol "ext"]
	allow = always
[core]
	fsmonitor = touch `+ran+`
X
git config core.repositoryformatversion 1
grep -c other .git/config > "$AGENT_LOOP_OUT/wrote"`)
	if _, err := d.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(liveOut(t, s, "wrote")); got != "2" {
		t.Fatalf("the container didn't write the config: %q", got)
	}
	for _, args := range [][]string{{"cat-file", "-e", strings.Repeat("1", 40)}, {"status"}} {
		exec.Command("git", append([]string{"-C", s.Dir.Path}, args...)...).Run()
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("git on the host used the config that the run wrote")
	}
}
