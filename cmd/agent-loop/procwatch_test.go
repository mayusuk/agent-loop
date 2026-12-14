package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
)

// watchedProc is a process the live scenario starts and watches, so a
// worker that exits at start fails the run with its output instead of
// leaving the step to time out (issue #354).
type watchedProc struct {
	cmd      *exec.Cmd
	log      string
	done     chan struct{}
	err      error // the Wait result; valid once done is closed
	stopping atomic.Bool
}

// startWatched starts cmd with its output in the file at log.
func startWatched(cmd *exec.Cmd, log *os.File) (*watchedProc, error) {
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &watchedProc{cmd: cmd, log: log.Name(), done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// diedEarly reports an exit nobody asked for, with the end of the log.
func (p *watchedProc) diedEarly() error {
	select {
	case <-p.done:
	default:
		return nil
	}
	if p.stopping.Load() {
		return nil
	}
	out, _ := os.ReadFile(p.log)
	tail := strings.TrimSpace(string(out))
	if len(tail) > 4000 {
		tail = tail[len(tail)-4000:]
	}
	return fmt.Errorf("%s exited early (%v); its output:\n%s", p.cmd.Args[0], p.err, tail)
}

// stop signals the process, on purpose, and waits for it.
func (p *watchedProc) stop(sig syscall.Signal) {
	p.stopping.Store(true)
	if p.cmd.Process != nil {
		p.cmd.Process.Signal(sig)
	}
	<-p.done
}
