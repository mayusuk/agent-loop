package releasegate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mayusuk/agent-loop/internal/profile"
)

// Tier 4's run of PRODUCT-SPEC §11.3 step 12 (TECHNICAL-SPEC §14 "Several
// projects", work plan #671): one server and one worker with the e2e project, to
// which the test adds the sandbox while a run is in progress.

// holdLimit is how long the held run waits at most, so a test that stopped
// leaves no run waiting.
const holdLimit = 15 * time.Minute

// holdScript is the first project's implement handler. A real implement run of a
// seed issue takes about as long as adding a project does, so it could end first
// (#671 D7). The script runs the handler as it is, and then doesn't exit until
// the file release is there, or limit has passed. Any other command, such as
// check-args, isn't held.
func holdScript(handler, release string, limit time.Duration) string {
	return fmt.Sprintf(`#!/bin/sh
[ "$1" = implement ] || exec %[1]s "$@"
%[1]s "$@"
code=$?
n=0
while [ ! -e %[2]s ] && [ $n -lt %[3]d ]; do
  sleep 1
  n=$((n + 1))
done
exit $code
`, shellQuote(handler), shellQuote(release), int(limit/time.Second))
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// holdImplement puts holdScript on the profile's implement stage, in a directory
// of its own under dir. It returns the file that releases the run.
func holdImplement(prof map[string]any, dir string) (string, error) {
	stages, _ := prof["stages"].(map[string]any)
	st, _ := stages[profile.StageImplement].(map[string]any)
	cmd, _ := st["command"].([]string)
	if len(cmd) != 2 {
		return "", fmt.Errorf("the implement stage runs %v, not agent-loop-claude", st["command"])
	}
	held := filepath.Join(dir, "held")
	if err := os.MkdirAll(held, 0o755); err != nil {
		return "", err
	}
	// The name of the real one, which the runner knows as a handler that wraps
	// its agent in the sandbox.
	script, release := filepath.Join(held, "agent-loop-claude"), filepath.Join(held, "release")
	if err := os.WriteFile(script, []byte(holdScript(cmd[0], release, holdLimit)), 0o755); err != nil {
		return "", err
	}
	st["command"] = []string{script, cmd[1]}
	return release, nil
}

// ProjectsRun is what the step's test saw.
type ProjectsRun struct {
	// First is the project that runs from the start, Item its item, and Run the
	// run of it that was in progress when the second project was added.
	First     string `json:"first"`
	Item      string `json:"item"`
	Run       string `json:"run"`
	RunResult string `json:"run_result"`
	Merged    bool   `json:"merged"`
	Rounds    int    `json:"rounds"`
	// Second is the project that was added and paused, and SecondItem its ready
	// item, which nothing may touch.
	Second     string    `json:"second"`
	SecondItem string    `json:"second_item"`
	Added      time.Time `json:"added"`
	Paused     time.Time `json:"paused"`
	Ended      time.Time `json:"ended"`
	// Processes are the server and the worker.
	Processes []ProcessSeen `json:"processes"`
}

// ProcessSeen is a process as it was before the second project was added and
// after the first one's item merged. A process that was replaced has another ID
// or another start time.
type ProcessSeen struct {
	Name         string `json:"name"`
	PID          int    `json:"pid"`
	Started      string `json:"started"`
	PIDAfter     int    `json:"pid_after"`
	StartedAfter string `json:"started_after"`
}

// Same reports whether it was one running process all the time.
func (p ProcessSeen) Same() bool {
	return p.PID > 0 && p.Started != "" && p.PID == p.PIDAfter && p.Started == p.StartedAfter
}

// Problems are what the record says against the step, whatever the test's result:
// the gate passes the step only on a record that shows it.
func (p ProjectsRun) Problems() []string {
	var out []string
	if p.First == "" || p.Second == "" || p.First == p.Second {
		out = append(out, fmt.Sprintf("the projects are %q and %q, not two", p.First, p.Second))
	}
	if !p.Merged {
		out = append(out, "the first project's item didn't merge")
	}
	if p.Run == "" || p.RunResult != "done" {
		out = append(out, fmt.Sprintf("the run in progress %q ended %q, not done", p.Run, p.RunResult))
	}
	if p.Added.IsZero() || p.Paused.Before(p.Added) || p.Ended.Before(p.Paused) {
		out = append(out, "the second project wasn't added, paused and still paused at the end, in that order")
	}
	seen := map[string]bool{}
	for _, x := range p.Processes {
		seen[x.Name] = true
		if !x.Same() {
			out = append(out, fmt.Sprintf("the %s restarted: process %d started %q, then process %d started %q", x.Name, x.PID, x.Started, x.PIDAfter, x.StartedAfter))
		}
	}
	for _, name := range []string{"server", "worker"} {
		if !seen[name] {
			out = append(out, "the "+name+"'s process isn't in the record")
		}
	}
	return out
}

// readProjects reads the record that the step's test wrote, scrubbed. A missing
// record is an error, as is one that doesn't show the step.
func (r *Runner) readProjects(path string) (*ProjectsRun, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the record of step 12: %w", err)
	}
	var p ProjectsRun
	if err := json.Unmarshal([]byte(Redact(string(data), r.Scrub)), &p); err != nil {
		return nil, fmt.Errorf("the record of step 12 is not JSON: %w", err)
	}
	if bad := p.Problems(); len(bad) > 0 {
		return &p, errors.New("the record of step 12: " + strings.Join(bad, "; "))
	}
	return &p, nil
}

