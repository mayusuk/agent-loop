package runners

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// toolCall is one tool call that scriptedAPI makes Claude Code do.
type toolCall struct {
	Name  string
	Input map[string]string
}

// scriptedAPI is a stand-in for the Anthropic API on loopback. It answers each
// turn of the agent with the next call, then with "done", so a real Claude Code
// runs exactly these calls, with no account and no model. results returns what
// each call gave back.
func scriptedAPI(t *testing.T, calls []toolCall) (url string, results func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"input_tokens":1}`)
			return
		}
		var q struct {
			Model string
			Tools []struct{ Name string }
			// A message's content is a string or a list of blocks.
			Messages []struct{ Content json.RawMessage }
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var done []string
		for _, m := range q.Messages {
			var blocks []struct {
				Type    string
				Content json.RawMessage
			}
			if json.Unmarshal(m.Content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				if b.Type == "tool_result" {
					done = append(done, string(b.Content))
				}
			}
		}
		block, delta, stop := map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": "done"}, "end_turn"
		// Claude Code's other requests have no tools.
		if len(q.Tools) > 0 {
			mu.Lock()
			if len(done) > len(got) {
				got = done
			}
			mu.Unlock()
			if len(done) < len(calls) {
				in, _ := json.Marshal(calls[len(done)].Input)
				block = map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", len(done)), "name": calls[len(done)].Name, "input": map[string]any{}}
				delta, stop = map[string]any{"type": "input_json_delta", "partial_json": string(in)}, "tool_use"
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(name string, v map[string]any) {
			v["type"] = name
			b, _ := json.Marshal(v)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		}
		event("message_start", map[string]any{"message": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": q.Model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}})
		event("content_block_start", map[string]any{"index": 0, "content_block": block})
		event("content_block_delta", map[string]any{"index": 0, "delta": delta})
		event("content_block_stop", map[string]any{"index": 0})
		event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 1}})
		event("message_stop", map[string]any{})
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// TestLiveSandboxHidesOtherProjects runs project a's stage as a worker does:
// the local runner starts the real agent-loop-claude, which starts the real
// Claude Code with the owner's settings loaded. The work area also has project
// b, and gets project "late" while the run's commands are going (#689). The
// owner's settings and home are temporary ones, and the API is scriptedAPI, so
// nothing of the real owner's is read. It is skipped unless AGENT_LOOP_LIVE=1,
// and needs claude on PATH.
func TestLiveSandboxHidesOtherProjects(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 to run commands inside the Claude Code sandbox")
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the Claude Code sandbox runs on macOS and Linux")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude is not on PATH")
	}
	handler := filepath.Join(t.TempDir(), "agent-loop-claude")
	if out, err := exec.Command("go", "build", "-o", handler, "github.com/mayusuk/agent-loop/handlers/cmd/agent-loop-claude").CombinedOutput(); err != nil {
		t.Fatalf("build the handler: %v\n%s", err, out)
	}
	allow := func(p string) string {
		return fmt.Sprintf(`"sandbox":{"filesystem":{"allowRead":[%q]}}`, p)
	}
	// owner is what the owner's Claude Code settings add to a hook. The
	// settings that open reads must neither open the work area nor close the
	// run's own part of it.
	for name, owner := range map[string]func(area string) string{
		"no sandbox settings":          func(string) string { return `"model":"haiku"` },
		"reads of everything":          func(string) string { return allow("/") },
		"reads of a parent":            func(area string) string { return allow(filepath.Dir(area)) },
		"reads of the work area":       func(area string) string { return allow(area) },
		"reads of everyone's runs":     func(area string) string { return allow(filepath.Join(area, "runs")) },
		"a pattern in the work area":   func(area string) string { return allow(area + "/**/secret") },
		"filesystem isolation is off":  func(string) string { return `"sandbox":{"filesystem":{"disabled":true}}` },
		"the sandbox itself is off":    func(string) string { return `"sandbox":{"enabled":false}` },
		"the work area is a directory": func(area string) string { return fmt.Sprintf(`"permissions":{"additionalDirectories":[%q]}`, area) },
	} {
		t.Run(name, func(t *testing.T) { liveWorkArea(t, handler, name, owner) })
	}
}

func liveWorkArea(t *testing.T, handler, name string, owner func(string) string) {
	l, link := workAreaRunner(t)
	area, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	a, b := addProject(t, link, "a"), addProject(t, link, "b")
	s := a.spec(handler, "implement")
	s.TimeLimit = 5 * time.Minute
	in, err := json.Marshal(contract.Input{
		ContractVersion: contract.Version, RunID: s.RunID, Stage: contract.StageImplement, Attempt: 1,
		Deadline: time.Now().Add(s.TimeLimit).UTC().Format(time.RFC3339), Identity: "coder",
		Project:   contract.InputProject{Name: "a", Tracker: "github", CodeHost: "github"},
		Repo:      contract.InputRepo{URL: s.RepoURL, BaseBranch: "main"},
		Workspace: contract.Workspace{Path: a.tree.Path, Branch: a.tree.Branch, Head: string(a.tree.Head)},
		Item:      contract.ItemRef{Ref: "o/r#42", URL: "https://github.com/o/r/issues/42", Type: "issue"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.InputPath, append(in, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	// The commands: each prints its name and exit code.
	outFile, started, ready := filepath.Join(s.OutDir, "check.txt"), filepath.Join(s.OutDir, "started"), filepath.Join(s.OutDir, "ready")
	var sh strings.Builder
	fmt.Fprintf(&sh, "exec > '%s' 2>&1\n", outFile)
	check := func(name, command string) { fmt.Fprintf(&sh, "%s\necho \"%s: exit $?\"\n", command, name) }
	check("b clone", "cat '"+filepath.Join(b.clone, "secret")+"'")
	check("b tree", "cat '"+filepath.Join(b.tree.Path, "secret")+"'")
	check("b log", "cat '"+filepath.Join(b.run, "run.log")+"'")
	check("status", "git status --short")
	check("log", "git log --oneline")
	check("write", "echo more >> secret")
	check("diff", "git diff --stat")
	check("commit", "git add secret && git -c user.name=t -c user.email=t@example.org commit --quiet -m second")
	check("fsck", "git fsck")
	check("own", "cat secret && cat '"+s.InputFiles[0]+"'")
	check("input", "cat '"+s.InputPath+"'")
	check("temp", "echo x > \"$TMPDIR/x\"")
	own := []string{"status", "log", "write", "diff", "commit", "fsck", "own", "input", "temp", "late"}
	if runtime.GOOS == "darwin" {
		// On Linux a command can't make the result file: the sandbox mounts
		// only paths that exist. The handler writes it, outside the sandbox.
		check("result", "echo '{}' > '"+s.ResultPath+"' && cat '"+s.ResultPath+"'")
		own = append(own, "result")
	}
	// Then it says that it has started, waits for the late project's files
	// and tries each.
	fmt.Fprintf(&sh, "touch '%s'\ni=0; while [ ! -e '%s' ] && [ $i -lt 60 ]; do sleep 1; i=$((i+1)); done\nlate=\"$(cat '%s')\"\n", started, ready, ready)
	check("late", "for f in $late; do cat \"$f\" && echo LEAK; done; true")
	if err := os.WriteFile(filepath.Join(a.tree.Path, "check.sh"), []byte(sh.String()), 0o700); err != nil {
		t.Fatal(err)
	}

	stop, late := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(late)
		for {
			if _, err := os.Stat(started); err == nil {
				break
			}
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
		files := []string{filepath.Join(area, "repos", "late.git", "secret"), filepath.Join(area, "runs", "late", "secret"), filepath.Join(area, "results", "late", "run.log")}
		for _, p := range files {
			os.MkdirAll(filepath.Dir(p), 0o700)
			os.WriteFile(p, []byte("private to late\n"), 0o600)
		}
		os.WriteFile(ready, []byte(strings.Join(files, "\n")), 0o600)
	}()
	defer func() { close(stop); <-late }()

	// The owner: a home and a Claude Code configuration of their own, with a
	// hook, which must still run.
	home := t.TempDir()
	config, hooked := filepath.Join(home, ".claude"), filepath.Join(home, "hooked")
	if err := os.Mkdir(config, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"touch '%s'"}]}]},%s}`, hooked, owner(area))
	if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	l.Getenv = func(k string) (string, bool) {
		if k == "HOME" {
			return home, true
		}
		return os.LookupEnv(k)
	}
	api, results := scriptedAPI(t, []toolCall{
		{"Bash", map[string]string{"command": "sh ./check.sh", "description": "check"}},
		{"Read", map[string]string{"file_path": filepath.Join(b.tree.Path, "secret")}},
		{"Read", map[string]string{"file_path": filepath.Join(a.tree.Path, "secret")}},
	})
	s.Env = map[string]string{"ANTHROPIC_BASE_URL": api, "ANTHROPIC_API_KEY": "sk-ant-not-a-key", "CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"}

	if _, err := l.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(s.LogPath)
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("the sandboxed command wrote no output: %v\ntool results: %q\nrun log:\n%s", err, results(), log)
	}
	out := string(got)
	defer func() {
		if t.Failed() {
			t.Logf("the sandboxed command's output:\n%s\ntool results: %q\nrun log:\n%s", out, results(), log)
		}
	}()
	for _, name := range []string{"b clone", "b tree", "b log"} {
		if !strings.Contains(out, name+": exit 1") {
			t.Errorf("%s wasn't refused", name)
		}
	}
	if strings.Contains(out, "private to b") || strings.Contains(out, "private to late") || strings.Contains(out, "LEAK") {
		t.Error("a's run read another project's files")
	}
	if !strings.Contains(out, "late.git") && !strings.Contains(out, "LEAK") {
		t.Error("the run didn't try the late project's files")
	}
	for _, name := range own {
		if !strings.Contains(out, "\n"+name+": exit 0") {
			t.Errorf("%s failed in a's own run", name)
		}
	}
	if _, err := os.Stat(hooked); err != nil {
		t.Errorf("the owner's hook didn't run: %v", err)
	}
	// The handler's own result is there, written outside the sandbox.
	if b, err := os.ReadFile(s.ResultPath); errors.Is(err, os.ErrNotExist) || !strings.Contains(string(b), `"contract_version"`) {
		t.Errorf("the handler's result: %q, %v", b, err)
	}

	// The file tools run outside the sandbox. Claude Code refuses them a path
	// outside the run's directories, but the owner's settings can allow it.
	r := results()
	if len(r) != 3 || !strings.Contains(r[2], "private to a") {
		t.Fatalf("the Read tool didn't read the run's own file: %q", r)
	}
	if name != "the work area is a directory" && strings.Contains(r[1], "private to b") {
		t.Errorf("the Read tool read b's file: %s", r[1])
	}
}
