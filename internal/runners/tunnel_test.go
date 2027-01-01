package runners

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// tunnelSide is one tunnel.js process run with node.
type tunnelSide struct {
	cmd    *exec.Cmd
	done   chan error
	stderr bytes.Buffer // read only after done has the exit
}

// startTunnelSide runs `node tunnel.js args...` with the given stdin and
// stdout. It skips the test when node isn't installed.
func startTunnelSide(t *testing.T, stdin io.Reader, stdout io.Writer, args ...string) *tunnelSide {
	t.Helper()
	return startTunnelSideWith(t, "", stdin, stdout, args...)
}

// startTunnelSideWith is startTunnelSide with a script that node preloads
// (`node -r preload`), or none if preload is empty.
func startTunnelSideWith(t *testing.T, preload string, stdin io.Reader, stdout io.Writer, args ...string) *tunnelSide {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	src, _ := dockerFiles.ReadFile("dockerfiles/tunnel.js")
	path := filepath.Join(t.TempDir(), "tunnel.js")
	os.WriteFile(path, src, 0o600)
	nodeArgs := []string{path}
	if preload != "" {
		nodeArgs = []string{"-r", preload, path}
	}
	cmd := exec.Command(node, append(nodeArgs, args...)...)
	s := &tunnelSide{cmd: cmd, done: make(chan error, 1)}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &s.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { s.done <- cmd.Wait() }()
	t.Cleanup(func() {
		s.stop()
		if t.Failed() && s.stderr.Len() > 0 {
			t.Logf("the stderr of tunnel.js %s:\n%s", args[0], &s.stderr)
		}
	})
	return s
}

// stop kills the side if it still runs and waits for its exit.
func (s *tunnelSide) stop() {
	s.cmd.Process.Kill()
	s.done <- <-s.done
}

// nodeLimit is how long a test waits for something a side does first: node
// can take many seconds to start on a busy machine.
const nodeLimit = time.Minute

// wait returns the side's exit error, or fails the test if it doesn't end.
func (s *tunnelSide) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-s.done:
		s.done <- err
		return err
	case <-time.After(nodeLimit):
		t.Fatal("the tunnel didn't end")
		return nil
	}
}

// nextConn returns what the server of the dial side s reports of the next
// connection on conns. It fails the test at once if the side exits instead.
func nextConn[T any](t *testing.T, s *tunnelSide, conns <-chan T, what string) T {
	t.Helper()
	select {
	case c := <-conns:
		return c
	case err := <-s.done:
		s.done <- err
		t.Fatalf("the dial side exited before it opened %s (%v)", what, s.cmd.ProcessState)
	case <-time.After(nodeLimit):
		t.Fatalf("the dial side didn't open %s within %v", what, nodeLimit)
	}
	panic("unreachable")
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startTunnel runs both sides of the tunnel as the docker runner joins
// them, the dial side towards dialPort, and returns the listen side's
// address, the listen side and the write end of its stdin.
func startTunnel(t *testing.T, dialPort int) (string, *tunnelSide, *os.File) {
	t.Helper()
	addr, listen, in, err := runTunnel(t, dialPort, freePort(t))
	if err != nil {
		t.Fatal(err)
	}
	return addr, listen, in
}

// runTunnel starts the tunnel for startTunnel and waits until it listens on
// port, in the way runEgress waits for the proxy: for a long time, because
// node can take many seconds to start on a busy machine, but not once a side
// has exited. The error carries both sides' stderr.
func runTunnel(t *testing.T, dialPort, port int) (string, *tunnelSide, *os.File, error) {
	t.Helper()
	upR, upW, _ := os.Pipe()
	downR, downW, _ := os.Pipe()
	ready := filepath.Join(t.TempDir(), "ready")
	dial := startTunnelSide(t, upR, downW, "dial", strconv.Itoa(dialPort))
	// The test keeps the listen side's stdin to end the run by closing it.
	inR, inW, _ := os.Pipe()
	go func() { io.Copy(inW, downR); inW.Close() }()
	listen := startTunnelSide(t, inR, upW, "listen", strconv.Itoa(port), ready)
	upR.Close()
	upW.Close()
	downW.Close()
	inR.Close()
	// One side's exit ends the other, so the error shows how both ended.
	failed := func(why string) error {
		dial.stop()
		listen.stop()
		return fmt.Errorf("%s\ndial side: %v, stderr:\n%s\nlisten side: %v, stderr:\n%s",
			why, dial.cmd.ProcessState, &dial.stderr, listen.cmd.ProcessState, &listen.stderr)
	}
	timeout := time.After(nodeLimit)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-dial.done:
			dial.done <- err
			return "", nil, nil, failed("the tunnel exited before it listened")
		case err := <-listen.done:
			listen.done <- err
			return "", nil, nil, failed("the tunnel exited before it listened")
		case <-timeout:
			return "", nil, nil, failed(fmt.Sprintf("the tunnel didn't listen within %v", nodeLimit))
		case <-time.After(25 * time.Millisecond):
		}
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), listen, inW, nil
}

