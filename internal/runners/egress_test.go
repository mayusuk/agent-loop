package runners

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// startEgress runs the docker runner's egress proxy (dockerfiles/egress.js)
// with node on a local port and returns its address. It skips the test
// when node isn't installed.
func startEgress(t *testing.T, allow, deny []string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	dir := t.TempDir()
	src, _ := dockerFiles.ReadFile("dockerfiles/egress.js")
	os.WriteFile(filepath.Join(dir, "egress.js"), src, 0o600)
	ready := filepath.Join(dir, "ready")
	cfg, _ := json.Marshal(map[string]any{"port": port, "allow": allow, "deny": deny, "ready": ready})
	os.WriteFile(filepath.Join(dir, "egress.json"), cfg, 0o600)
	cmd := exec.Command(node, filepath.Join(dir, "egress.js"), filepath.Join(dir, "egress.json"))
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for i := 0; ; i++ {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if i > 200 {
			t.Fatal("the egress proxy didn't start")
		}
		time.Sleep(25 * time.Millisecond)
	}
	// egress.js listens on every interface; tests talk to it on loopback.
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

// proxyStatus sends one raw request line to the proxy and returns the
// status code and the body.
func proxyStatus(t *testing.T, addr, line string) (string, string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	host := "x"
	if f := strings.Fields(line); len(f) > 1 && f[0] == "CONNECT" {
		host = f[1]
	}
	if _, err := c.Write([]byte(line + "\r\nHost: " + host + "\r\nConnection: close\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	status, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("%s: no answer: %v", line, err)
	}
	f := strings.Fields(status)
	if len(f) < 2 {
		t.Fatalf("%s: status %q", line, status)
	}
	for {
		h, err := r.ReadString('\n')
		if err != nil || strings.TrimSpace(h) == "" {
			break
		}
	}
	body, _ := io.ReadAll(r)
	return f[1], strings.TrimSpace(string(body))
}

// TestT9_EgressProxyAllowsOnlyTheAllowlist: the proxy's matching rules
// (work plan #164 D5). Names under .invalid never resolve, so an allowed
// one gets 502 (the proxy tried to resolve it) and a refused one 403.
func TestT9_EgressProxyAllowsOnlyTheAllowlist(t *testing.T) {
	addr := startEgress(t, []string{"*.example.invalid", "exact.invalid", "localhost", "::1", "host.docker.internal"}, LoopbackDomains)
	for _, c := range []struct{ line, want string }{
		{"CONNECT a.example.invalid:443 HTTP/1.1", "502"},           // a subdomain of a *. entry
		{"CONNECT b.a.example.invalid:443 HTTP/1.1", "502"},         // any depth
		{"CONNECT A.Example.INVALID.:443 HTTP/1.1", "502"},          // case and a trailing dot
		{"CONNECT exact.invalid HTTP/1.1", "502"},                   // no port: 443
		{"CONNECT example.invalid:443 HTTP/1.1", "403"},             // the apex of a *. entry
		{"CONNECT xexample.invalid:443 HTTP/1.1", "403"},            // not a subdomain
		{"CONNECT sub.exact.invalid:443 HTTP/1.1", "403"},           // an exact entry has no subdomains
		{"CONNECT other.invalid:443 HTTP/1.1", "403"},               // not listed
		{"CONNECT localhost:443 HTTP/1.1", "403"},                   // LoopbackDomains, even when listed
		{"CONNECT host.docker.internal:443 HTTP/1.1", "403"},        // the same
		{"CONNECT [::1]:443 HTTP/1.1", "403"},                       // a bracketed IPv6 literal
		{"CONNECT :443 HTTP/1.1", "403"},                            // no host
		{"GET http://a.example.invalid/x HTTP/1.1", "502"},          // plain HTTP to an allowed name
		{"GET http://example.invalid/ HTTP/1.1", "403"},             // plain HTTP elsewhere
		{"GET ftp://a.example.invalid/ HTTP/1.1", "403"},            // another scheme
		{"GET https://a.example.invalid/ HTTP/1.1", "403"},          // https only through CONNECT
		{"GET /relative HTTP/1.1", "400"},                           // not a proxy request
		{"GET http://localhost:3128/ HTTP/1.1", "403"},              // loopback over plain HTTP
		{"CONNECT LOCALHOST.:443 HTTP/1.1", "403"},                  // a denied name, any spelling
		{"CONNECT a.localhost:443 HTTP/1.1", "403"},                 // *.localhost
		{"CONNECT a.example.invalid.evil.test:443 HTTP/1.1", "403"}, // a suffix after the domain
	} {
		if got, body := proxyStatus(t, addr, c.line); got != c.want {
			t.Errorf("%s: %s %q, want %s", c.line, got, body, c.want)
		}
	}
}

// TestT9_EgressProxyRefusesNamesThatLeadToLocalAddresses: an allowed name
// or address that resolves to loopback, the local network or link-local
// is refused before anything connects (work plan #164 D13, review R8).
func TestT9_EgressProxyRefusesNamesThatLeadToLocalAddresses(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	reached := make(chan struct{}, 16)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			reached <- struct{}{}
			c.Close()
		}
	}()
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	// localhost resolves to loopback, as a rebinding name would.
	addr := startEgress(t, []string{"localhost", "127.0.0.1", "10.1.2.3", "169.254.169.254", "::ffff:127.0.0.1", "fd00::1", "fe80::1", "100.64.0.1", "0.0.0.0"}, []string{})
	for _, line := range []string{
		"CONNECT localhost:" + port + " HTTP/1.1",
		"CONNECT 127.0.0.1:" + port + " HTTP/1.1",
		"CONNECT 10.1.2.3:443 HTTP/1.1",
		"CONNECT 169.254.169.254:80 HTTP/1.1",
		"CONNECT [::ffff:127.0.0.1]:" + port + " HTTP/1.1",
		"CONNECT [fd00::1]:443 HTTP/1.1",
		"CONNECT [fe80::1]:443 HTTP/1.1",
		"CONNECT 100.64.0.1:443 HTTP/1.1",
		"CONNECT 0.0.0.0:" + port + " HTTP/1.1",
		"GET http://localhost:" + port + "/ HTTP/1.1",
		"GET http://169.254.169.254/latest/meta-data/ HTTP/1.1",
	} {
		got, body := proxyStatus(t, addr, line)
		if got != "403" || !strings.Contains(body, "local address") {
			t.Errorf("%s: %s %q, want 403 for a local address", line, got, body)
		}
	}
	select {
	case <-reached:
		t.Error("the proxy connected to a loopback listener")
	default:
	}
}
