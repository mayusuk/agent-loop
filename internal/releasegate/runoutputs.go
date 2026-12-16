package releasegate

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// runDirName is how the worker names a run's directory: its run ID with
// every run of other characters made one "_" (internal/workflows runDir).
var runDirName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// keptRunFiles are the files kept from a handler run's directory.
var keptRunFiles = []string{"result.json", "run.log"}

// keepRunOutputs keeps, for every handler run of the project that changed
// since start and did not end done (its result.json is missing, unreadable or
// says anything but done), its result.json and run.log in
// LogDir/<name>/runs/<run directory>, redacted and capped like the other kept
// logs (issue #404). The worker's results directory is outside the gate's run
// directory, and a failed run's reason is in no other log.
func (r *Runner) keepRunOutputs(name, project string, start time.Time) {
	if r.LogDir == "" || r.RunsDir == "" || project == "" {
		return
	}
	entries, err := os.ReadDir(r.RunsDir)
	if err != nil {
		if !os.IsNotExist(err) {
			r.say("keeping the handler runs of %s: %v", name, err)
		}
		return
	}
	mark := "_" + runDirName.ReplaceAllString(project, "_") + "_"
	since := start.Truncate(time.Second) // a coarse file system clock
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() || !strings.Contains(e.Name(), mark) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().Before(since) {
			continue
		}
		if done(filepath.Join(r.RunsDir, e.Name(), "result.json")) {
			continue
		}
		dirs = append(dirs, e.Name())
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		dst := filepath.Join(r.LogDir, name, "runs", d)
		if err := os.MkdirAll(dst, 0o755); err != nil {
			r.say("keeping the handler run %s: %v", d, err)
			return
		}
		for _, f := range keptRunFiles {
			data, cut, err := readTail(filepath.Join(r.RunsDir, d, f), keptLogCap+tailMargin)
			if err != nil {
				continue
			}
			if err := os.WriteFile(filepath.Join(dst, f), []byte(redactTail(string(data), keptLogCap, cut, r.Scrub)), 0o644); err != nil {
				r.say("keeping %s of the handler run %s: %v", f, d, err)
				continue
			}
			r.logs = append(r.logs, path.Join(r.LogRel, name, "runs", d, f))
		}
	}
}

// done reports whether a result.json says the run ended done.
func done(resultPath string) bool {
	b, err := os.ReadFile(resultPath)
	if err != nil {
		return false
	}
	var res struct {
		Result string `json:"result"`
	}
	return json.Unmarshal(b, &res) == nil && res.Result == "done"
}
