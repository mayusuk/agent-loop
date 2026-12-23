package githubtest_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// putAnswer is a scripted answer to one PUT /contents: status and body,
// and whether the write is made first (a write whose response was lost).
// Status 0 closes the connection without an answer.
type putAnswer struct {
	status int
	body   string
	land   bool
}

// contentsStub is a repository's contents API on one branch: GET and PUT
// /contents/<path> with blob SHAs, and GET /branches/<name>. PUTs answer
// from script in order; once it runs out they behave as GitHub does,
// refusing a stale SHA with 409 "does not match".
type contentsStub struct {
	srv *httptest.Server

	mu        sync.Mutex
	files     map[string]stubFile
	script    []putAnswer
	stale     int  // contents reads still to serve the blob before the last write
	staleNext bool // the next PUT sets stale to 1
	prev      map[string]stubFile
	puts      int
	reads     int
	commit    int
	stalePath string    // when set, stale applies to this path only
	failPath  string    // when set, the next PUT of this path answers fail
	fail      putAnswer // see failPath; it does not land
	staleTips int       // branch reads still to serve the first tip, c0
}

type stubFile struct {
	sha     string
	content string
}

func newContentsStub(t *testing.T, script ...putAnswer) *contentsStub {
	t.Helper()
	s := &contentsStub{files: map[string]stubFile{}, prev: map[string]stubFile{}, script: script}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *contentsStub) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	const repo = "/repos/acme/widgets"
	p := strings.TrimPrefix(r.URL.Path, repo)
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/branches/"):
		if s.staleTips > 0 {
			s.staleTips--
			_, _ = w.Write([]byte(`{"commit":{"sha":"c0"}}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"commit":{"sha":"c%d"}}`, s.commit)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/contents/"):
		s.reads++
		f, ok := s.files[strings.TrimPrefix(p, "/contents/")]
		if s.stale > 0 && (s.stalePath == "" || strings.HasSuffix(p, "/"+s.stalePath)) {
			s.stale--
			f, ok = s.prev[strings.TrimPrefix(p, "/contents/")]
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"sha": f.sha, "content": base64.StdEncoding.EncodeToString([]byte(f.content))})
	case r.Method == http.MethodPut && strings.HasPrefix(p, "/contents/"):
		s.puts++
		if s.staleNext {
			s.staleNext, s.stale = false, 1
		}
		path := strings.TrimPrefix(p, "/contents/")
		var in struct {
			SHA     string `json:"sha"`
			Content string `json:"content"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if s.failPath != "" && path == s.failPath {
			s.failPath = ""
			w.WriteHeader(s.fail.status)
			_, _ = w.Write([]byte(s.fail.body))
			return
		}
		if len(s.script) > 0 {
			a := s.script[0]
			s.script = s.script[1:]
			if a.land {
				s.write(path, in.Content)
			}
			if a.status == 0 {
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			}
			w.WriteHeader(a.status)
			_, _ = w.Write([]byte(a.body))
			return
		}
		if f, ok := s.files[path]; ok && in.SHA != f.sha || !ok && in.SHA != "" {
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprintf(w, `{"message":"%s does not match %s"}`, path, in.SHA)
			return
		}
		s.write(path, in.Content)
		_, _ = fmt.Fprintf(w, `{"commit":{"sha":"c%d"}}`, s.commit)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *contentsStub) write(path, b64 string) {
	raw, _ := base64.StdEncoding.DecodeString(b64)
	s.commit++
	s.prev[path] = s.files[path]
	s.files[path] = stubFile{sha: fmt.Sprintf("b%d", s.commit), content: string(raw)}
}

func (s *contentsStub) file(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.files[path].content
}

func (s *contentsStub) counts() (puts, reads int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.puts, s.reads
}

// driver returns a driver on the stub whose waits are recorded, not slept.
func (s *contentsStub) driver() (*githubtest.Driver, ports.Actor, *[]time.Duration) {
	owner := ports.Actor{ID: "1", Login: "owner"}
	d := &githubtest.Driver{BaseURL: s.srv.URL, Repo: "acme/widgets", Owner: owner,
		Tokens: map[string]string{"1": "tok"}}
	waits := &[]time.Duration{}
	githubtest.SetSleep(d, func(w time.Duration) { *waits = append(*waits, w) })
	return d, owner, waits
}

const doesNotMatch = `{"message":"conformance.txt does not match 3909f2765607b24710a888eb0a17a07cfba4dc63"}`

// write is Push or PushFiles to branch "b1", returning the path it writes.
type write struct {
	name string
	path string
	do   func(d *githubtest.Driver, as ports.Actor) (ports.Commit, error)
}

var writes = []write{
	{"Push", githubtest.ChangedFile, func(d *githubtest.Driver, as ports.Actor) (ports.Commit, error) {
		return d.Push(as, "b1")
	}},
	{"PushFiles", "plans/c22/plan.md", func(d *githubtest.Driver, as ports.Actor) (ports.Commit, error) {
		return d.PushFiles(as, "b1", map[string]string{"plans/c22/plan.md": "# Plan\n"})
	}},
}

// Issue #509: a contents write refused with 409 "does not match" (the
// SHA read was stale) or answered with a 5xx is retried after reading the
// file again, and the retry's commit is returned.
func TestIssue509_ContentsWriteRetried(t *testing.T) {
	answers := []struct {
		name string
		a    putAnswer
	}{
		{"409 does not match", putAnswer{status: 409, body: doesNotMatch}},
		{"500", putAnswer{status: 500, body: `{"message":"Server Error"}`}},
		{"502", putAnswer{status: 502, body: `{"message":"Bad Gateway"}`}},
		{"no answer", putAnswer{status: 0}},
	}
	for _, w := range writes {
		for _, c := range answers {
			t.Run(w.name+"/"+c.name, func(t *testing.T) {
				s := newContentsStub(t, c.a)
				d, owner, waits := s.driver()
				got, err := w.do(d, owner)
				if err != nil {
					t.Fatalf("%s: %v", w.name, err)
				}
				if got != "c1" {
					t.Errorf("commit %q, want the retry's c1", got)
				}
				puts, reads := s.counts()
				if puts != 2 || reads != 2 {
					t.Errorf("%d PUTs and %d contents reads, want 2 and 2 (the file read again before the retry)", puts, reads)
				}
				if !slices.Equal(*waits, []time.Duration{time.Second}) {
					t.Errorf("waits %v, want [1s]", *waits)
				}
			})
		}
	}
}

// Issue #509: a retry after a stale SHA uses the SHA read again, and a
// Push keeps its one new line.
func TestIssue509_PushRetryUsesFreshSHA(t *testing.T) {
	s := newContentsStub(t)
	d, owner, _ := s.driver()
	if _, err := d.Push(owner, "b1"); err != nil {
		t.Fatalf("first Push: %v", err)
	}
	s.mu.Lock()
	s.script = []putAnswer{{status: 409, body: doesNotMatch}}
	s.mu.Unlock()
	if _, err := d.Push(owner, "b1"); err != nil {
		t.Fatalf("second Push: %v", err)
	}
	if got, want := s.file(githubtest.ChangedFile), "push 2 by owner\npush 1 by owner\n"; got != want {
		t.Errorf("file %q, want %q", got, want)
	}
}

// Issue #509: a write that landed although its answer was a 5xx is not
// made again: the file read before the retry already holds it, and the
// branch tip is returned.
func TestIssue509_LandedWriteNotRepeated(t *testing.T) {
	for _, w := range writes {
		for _, a := range []putAnswer{{status: 500, body: `{"message":"Server Error"}`, land: true}, {status: 0, land: true}} {
			t.Run(fmt.Sprintf("%s/%d", w.name, a.status), func(t *testing.T) {
				s := newContentsStub(t, a)
				d, owner, _ := s.driver()
				got, err := w.do(d, owner)
				if err != nil {
					t.Fatalf("%s: %v", w.name, err)
				}
				if got != "c1" {
					t.Errorf("commit %q, want the tip c1", got)
				}
				if puts, _ := s.counts(); puts != 1 {
					t.Errorf("%d PUTs, want 1", puts)
				}
				if w.name == "Push" {
					if got, want := s.file(w.path), "push 1 by owner\n"; got != want {
						t.Errorf("file %q, want %q", got, want)
					}
				}
			})
		}
	}
}

// Issue #509 (review R1): a write that landed although its answer was a
// 5xx, then a stale read and a 409 for the retry built from it, is still
// recognised once the read is fresh: one write, and the tip returned.
func TestIssue509_LandedWriteNotRepeatedAfterStaleRead(t *testing.T) {
	s := newContentsStub(t)
	d, owner, _ := s.driver()
	if _, err := d.Push(owner, "b1"); err != nil {
		t.Fatalf("first Push: %v", err)
	}
	s.mu.Lock()
	// PUT 2 lands and answers 500; the read after it serves the old blob,
	// so PUT 3 carries a stale SHA and is refused as GitHub does.
	s.script = []putAnswer{{status: 500, body: `{"message":"Server Error"}`, land: true}}
	s.mu.Unlock()
	s.serveStaleAfterNextWrite()
	got, err := d.Push(owner, "b1")
	if err != nil {
		t.Fatalf("second Push: %v", err)
	}
	if got != "c2" {
		t.Errorf("commit %q, want the tip c2", got)
	}
	if want := "push 2 by owner\npush 1 by owner\n"; s.file(githubtest.ChangedFile) != want {
		t.Errorf("file %q, want %q", s.file(githubtest.ChangedFile), want)
	}
	if puts, _ := s.counts(); puts != 3 {
		t.Errorf("%d PUTs, want 3 (the first push, the landed one, the refused one)", puts)
	}
}

// Issue #509 (review R4): a PushFiles of the content the file already
// holds whose PUT gets a 5xx that did not land is retried, not taken as
// landed: the content can't tell the two apart, and the caller expects
// a new commit.
func TestIssue509_UnchangedContentRetriedAfter5xx(t *testing.T) {
	s := newContentsStub(t)
	d, owner, _ := s.driver()
	files := map[string]string{"plans/c22/plan.md": "# Plan\n"}
	if _, err := d.PushFiles(owner, "b1", files); err != nil {
		t.Fatalf("first PushFiles: %v", err)
	}
	s.mu.Lock()
	s.script = []putAnswer{{status: 500, body: `{"message":"Server Error"}`}}
	s.mu.Unlock()
	got, err := d.PushFiles(owner, "b1", files)
	if err != nil {
		t.Fatalf("second PushFiles: %v", err)
	}
	if got != "c2" {
		t.Errorf("commit %q, want the retry's new commit c2", got)
	}
	if puts, _ := s.counts(); puts != 3 {
		t.Errorf("%d PUTs, want 3 (the first push, the 500, the retry)", puts)
	}
}

// Issue #553: the content a PUT was built from can be stale, so content
// that differs from it doesn't show that the PUT landed. A PUT that got a
// 500 and did not land is written again although the file already holds
// its content from an earlier push, and the caller gets a new commit.
func TestIssue553_StaleReadDoesNotMakeALostWriteLookLanded(t *testing.T) {
	s := newContentsStub(t)
	d, owner, _ := s.driver()
	const path = "plans/c22/plan.md"
	push := func(content string) (ports.Commit, error) {
		return d.PushFiles(owner, "b1", map[string]string{path: content})
	}
	for _, c := range []string{"A", "B"} {
		if _, err := push(c); err != nil {
			t.Fatalf("PushFiles %s: %v", c, err)
		}
	}
	s.mu.Lock()
	s.stale = 1 // the third push first reads A
	s.script = []putAnswer{{status: 500, body: `{"message":"Server Error"}`}}
	s.mu.Unlock()
	got, err := push("B")
	if err != nil {
		t.Fatalf("third PushFiles: %v", err)
	}
	if got != "c3" {
		t.Errorf("commit %q, want the retry's new commit c3", got)
	}
	if puts, _ := s.counts(); puts != 4 {
		t.Errorf("%d PUTs, want 4 (A, B, the 500, the retry)", puts)
	}
	if got := s.file(path); got != "B" {
		t.Errorf("file %q, want B", got)
	}
}

// Issue #553: the second file of a PushFiles is judged against the first
// file's commit, not the tip from before the call.
func TestIssue553_EachFileIsJudgedAgainstTheCommitBeforeIt(t *testing.T) {
	s := newContentsStub(t)
	d, owner, _ := s.driver()
	for _, c := range []string{"A", "B"} {
		if _, err := d.PushFiles(owner, "b1", map[string]string{"b.md": c}); err != nil {
			t.Fatalf("PushFiles %s: %v", c, err)
		}
	}
	s.mu.Lock()
	s.stalePath, s.stale = "b.md", 1
	s.failPath, s.fail = "b.md", putAnswer{status: 500, body: `{"message":"Server Error"}`}
	s.mu.Unlock()
	got, err := d.PushFiles(owner, "b1", map[string]string{"a.md": "new", "b.md": "B"})
	if err != nil {
		t.Fatalf("PushFiles: %v", err)
	}
	if got != "c4" {
		t.Errorf("commit %q, want c4 (a.md is c3, b.md's retry c4)", got)
	}
}

// Issue #553: when a Push landed but the branch's tip still reads as the
// old one, the push is not added a second time.
func TestIssue553_StaleTipDoesNotRepeatAPushsLine(t *testing.T) {
	s := newContentsStub(t, putAnswer{status: 500, body: `{"message":"Server Error"}`, land: true})
	d, owner, _ := s.driver()
	s.mu.Lock()
	s.staleTips = 2 // the read before the PUT and the one after it
	s.mu.Unlock()
	if _, err := d.Push(owner, "b1"); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if got, want := s.file(githubtest.ChangedFile), "push 1 by owner\n"; got != want {
		t.Errorf("file %q, want %q", got, want)
	}
}

// Issue #509: a write refused on every try fails after 4 tries with the
// last error, waiting 1s, 2s and 4s between them.
func TestIssue509_ContentsWriteBounded(t *testing.T) {
	for _, w := range writes {
		for _, a := range []putAnswer{{status: 409, body: doesNotMatch}, {status: 503, body: `{"message":"Unavailable"}`}} {
			t.Run(fmt.Sprintf("%s/%d", w.name, a.status), func(t *testing.T) {
				s := newContentsStub(t, a, a, a, a, a)
				d, owner, waits := s.driver()
				_, err := w.do(d, owner)
				if err == nil {
					t.Fatalf("%s succeeded, want the last error", w.name)
				}
				for _, want := range []string{"PUT /contents/" + w.path, "as owner", fmt.Sprintf(": %d ", a.status), "after 4 tries"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not contain %q", err, want)
					}
				}
				if puts, _ := s.counts(); puts != 4 {
					t.Errorf("%d PUTs, want 4", puts)
				}
				if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}; !slices.Equal(*waits, want) {
					t.Errorf("waits %v, want %v", *waits, want)
				}
			})
		}
	}
}

// Issue #509: other refusals of a contents write are not retried: a 409
// that isn't "does not match", a 422, and a permission refusal.
func TestIssue509_OtherWriteErrorsNotRetried(t *testing.T) {
	for _, w := range writes {
		for _, a := range []putAnswer{
			{status: 409, body: `{"message":"Git Repository is empty."}`},
			{status: 422, body: `{"message":"Invalid request.\n\n\"sha\" wasn't supplied."}`},
			{status: 403, body: `{"message":"Resource not accessible by integration"}`},
		} {
			t.Run(fmt.Sprintf("%s/%d", w.name, a.status), func(t *testing.T) {
				s := newContentsStub(t, a)
				d, owner, _ := s.driver()
				if _, err := w.do(d, owner); err == nil {
					t.Fatalf("%s succeeded, want the %d", w.name, a.status)
				}
				if puts, _ := s.counts(); puts != 1 {
					t.Errorf("%d PUTs, want 1", puts)
				}
			})
		}
	}
}

// serveStaleAfterNextWrite makes the first contents read after the next
// PUT serve the blob that PUT replaced, as GitHub can right after a write.
func (s *contentsStub) serveStaleAfterNextWrite() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.staleNext = true
}
