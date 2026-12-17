package githubtest_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// readStub answers each request with the next of statuses (the last one
// repeats), with header h on a failure, and counts the requests.
type readStub struct {
	srv   *httptest.Server
	calls atomic.Int32
}

func newReadStub(t *testing.T, h http.Header, body string, statuses ...int) *readStub {
	t.Helper()
	s := &readStub{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(s.calls.Add(1)) - 1
		st := statuses[min(n, len(statuses)-1)]
		if st >= 300 {
			for k, v := range h {
				w.Header()[k] = v
			}
			w.WriteHeader(st)
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(`[{"body":"hello"}]`))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *readStub) driver() (*githubtest.Driver, ports.Actor) {
	owner := ports.Actor{ID: "1", Login: "owner"}
	return &githubtest.Driver{BaseURL: s.srv.URL, Repo: "acme/widgets", Owner: owner,
		Tokens: map[string]string{"1": "tok"}, ReadRetryStep: time.Millisecond}, owner
}

// Issue #444: the tier 4 leak check's read that gets one 500 and then 200
// passes, with the 200's body.
func TestIssue444_ReadRetries500Then200(t *testing.T) {
	s := newReadStub(t, nil, `{"message":"Server Error"}`, 500, 200)
	d, owner := s.driver()
	var got []struct {
		Body string `json:"body"`
	}
	if err := d.Call(owner, http.MethodGet, "/issues/104/comments?per_page=100", nil, &got); err != nil {
		t.Fatalf("Call: %v", err)
	}
	if len(got) != 1 || got[0].Body != "hello" {
		t.Errorf("got %+v, want the 200's body", got)
	}
	if n := s.calls.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

// Issue #444: a read that gets a 5xx on every try fails after the tries,
// naming the request, the status and the tries.
func TestIssue444_ReadPersistent5xxFails(t *testing.T) {
	for _, st := range []int{500, 502, 503} {
		s := newReadStub(t, nil, `{"message":"Bad"}`, st)
		d, owner := s.driver()
		err := d.Call(owner, http.MethodGet, "/issues/104/comments?per_page=100", nil, nil)
		if err == nil {
			t.Fatalf("%d: Call succeeded, want an error", st)
		}
		for _, want := range []string{"GET /issues/104/comments?per_page=100", "as owner", ": " + strconv.Itoa(st) + " ", "after 4 tries"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%d: error %q does not contain %q", st, err, want)
			}
		}
		if n := s.calls.Load(); n != 4 {
			t.Errorf("%d: %d requests, want 4", st, n)
		}
	}
}

// Issue #444: ReadTries sets the number of tries.
func TestIssue444_ReadTriesConfigurable(t *testing.T) {
	s := newReadStub(t, nil, "", 500)
	d, owner := s.driver()
	d.ReadTries = 2
	if err := d.Call(owner, http.MethodGet, "/pulls/1", nil, nil); err == nil || !strings.Contains(err.Error(), "after 2 tries") {
		t.Errorf("error %v, want one after 2 tries", err)
	}
	if n := s.calls.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

// Issue #444: a 4xx other than rate limiting is not retried, and a refusal
// still unwraps to ErrPermission.
func TestIssue444_ReadOther4xxNotRetried(t *testing.T) {
	cases := []struct {
		name   string
		status int
		header http.Header
		body   string
		perm   bool
	}{
		{"404", 404, nil, `{"message":"Not Found"}`, false},
		{"422", 422, nil, `{"message":"Validation Failed"}`, false},
		{"403 refused", 403, nil, `{"message":"Resource not accessible by integration"}`, true},
		{"401", 401, nil, `{"message":"Bad credentials"}`, true},
		{"403 primary limit", 403, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {"1795000000"}}, `{"message":"API rate limit exceeded"}`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newReadStub(t, c.header, c.body, c.status, 200)
			d, owner := s.driver()
			err := d.Call(owner, http.MethodGet, "/issues/1", nil, nil)
			if err == nil {
				t.Fatal("Call succeeded, want the first answer's error")
			}
			if n := s.calls.Load(); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
			if got := errors.Is(err, ports.ErrPermission); got != c.perm {
				t.Errorf("errors.Is(err, ErrPermission) = %v, want %v (%v)", got, c.perm, err)
			}
		})
	}
}