// TestIssue700_ATunnelThatExitsIsReportedAtOnce: a tunnel that can't listen
// isn't waited for, and the error says why it ended.
func TestIssue700_ATunnelThatExitsIsReportedAtOnce(t *testing.T) {
	taken, _ := echoServer(t)
	_, _, _, err := runTunnel(t, taken, taken)
	if err == nil {
		t.Fatal("the tunnel listened on a port in use")
	}
	for _, want := range []string{"exited before it listened", "listen side: exit status 1", "EADDRINUSE"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
	}
}

// echoServer echoes each connection until its client half-closes.
func echoServer(t *testing.T) (int, <-chan struct{}) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	accepted := make(chan struct{}, 64)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			go func() {
				io.Copy(c, c)
				c.(*net.TCPConn).CloseWrite()
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, accepted
}

// TestT9_EgressTunnelCarriesConnectionsToTheProxyPort: concurrent
// connections to the handler's loopback port reach the dial side's port
// intact, larger than the frames and the pipes' buffers, with half-close
// (work plan #164 D5).
func TestT9_EgressTunnelCarriesConnectionsToTheProxyPort(t *testing.T) {
	port, _ := echoServer(t)
	addr, _, _ := startTunnel(t, port)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.DialTimeout("tcp", addr, 5*time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(30 * time.Second))
			data := make([]byte, 3<<20)
			rand.Read(data)
			go func() {
				c.Write(data)
				c.(*net.TCPConn).CloseWrite()
			}()
			got, err := io.ReadAll(c)
			if err != nil || !bytes.Equal(got, data) {
				t.Errorf("echoed %d bytes (%v), want the %d sent", len(got), err, len(data))
			}
		}()
	}
	wg.Wait()
}

// TestT9_EgressTunnelReachesTheEgressProxy: through the tunnel the
// handler gets the proxy's answers: an allowed name is tried (502 for a
// name that doesn't resolve), any other is refused.
func TestT9_EgressTunnelReachesTheEgressProxy(t *testing.T) {
	proxy := startEgress(t, []string{"*.example.invalid"}, LoopbackDomains)
	_, p, _ := net.SplitHostPort(proxy)
	pn, _ := strconv.Atoi(p)
	addr, _, _ := startTunnel(t, pn)
	for line, want := range map[string]string{
		"CONNECT a.example.invalid:443 HTTP/1.1": "502",
		"CONNECT gitlab.com:443 HTTP/1.1":        "403",
		"CONNECT 140.82.112.3:443 HTTP/1.1":      "403",
		"GET http://localhost:22/ HTTP/1.1":      "403",
	} {
		if got, body := proxyStatus(t, addr, line); got != want {
			t.Errorf("%s: %s %q, want %s", line, got, body, want)
		}
	}
}

func frame(typ byte, id uint32, data []byte) []byte {
	b := make([]byte, 9, 9+len(data))
	b[0] = typ
	binary.BigEndian.PutUint32(b[1:], id)
	binary.BigEndian.PutUint32(b[5:], uint32(len(data)))
	return append(b, data...)
}

