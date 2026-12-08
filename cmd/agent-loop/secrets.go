package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// runSecrets is `agent-loop secrets set <name>` (TECHNICAL-SPEC §7.3, work
// plan #283 D3). The value is read from stdin and never printed.
func runSecrets(args []string, stdout, stderr io.Writer) int {
	const usage = "secrets set [--config <path>] <NAME>"
	if len(args) == 0 || args[0] != "set" {
		return usageErr(stderr, usage)
	}
	fs, cfg := newFlags("secrets set", stderr)
	if fs.Parse(args[1:]) != nil || fs.NArg() != 1 {
		return usageErr(stderr, usage)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "agent-loop secrets set: %v\n", err)
		return 1
	}
	name := fs.Arg(0)
	if err := profile.CheckAgentSecretName(name); err != nil {
		return fail(err)
	}
	dep, err := loadDeployment(*cfg)
	if err != nil {
		return fail(err)
	}
	b, err := openBackend(dep.Secrets)
	if err != nil {
		return fail(err)
	}
	w, ok := b.(secrets.WritableBackend)
	if !ok {
		return fail(fmt.Errorf("the %s secrets backend can't store secrets", dep.Secrets.Backend))
	}
	secret := profile.AgentSecretName(name)
	if secretsInTerminal() {
		fmt.Fprintf(stderr, "Value for %s (input is hidden): ", name)
	}
	value, err := readSecretValue(stdin)
	if secretsInTerminal() {
		fmt.Fprintln(stderr)
	}
	if err != nil {
		return fail(err)
	}
	if err := w.Set(context.Background(), secret, value); err != nil {
		// A backend error names the secret, never the value.
		return fail(fmt.Errorf("storing %s: %s", secret, strings.ReplaceAll(err.Error(), value, "***")))
	}
	fmt.Fprintf(stdout, "Stored %s in the %s secrets backend, as %s.\n", name, dep.Secrets.Backend, secret)
	return 0
}

// secretsInTerminal reports whether stdin is the real terminal, where input
// is read with echo off.
func secretsInTerminal() bool {
	f, ok := stdin.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// readSecretValue reads one value from r: the first line, without its line
// ending. On a terminal it turns echo off while the owner types. An empty
// value is refused.
func readSecretValue(r io.Reader) (string, error) {
	if secretsInTerminal() {
		off := exec.Command("stty", "-echo")
		off.Stdin = r.(*os.File)
		if off.Run() == nil {
			defer func() {
				on := exec.Command("stty", "echo")
				on.Stdin = r.(*os.File)
				on.Run()
			}()
		}
	}
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("reading the value from stdin: %w", err)
	}
	v := strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(v) == "" {
		return "", errors.New("the value is empty: pipe it in on stdin, for example: pbpaste | agent-loop secrets set NAME")
	}
	return v, nil
}