// projectsTitle heads a record in the report.
const projectsTitle = "Several projects, 11.3 step 12"

// report renders the record as a section of the tier's report, under heading.
func (p ProjectsRun) report(heading string) string {
	var b strings.Builder
	at := func(t time.Time) string {
		if t.IsZero() {
			return "never"
		}
		return "at " + t.UTC().Format(time.RFC3339)
	}
	fmt.Fprintf(&b, "\n%s\n\n", heading)
	fmt.Fprintf(&b, "- `%s` was added %s, while run `%s` of `%s` was in progress. That run ended %s.\n", p.Second, at(p.Added), p.Run, p.First, orNone(p.RunResult))
	fmt.Fprintf(&b, "- `%s` was paused %s, and its ready item is #%s. The step checked both %s, as the first project's item had merged.\n", p.Second, at(p.Paused), orNone(p.SecondItem), at(p.Ended))
	merged := "didn't merge"
	if p.Merged {
		merged = fmt.Sprintf("merged after %d review rounds", p.Rounds)
	}
	fmt.Fprintf(&b, "- Item #%s of `%s` %s.\n", orNone(p.Item), p.First, merged)
	b.WriteString("\n| Process | Before the second project was added | After the merge | Restarted |\n|---|---|---|---|\n")
	for _, x := range p.Processes {
		restarted := "no"
		if !x.Same() {
			restarted = "YES"
			if x.StartedAfter == "" {
				restarted = "not known"
			}
		}
		fmt.Fprintf(&b, "| %s | %d, started %s | %d, started %s | %s |\n", x.Name, x.PID, orNone(x.Started), x.PIDAfter, orNone(x.StartedAfter), restarted)
	}
	return strings.ReplaceAll(b.String(), "`none`", "none")
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return strings.ReplaceAll(s, "\n", " ")
}

// writeSecond writes the second project's profile: the sandbox's, with the same
// stages as the first project's. The deployment config doesn't register it, since
// the test adds it. It returns the directory that holds it.
func (r *Runner) writeSecond(dir string) (string, error) {
	prof, err := readGateProfile(r.Base)
	if err != nil {
		return "", err
	}
	setSharedIdentities(prof)
	if err := r.claudeProfile(prof, DeliveryLocal); err != nil {
		return "", err
	}
	second := filepath.Join(dir, "second")
	if err := os.MkdirAll(second, 0o755); err != nil {
		return "", err
	}
	return second, writeProfile(filepath.Join(second, profile.ProfileFileName), prof)
}