// TestT9_EgressTunnelFramesCantNameAnotherDestination: whatever a handler
// writes into the tunnel, the dial side connects only to its own port; an
// open frame's data is not a destination, and a bad frame ends the tunnel.
func TestT9_EgressTunnelFramesCantNameAnotherDestination(t *testing.T) {
	port, accepted := echoServer(t)
	decoy, decoyHit := echoServer(t)
	inR, inW, _ := os.Pipe()
	var out bytes.Buffer
	var mu sync.Mutex
	outR, outW, _ := os.Pipe()
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := outR.Read(b)
			mu.Lock()
			out.Write(b[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	dial := startTunnelSide(t, inR, outW, "dial", strconv.Itoa(port))
	inR.Close()
	outW.Close()
	inW.Write(frame(1, 1, []byte("127.0.0.1:"+strconv.Itoa(decoy))))
	inW.Write(frame(2, 1, []byte("ping")))
	inW.Write(frame(3, 1, nil))
	nextConn(t, dial, accepted, "a connection to its port")
	want := frame(2, 1, []byte("ping"))
	for i := 0; ; i++ {
		mu.Lock()
		got := bytes.Contains(out.Bytes(), want)
		mu.Unlock()
		if got {
			break
		}
		if i > 200 {
			t.Fatalf("no echo back through the tunnel: %q", out.Bytes())
		}
		time.Sleep(25 * time.Millisecond)
	}
	// A frame longer than 64 KiB ends the tunnel.
	big := frame(2, 1, nil)
	binary.BigEndian.PutUint32(big[5:], 1<<20)
	inW.Write(big)
	if err := dial.wait(t); err == nil {
		t.Error("the dial side took a 1 MiB frame")
	}
	inW.Close()
	select {
	case <-decoyHit:
		t.Error("a frame led the dial side to another port")
	default:
	}

	// The listen side takes no open frame: it opens connections itself.
	lR, lW, _ := os.Pipe()
	listen := startTunnelSide(t, lR, io.Discard, "listen", strconv.Itoa(freePort(t)), filepath.Join(t.TempDir(), "ready"))
	lR.Close()
	lW.Write(frame(1, 1, nil))
	if err := listen.wait(t); err == nil {
		t.Error("the listen side took an open frame")
	}
	lW.Close()
}

// TestT9_EgressTunnelEndsWithTheRun: when the worker ends the run (the
// listen side's stdin ends), the handler's port closes.
func TestT9_EgressTunnelEndsWithTheRun(t *testing.T) {
	port, _ := echoServer(t)
	addr, listen, in := startTunnel(t, port)
	in.Close()
	if err := listen.wait(t); err != nil {
		t.Errorf("listen side: %v", err)
	}
	if c, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
		c.Close()
		t.Error("the handler's port still answers")
	}
}

// stubbedDial runs the dial side with a preload script that changes the
// sockets it opens (net.connect returns the socket after wrap runs on it, a
// JavaScript function body over `s`). It returns a server that accepts the
// connections the tunnel makes, in order, the dial side, its stdin and the
// bytes it wrote to stdout.
func stubbedDial(t *testing.T, wrap string) (conns <-chan net.Conn, side *tunnelSide, inW *os.File, out func() []byte) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	c := make(chan net.Conn, 4)
	go func() {
		for {
			cn, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { cn.Close() })
			c <- cn
		}
	}()
	stub := filepath.Join(t.TempDir(), "stub.js")
	js := "const net = require('net');\nconst connect = net.connect;\n" +
		"net.connect = function (...a) { const s = connect.apply(this, a); " + wrap + " return s; };\n"
	if err := os.WriteFile(stub, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	var mu sync.Mutex
	var buf bytes.Buffer
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := outR.Read(b)
			mu.Lock()
			buf.Write(b[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	side = startTunnelSideWith(t, stub, inR, outW, "dial", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	inR.Close()
	outW.Close()
	t.Cleanup(func() { inW.Close() })
	return c, side, inW, func() []byte { mu.Lock(); defer mu.Unlock(); return append([]byte(nil), buf.Bytes()...) }
}

// TestT9_EgressTunnelCloseFlushesQueuedData: a close frame handled while the
// socket still holds data the peer sent doesn't drop that data. The stub
// corks the tunnel's socket, so the data is certainly queued in Node when
// the close frame arrives (a socket's end() uncorks it, so no end frame is
// sent first). Connection 2's open frame comes after the close frame on the
// same stream: once the server accepts connection 2, the close was handled.
func TestT9_EgressTunnelCloseFlushesQueuedData(t *testing.T) {
	conns, dial, inW, _ := stubbedDial(t, "s.cork();")
	tail := make([]byte, 10000) // under the 16 KiB mark: stdin is never paused
	rand.Read(tail)
	if _, err := inW.Write(frame(1, 1, nil)); err != nil {
		t.Fatal(err)
	}
	c1 := nextConn(t, dial, conns, "connection 1")
	if _, err := inW.Write(append(append(frame(2, 1, tail), frame(4, 1, nil)...), frame(1, 2, nil)...)); err != nil {
		t.Fatal(err)
	}
	nextConn(t, dial, conns, "connection 2")
	c1.SetReadDeadline(time.Now().Add(10 * time.Second))
	got, err := io.ReadAll(c1)
	if err != nil {
		t.Fatalf("reading connection 1: %v (got %d bytes)", err, len(got))
	}
	if !bytes.Equal(got, tail) {
		t.Fatalf("connection 1 got %d bytes, want the %d the peer sent before closing", len(got), len(tail))
	}
}

// TestT9_EgressTunnelCloseBoundsAHalfOpenSocket: after a close frame, a
// socket that can't flush is destroyed at the flush deadline and not before;
// meanwhile the tunnel does not read from it (its peer feels backpressure)
// and does not frame what the peer writes. The stub's socket never finishes
// a write, so destroySoon() can't close it: only the deadline can.
func TestT9_EgressTunnelCloseBoundsAHalfOpenSocket(t *testing.T) {
	const flush = 1500 * time.Millisecond
	t.Setenv("AGENT_LOOP_TUNNEL_FLUSH_MS", strconv.Itoa(int(flush.Milliseconds())))
	conns, dial, inW, out := stubbedDial(t, "s._write = function () {}; s._writev = function () {};")
	if _, err := inW.Write(frame(1, 1, nil)); err != nil {
		t.Fatal(err)
	}
	c1 := nextConn(t, dial, conns, "connection 1")
	if _, err := inW.Write(append(append(frame(2, 1, []byte("held")), frame(4, 1, nil)...), frame(1, 2, nil)...)); err != nil {
		t.Fatal(err)
	}
	nextConn(t, dial, conns, "connection 2")
	start := time.Now() // the close frame was handled just before this

	// The peer's own writes: the marker must never be framed, and a peer that
	// keeps writing must be stopped by backpressure, because the tunnel has
	// paused its side.
	closed := make(chan time.Time, 1)
	go func() {
		b := make([]byte, 1024)
		for {
			if _, err := c1.Read(b); err != nil {
				closed <- time.Now()
				return
			}
		}
	}()
	marker := []byte("late-bytes-from-the-peer")
	c1.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := c1.Write(marker); err != nil {
		t.Fatalf("writing the marker: %v", err)
	}
	flood := make([]byte, 1<<20)
	blocked := false
	for time.Since(start) < flush*2/3 && !blocked {
		c1.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
		if _, err := c1.Write(flood); err != nil {
			blocked = true
		}
	}
	if !blocked {
		t.Fatal("the peer wrote freely after the close frame: the tunnel still reads from the socket")
	}

	var at time.Time
	select {
	case at = <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the socket was still open 10 s after the close frame, with a flush deadline of 1.5 s")
	}
	if d := at.Sub(start); d < flush*2/3 {
		t.Fatalf("the socket closed %v after the close frame, before the %v flush deadline", d, flush)
	}
	if bytes.Contains(out(), marker) {
		t.Fatal("what the peer wrote after the close frame was framed to the other side")
	}
}
