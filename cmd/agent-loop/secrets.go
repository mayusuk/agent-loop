package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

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

// Seams the tests replace.
var (
	// sttyEcho turns echo on or off on the terminal f.
	sttyEcho = func(f *os.File, on bool) error {
		arg := "-echo"
		if on {
			arg = "echo"
		}
		c := exec.Command("stty", arg)
		c.Stdin = f
		return c.Run()
	}
	// exitProcess ends the process after an interrupt.
	exitProcess = os.Exit
)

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
		f := r.(*os.File)
		if err := sttyEcho(f, false); err != nil {
			return "", fmt.Errorf("can't turn off echo on the terminal (%v): pipe the value in on stdin instead, for example: pbpaste | agent-loop secrets set NAME", err)
		}
		// Restore echo however the read ends, Ctrl-C and SIGTERM included:
		// the signal would otherwise kill the process with echo still off.
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		done := make(chan struct{})
		go func() {
			select {
			case <-sig:
				sttyEcho(f, true)
				fmt.Fprintln(os.Stderr)
				exitProcess(130)
			case <-done:
			}
		}()
		defer func() {
			signal.Stop(sig)
			close(done)
			sttyEcho(f, true)
		}()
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
