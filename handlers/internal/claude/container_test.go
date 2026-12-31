package claude

import (
	"errors"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// dockerHost is a host InContainerOf accepts: Linux, /.dockerenv, and only
// loopback up (work plan #206 D3).
func dockerHost() Host {
	return Host{
		GOOS:   "linux",
		Exists: func(p string) bool { return p == DockerEnvFile },
		Interfaces: func() ([]Interface, error) {
			return []Interface{
				{Name: "lo", Up: true, Loopback: true, Addrs: 2},
				{Name: "tunl0"}, {Name: "ip6tnl0"}, // down, no address
			}, nil
		},
	}
}

func TestT8_InContainerOf(t *testing.T) {
	if err := InContainerOf(dockerHost()); err != nil {
		t.Errorf("docker host: %v", err)
	}
	for name, tc := range map[string]struct {
		edit func(*Host)
		want string
	}{
		"macOS":         {func(h *Host) { h.GOOS = "darwin" }, "it runs on darwin, not Linux"},
		"no dockerenv":  {func(h *Host) { h.Exists = func(string) bool { return false } }, "there is no /.dockerenv"},
		"interface err": {func(h *Host) { h.Interfaces = func() ([]Interface, error) { return nil, errors.New("boom") } }, "cannot list the network interfaces: boom"},
		"eth0 up": {func(h *Host) {
			h.Interfaces = func() ([]Interface, error) {
				return []Interface{{Name: "lo", Up: true, Loopback: true, Addrs: 1}, {Name: "eth0", Up: true, Addrs: 1}}, nil
			}
		}, "it has a network interface eth0, not only loopback"},
		"down with an address": {func(h *Host) {
			h.Interfaces = func() ([]Interface, error) { return []Interface{{Name: "eth0", Addrs: 1}}, nil }
		}, "it has a network interface eth0, not only loopback"},
		"up without an address": {func(h *Host) {
			h.Interfaces = func() ([]Interface, error) { return []Interface{{Name: "wg0", Up: true}}, nil }
		}, "it has a network interface wg0, not only loopback"},
	} {
		h := dockerHost()
		tc.edit(&h)
		if err := InContainerOf(h); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// TestT8_InContainerOnThisHost: the test's own host is not the docker
// runner's container (it has a network or isn't Linux).
func TestT8_InContainerOnThisHost(t *testing.T) {
	if InContainer() == nil {
		t.Skip("these tests are running inside the docker runner's container")
	}
	t.Logf("not a container on %s, as expected", runtime.GOOS)
}

func TestT8_SandboxMode(t *testing.T) {
	good := writeFile(t, t.TempDir(), "ok.json", goodSettings)
	ok := func() error { return nil }
	no := func() error { return errors.New("no") }
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			if i := slices.Index(kv, k); i >= 0 && i%2 == 0 {
				return kv[i+1]
			}
			return ""
		}
	}
	// Unset: the Claude sandbox, as before.
	if m, err := SandboxMode(env(EnvSettings, good), false, ok); err != nil || !reflect.DeepEqual(m, Mode{Settings: good}) {
		t.Errorf("settings: %+v, %v", m, err)
	}
	if _, err := SandboxMode(env(), false, ok); !errors.Is(err, ErrNoSandbox) {
		t.Errorf("nothing: %v", err)
	}
	if m, err := SandboxMode(env(), true, ok); err != nil || !m.Unsandboxed() {
		t.Errorf("unsandboxed: %+v, %v", m, err)
	}
	// docker: the container, whatever --unsandboxed says.
	for _, u := range []bool{false, true} {
		if m, err := SandboxMode(env(EnvSandbox, SandboxDocker), u, ok); err != nil || !reflect.DeepEqual(m, Mode{Container: true}) || m.Unsandboxed() {
			t.Errorf("docker (unsandboxed %v): %+v, %v", u, m, err)
		}
	}
	for name, tc := range map[string]struct {
		get   func(string) string
		check func() error
		want  string
	}{
		"not a container": {env(EnvSandbox, SandboxDocker), no, "AGENT_LOOP_SANDBOX=docker, but this is not the docker runner's container: no"},
		"both":            {env(EnvSandbox, SandboxDocker, EnvSettings, good), ok, "AGENT_LOOP_SANDBOX and AGENT_LOOP_CLAUDE_SETTINGS are both set; only one runner sets each"},
		"unknown":         {env(EnvSandbox, "Docker"), ok, `AGENT_LOOP_SANDBOX="Docker" is not a sandbox this handler knows`},
	} {
		if _, err := SandboxMode(tc.get, true, tc.check); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestT8_ModeArgs(t *testing.T) {
	got := strings.Join(Mode{Container: true}.Args(nil, "-go"), " ")
	if want := "-p --output-format json --dangerously-skip-permissions -- -go"; got != want {
		t.Errorf("container args = %q, want %q", got, want)
	}
	// The stage's agent flags come first in a container too (TECHNICAL-SPEC §7.2).
	got = strings.Join(Mode{Container: true}.Args([]string{"--model=opus"}, "go"), " ")
	if want := "--model=opus -p --output-format json --dangerously-skip-permissions -- go"; got != want {
		t.Errorf("container args with agent flags = %q, want %q", got, want)
	}
	agent := []string{"--effort", "high"}
	if got := strings.Join(Mode{Settings: "/s.json"}.Args(agent, "go"), " "); got != strings.Join(Args(agent, "go", "/s.json"), " ") {
		t.Errorf("settings args = %q", got)
	}
	// The read lock goes before "--", so it isn't part of the prompt.
	got = strings.Join(Mode{Settings: "/s.json", ReadLock: "{}"}.Args(agent, "--go"), " ")
	if want := "--effort high -p --output-format json --permission-mode acceptEdits --settings /s.json --managed-settings {} -- --go"; got != want {
		t.Errorf("args with a read lock = %q, want %q", got, want)
	}
	if got := strings.Join(Mode{}.Args(nil, "go"), " "); got != strings.Join(Args(nil, "go", ""), " ") {
		t.Errorf("unsandboxed args = %q", got)
	}
}