// Issue #444: a secondary rate limit (429, or 403 with Retry-After or the
// "secondary rate limit" message) is retried like a 5xx.
func TestIssue444_ReadSecondaryLimitRetried(t *testing.T) {
	cases := []struct {
		name   string
		status int
		header http.Header
		body   string
	}{
		{"429", 429, nil, `{"message":"Too Many Requests"}`},
		{"403 Retry-After", 403, http.Header{"Retry-After": {"0"}}, `{"message":"You have exceeded a secondary rate limit"}`},
		{"403 message", 403, nil, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newReadStub(t, c.header, c.body, c.status, 200)
			d, owner := s.driver()
			if err := d.Call(owner, http.MethodGet, "/issues/1/comments", nil, nil); err != nil {
				t.Fatalf("Call: %v", err)
			}
			if n := s.calls.Load(); n != 2 {
				t.Errorf("%d requests, want 2", n)
			}
		})
	}
}

// Issue #444: only reads are retried. A write that gets a 500 fails at
// once: the driver's writes have no idempotency key.
func TestIssue444_WriteNotRetried(t *testing.T) {
	s := newReadStub(t, nil, `{"message":"Server Error"}`, 500, 200)
	d, owner := s.driver()
	if err := d.Call(owner, http.MethodPost, "/issues/1/comments", map[string]string{"body": "x"}, nil); err == nil {
		t.Fatal("Call succeeded, want the 500")
	}
	if n := s.calls.Load(); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// Issue #444 (review R1): the waits between read tries double from
// ReadRetryStep; a Retry-After longer than the backoff is waited for
// instead, and no wait is longer than a minute.
func TestIssue444_ReadRetryWaits(t *testing.T) {
	cases := []struct {
		name       string
		retryAfter string
		want       []time.Duration
	}{
		{"backoff doubles", "", []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
		{"Retry-After longer than the backoff", "3", []time.Duration{3 * time.Second, 3 * time.Second, 4 * time.Second}},
		{"Retry-After capped at a minute", "3600", []time.Duration{time.Minute, time.Minute, time.Minute}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var h http.Header
			if c.retryAfter != "" {
				h = http.Header{"Retry-After": {c.retryAfter}}
			}
			s := newReadStub(t, h, `{"message":"Too Many Requests"}`, 429, 429, 429, 200)
			d, owner := s.driver()
			d.ReadRetryStep = 0 // the default, 1s
			var got []time.Duration
			githubtest.SetSleep(d, func(w time.Duration) { got = append(got, w) })
			if err := d.Call(owner, http.MethodGet, "/issues/1/comments", nil, nil); err != nil {
				t.Fatalf("Call: %v", err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("waits %v, want %v", got, c.want)
			}
			if n := s.calls.Load(); n != 4 {
				t.Errorf("%d requests, want 4", n)
			}
		})
	}
}

// Issue #444 (review R2): a read that gets no answer (the connection is
// closed) is retried; a write that gets none is not.
func TestIssue444_ReadConnectionErrorRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	owner := ports.Actor{ID: "1", Login: "owner"}
	d := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/widgets", Owner: owner,
		Tokens: map[string]string{"1": "tok"}, ReadRetryStep: time.Millisecond}
	if err := d.Call(owner, http.MethodGet, "/issues/1", nil, nil); err != nil {
		t.Fatalf("GET: %v", err)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("GET: %d requests, want 2", n)
	}

	calls.Store(0)
	if err := d.Call(owner, http.MethodPost, "/issues/1/comments", map[string]string{"body": "x"}, nil); err == nil {
		t.Error("POST succeeded, want the connection error")
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("POST: %d requests, want 1", n)
	}
}
