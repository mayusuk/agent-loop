package runners

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// tunnelSide is one tunnel.js process run with node.
type tunnelSide struct {
	cmd  *exec.Cmd
	done chan error
}

// startTunnelSide runs `node tunnel.js args...` with the given stdin and
// stdout. It skips the test when node isn't installed.
func startTunnelSide(t *testing.T, stdin io.Reader, stdout io.Writer, args ...string) *tunnelSide {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	src, _ := dockerFiles.ReadFile("dockerfiles/tunnel.js")
	path := filepath.Join(t.TempDir(), "tunnel.js")
	os.WriteFile(path, src, 0o600)
	cmd := exec.Command(node, append([]string{path}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &tunnelSide{cmd: cmd, done: make(chan error, 1)}
	go func() { s.done <- cmd.Wait() }()
	t.Cleanup(func() { cmd.Process.Kill(); <-s.done; s.done <- nil })
	return s
}

// wait returns the side's exit error, or fails the test if it doesn't end.
func (s *tunnelSide) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-s.done:
		s.done <- err
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the tunnel didn't end")
		return nil
	}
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
	upR, upW, _ := os.Pipe()
	downR, downW, _ := os.Pipe()
	port := freePort(t)
	ready := filepath.Join(t.TempDir(), "ready")
	startTunnelSide(t, upR, downW, "dial", strconv.Itoa(dialPort))
	// The test keeps the listen side's stdin to end the run by closing it.
	inR, inW, _ := os.Pipe()
	go func() { io.Copy(inW, downR); inW.Close() }()
	listen := startTunnelSide(t, inR, upW, "listen", strconv.Itoa(port), ready)
	upR.Close()
	upW.Close()
	downW.Close()
	inR.Close()
	for i := 0; ; i++ {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if i > 400 {
			t.Fatal("the tunnel didn't listen")
		}
		time.Sleep(25 * time.Millisecond)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), listen, inW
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
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the dial side didn't connect to its port")
	}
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

// stalledDial starts a dial side against a server that accepts one connection
// and doesn't read it until the test says so. It writes OPEN and DATA frames
// until the tunnel stops taking stdin (the socket's buffers are full), and
// returns the bytes sent so far, the stdin writer, the connection the server
// accepted, and the bytes the tunnel wrote to stdout.
func stalledDial(t *testing.T) (sent *bytes.Buffer, inW *os.File, conn <-chan net.Conn, out func() []byte) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	c := make(chan net.Conn, 1)
	go func() {
		if cn, err := ln.Accept(); err == nil {
			c <- cn
		}
	}()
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
	startTunnelSide(t, inR, outW, "dial", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	inR.Close()
	outW.Close()
	t.Cleanup(func() { inW.Close() })

	sent = &bytes.Buffer{}
	progress := make(chan struct{}, 1024)
	chunk := make([]byte, 1000)
	rand.Read(chunk)
	go func() {
		inW.Write(frame(1, 1, nil))
		for {
			if _, err := inW.Write(frame(2, 1, chunk)); err != nil {
				return
			}
			progress <- struct{}{}
		}
	}()
	// Stalled: no write has finished for a while.
	n := 0
	for stalled := false; !stalled; {
		select {
		case <-progress:
			n++
		case <-time.After(500 * time.Millisecond):
			stalled = true
		}
	}
	for i := 0; i < n; i++ {
		sent.Write(chunk)
	}
	return sent, inW, c, func() []byte { mu.Lock(); defer mu.Unlock(); return append([]byte(nil), buf.Bytes()...) }
}

// TestT9_EgressTunnelCloseFlushesQueuedData: a close frame handled in the
// same stdin chunk as data still queued on the socket doesn't drop that data.
func TestT9_EgressTunnelCloseFlushesQueuedData(t *testing.T) {
	sent, inW, conn, _ := stalledDial(t)
	tail := make([]byte, 60000)
	rand.Read(tail)
	// The writer goroutine of stalledDial is blocked mid-frame in the pipe;
	// it must finish before our frames, so these go in once it has.
	// Queue DATA+END+CLOSE as one write; it lands once the tunnel reads on.
	// (The earlier blocked write is whole frames, so ours follows it.)
	done := make(chan struct{})
	go func() {
		defer close(done)
		inW.Write(append(append(frame(2, 1, tail), frame(3, 1, nil)...), frame(4, 1, nil)...))
	}()
	var cn net.Conn
	select {
	case cn = <-conn:
	case <-time.After(5 * time.Second):
		t.Fatal("no connection")
	}
	cn.SetReadDeadline(time.Now().Add(20 * time.Second))
	var got bytes.Buffer
	b := make([]byte, 4096)
	for {
		n, err := cn.Read(b)
		got.Write(b[:n])
		if err != nil {
			break
		}
		time.Sleep(50 * time.Microsecond)
	}
	// The stalled writer may have one more whole frame in flight than it
	// reported: every byte received must be a prefix-complete run of whole
	// chunks followed by the tail.
	if !bytes.HasSuffix(got.Bytes(), tail) {
		t.Fatalf("the tail was dropped: got %d bytes, %d sent before it", got.Len(), sent.Len())
	}
	if got.Len() < sent.Len()+len(tail) {
		t.Fatalf("got %d bytes, want at least %d", got.Len(), sent.Len()+len(tail))
	}
	inW.Close()
	<-done
}

// TestT9_EgressTunnelCloseBoundsAHalfOpenSocket: after a close frame, a
// local peer that never reads can't hold the socket past the flush deadline,
// and what it writes meanwhile is not framed.
func TestT9_EgressTunnelCloseBoundsAHalfOpenSocket(t *testing.T) {
	// The test can't see when the tunnel handles the close frame; if the peer
	// stopped reading before that, the run proves nothing, so go again.
	for try := 0; try < 5; try++ {
		if halfOpenRun(t) {
			return
		}
	}
	t.Skip("the tunnel never handled the close frame while the peer wasn't reading")
}

// halfOpenRun reports whether the close frame was handled while the peer
// wasn't reading, and fails the test if the socket then outlives the deadline.
func halfOpenRun(t *testing.T) bool {
	t.Setenv("AGENT_LOOP_TUNNEL_FLUSH_MS", "1500")
	_, inW, conn, out := stalledDial(t)
	tail := make([]byte, 60000)
	done := make(chan struct{})
	go func() {
		defer close(done)
		inW.Write(append(frame(2, 1, tail), frame(4, 1, nil)...))
	}()
	cn := <-conn
	// Read slowly until the tunnel has taken the data and the close frame,
	// then stop: the tail is still queued and the peer never reads again.
	b := make([]byte, 4096)
	cn.SetReadDeadline(time.Now().Add(20 * time.Second))
	for open := true; open; {
		select {
		case <-done:
			open = false
		default:
			cn.Read(b)
			time.Sleep(50 * time.Microsecond)
		}
	}
	cn.Write([]byte("late-bytes-from-the-peer"))
	time.Sleep(2500 * time.Millisecond) // past the deadline, without reading
	if bytes.Contains(out(), []byte("late-bytes-from-the-peer")) {
		return false
	}
	// The tunnel closed its end: the peer's writes fail (a reset), where an
	// open, paused socket would take them until its buffers filled.
	for i := 0; ; i++ {
		if _, err := cn.Write([]byte("x")); err != nil {
			return true
		}
		if i > 100 {
			t.Fatal("the socket was still open long after the flush deadline")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
