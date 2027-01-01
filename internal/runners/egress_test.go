package runners

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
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
func startEgress(t *testing.T, allow, deny []string, nodeArgs ...string) string {
	t.Helper()
	return startEgressWith(t, map[string]any{"allow": allow, "deny": deny}, "", nodeArgs...)
}

// startEgressWith is startEgress with the rest of the config given, and the
// proxy's stdout in the file out when it isn't "".
func startEgressWith(t *testing.T, conf map[string]any, out string, nodeArgs ...string) string {
	t.Helper()
	addr, err := runEgress(t, conf, out, nodeArgs...)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// runEgress starts the proxy for startEgressWith and waits until it listens.
// Node can take many seconds to start on a busy machine (#708), so the time
// limit is long, and a proxy that exits ends the wait at once. The error
// carries the proxy's stderr.
func runEgress(t *testing.T, conf map[string]any, out string, nodeArgs ...string) (string, error) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	port := freePort(t)
	dir := t.TempDir()
	src, _ := dockerFiles.ReadFile("dockerfiles/egress.js")
	os.WriteFile(filepath.Join(dir, "egress.js"), src, 0o600)
	ready := filepath.Join(dir, "ready")
	conf["port"], conf["ready"] = port, ready
	cfg, _ := json.Marshal(conf)
	os.WriteFile(filepath.Join(dir, "egress.json"), cfg, 0o600)
	cmd := exec.Command(node, append(nodeArgs, filepath.Join(dir, "egress.js"), filepath.Join(dir, "egress.json"))...)
	var stderr bytes.Buffer // read only after exited is closed
	cmd.Stderr = &stderr
	if out != "" {
		f, err := os.Create(out)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		cmd.Stdout = f
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	stop := func() { cmd.Process.Kill(); <-exited }
	const limit = time.Minute
	timeout := time.After(limit)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-exited:
			return "", fmt.Errorf("the egress proxy exited before it listened (%v), stderr:\n%s", cmd.ProcessState, &stderr)
		case <-timeout:
			stop()
			return "", fmt.Errorf("the egress proxy didn't start within %v, stderr:\n%s", limit, &stderr)
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Cleanup(func() {
		stop()
		if t.Failed() && stderr.Len() > 0 {
			t.Logf("the egress proxy's stderr:\n%s", &stderr)
		}
	})
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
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

// TestT9_EgressProxySendsTheAllowedHostUpstream: a plain-HTTP request's
// Host header is the allowed URL's host, not the client's, so an allowed
// host on a shared address can't front for another site (review R13). The
// test lifts the local-address refusal with a preload, so the upstream can
// be a listener on loopback.
func TestT9_EgressProxySendsTheAllowedHostUpstream(t *testing.T) {
	hosts := make(chan string, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hosts <- r.Host
	}))
	defer up.Close()
	hook := filepath.Join(t.TempDir(), "local-ok.js")
	os.WriteFile(hook, []byte("require('net').BlockList.prototype.check = () => false;\n"), 0o600)
	addr := startEgress(t, []string{"127.0.0.1"}, []string{}, "--require", hook)
	target := strings.TrimPrefix(up.URL, "http://")
	// proxyStatus sends "Host: x", which isn't the URL's host.
	if got, body := proxyStatus(t, addr, "GET http://"+target+"/ HTTP/1.1"); got != "200" {
		t.Fatalf("status %s %q, want 200", got, body)
	}
	if h := <-hosts; h != target {
		t.Errorf("upstream Host = %q, want %q", h, target)
	}
}

// TestT9_EgressProxyListensOnlyOnLoopback: the proxy answers on loopback
// only, so it is reachable through the run's tunnel and not from another
// container on the bridge.
func TestT9_EgressProxyListensOnlyOnLoopback(t *testing.T) {
	addr := startEgress(t, []string{"github.com"}, LoopbackDomains)
	_, port, _ := net.SplitHostPort(addr)
	ip := nonLoopbackIP(t)
	if c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, port), 2*time.Second); err == nil {
		c.Close()
		t.Errorf("the proxy answers on %s", ip)
	}
}

// nonLoopbackIP is an IPv4 address of this machine that isn't loopback.
func nonLoopbackIP(t *testing.T) string {
	t.Helper()
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	t.Skip("no address but loopback")
	return ""
}

// TestIssue708_AnEgressProxyThatStartsSlowlyIsWaitedFor: on a busy machine
// node took over 5 s to start, and the tests that use the proxy failed.
func TestIssue708_AnEgressProxyThatStartsSlowlyIsWaitedFor(t *testing.T) {
	hook := filepath.Join(t.TempDir(), "slow.js")
	os.WriteFile(hook, []byte("Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 6000);\n"), 0o600)
	addr := startEgress(t, []string{}, LoopbackDomains, "--require", hook)
	if got, body := proxyStatus(t, addr, "CONNECT other.invalid:443 HTTP/1.1"); got != "403" {
		t.Errorf("status %s %q, want 403", got, body)
	}
}

// TestIssue708_AnEgressProxyThatExitsIsReportedAtOnce: a proxy that can't
// start isn't waited for, and the error says why it ended.
func TestIssue708_AnEgressProxyThatExitsIsReportedAtOnce(t *testing.T) {
	// 192.0.2.1 (TEST-NET-1) is no address of this machine, so listen fails.
	_, err := runEgress(t, map[string]any{"listen": "192.0.2.1", "allow": []string{}, "deny": LoopbackDomains}, "")
	if err == nil {
		t.Fatal("the proxy started")
	}
	for _, want := range []string{"exited before it listened (exit status 1)", "EADDRNOTAVAIL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
	}
}
