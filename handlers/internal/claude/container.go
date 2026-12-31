package claude

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"slices"
)

// Environment variables and values for the docker runner's container
// sandbox (agent-loop INTEGRATION-SPEC §3.1, work plan #206 D1).
const (
	// EnvSandbox names the sandbox the run is in, when it isn't the
	// Claude sandbox. Only agent-loop's docker runner sets it.
	EnvSandbox = "AGENT_LOOP_SANDBOX"
	// SandboxDocker is EnvSandbox's value in a docker run: the container
	// is the sandbox.
	SandboxDocker = "docker"
)

// ContainerNote is logged when claude runs with skip-permissions in the
// docker runner's container (work plan #206 D2).
const ContainerNote = "running claude with --dangerously-skip-permissions: the docker runner's container is the sandbox (" + EnvSandbox + "=" + SandboxDocker + ")"

// Mode is how claude runs: in the Claude sandbox with Settings, in the
// docker runner's container with skip-permissions (Container), or
// unsandboxed when both are unset.
type Mode struct {
	// Settings is the sandbox settings file for --settings, or "".
	Settings string
	// ReadLock is the managed settings that go with Settings (ReadLock), or
	// "".
	ReadLock string
	// Hidden are the deny rules that go with Settings (HiddenPaths).
	Hidden []string
	// Container is true when the docker runner's container is the
	// sandbox and claude skips permissions.
	Container bool
}

// Unsandboxed reports whether claude runs with no sandbox at all.
func (m Mode) Unsandboxed() bool { return m.Settings == "" && !m.Container }

// Args returns claude's arguments for one headless run in this mode, with
// the stage's agent flags first (TECHNICAL-SPEC §7.2).
func (m Mode) Args(agent []string, prompt string) []string {
	if m.Container {
		return ContainerArgs(agent, prompt)
	}
	args := Args(agent, prompt, m.Settings)
	var more []string
	if len(m.Hidden) > 0 {
		more = append([]string{"--disallowedTools"}, m.Hidden...)
	}
	if m.ReadLock != "" {
		more = append(more, "--managed-settings", m.ReadLock)
	}
	args = slices.Insert(args, len(args)-2, more...) // before "--" and the prompt
	return args
}

// ContainerArgs returns claude's arguments for a run in the docker
// runner's container: skip-permissions and no settings (TECHNICAL-SPEC
// §7.2, work plan #206 D2). The stage's agent flags come first, and the
// prompt is last, after "--".
func ContainerArgs(agent []string, prompt string) []string {
	return append(append([]string(nil), agent...), "-p", "--output-format", "json", "--dangerously-skip-permissions", "--", prompt)
}

// SandboxMode decides how claude runs from the run's environment (getenv)
// and --unsandboxed. With AGENT_LOOP_SANDBOX unset it is Sandbox's
// choice. With AGENT_LOOP_SANDBOX=docker it is the container mode, but
// only when AGENT_LOOP_CLAUDE_SETTINGS is unset and inContainer finds the
// docker runner's container; --unsandboxed changes nothing then (work
// plan #206 D3, D4). Any other value is refused.
func SandboxMode(getenv func(string) string, unsandboxed bool, inContainer func() error) (Mode, error) {
	switch sb := getenv(EnvSandbox); sb {
	case "":
		settings, err := Sandbox(getenv(EnvSettings), unsandboxed)
		if err != nil || settings == "" {
			return Mode{}, err
		}
		lock, err := ReadLock(settings)
		if err != nil {
			return Mode{}, err
		}
		hidden, err := HiddenPaths(settings)
		return Mode{Settings: settings, ReadLock: lock, Hidden: hidden}, err
	case SandboxDocker:
		if getenv(EnvSettings) != "" {
			return Mode{}, fmt.Errorf("%s and %s are both set; only one runner sets each", EnvSandbox, EnvSettings)
		}
		if err := inContainer(); err != nil {
			return Mode{}, fmt.Errorf("%s=%s, but this is not the docker runner's container: %v", EnvSandbox, SandboxDocker, err)
		}
		return Mode{Container: true}, nil
	default:
		return Mode{}, fmt.Errorf("%s=%q is not a sandbox this handler knows", EnvSandbox, sb)
	}
}

// Host is what InContainerOf looks at.
type Host struct {
	// GOOS is the operating system.
	GOOS string
	// Exists reports whether a file exists.
	Exists func(path string) bool
	// Interfaces lists the network interfaces with their addresses.
	Interfaces func() ([]Interface, error)
}

// Interface is one network interface.
type Interface struct {
	Name     string
	Up       bool
	Loopback bool
	// Addrs is how many addresses it has.
	Addrs int
}

// DockerEnvFile is the file Docker creates at the root of every
// container.
const DockerEnvFile = "/.dockerenv"

// InContainer checks this process's host with InContainerOf.
func InContainer() error { return InContainerOf(ThisHost()) }

// InContainerOf reports, as far as it can tell, whether h is the docker
// runner's container: Linux, Docker's /.dockerenv, and no network
// interface but loopback that is up or has an address, as with
// --network none (work plan #206 D3, #164 D5). It returns why not.
func InContainerOf(h Host) error {
	if h.GOOS != "linux" {
		return fmt.Errorf("it runs on %s, not Linux", h.GOOS)
	}
	if !h.Exists(DockerEnvFile) {
		return fmt.Errorf("there is no %s", DockerEnvFile)
	}
	ifs, err := h.Interfaces()
	if err != nil {
		return fmt.Errorf("cannot list the network interfaces: %v", err)
	}
	for _, i := range ifs {
		if !i.Loopback && (i.Up || i.Addrs > 0) {
			return fmt.Errorf("it has a network interface %s, not only loopback", i.Name)
		}
	}
	return nil
}

// ThisHost is this process's host.
func ThisHost() Host {
	return Host{
		GOOS: runtime.GOOS,
		Exists: func(p string) bool {
			_, err := os.Lstat(p)
			return err == nil
		},
		Interfaces: interfaces,
	}
}

func interfaces() ([]Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]Interface, 0, len(ifs))
	for _, i := range ifs {
		addrs, err := i.Addrs()
		if err != nil {
			return nil, fmt.Errorf("%s: %v", i.Name, err)
		}
		out = append(out, Interface{
			Name: i.Name, Up: i.Flags&net.FlagUp != 0, Loopback: i.Flags&net.FlagLoopback != 0, Addrs: len(addrs),
		})
	}
	return out, nil
}
