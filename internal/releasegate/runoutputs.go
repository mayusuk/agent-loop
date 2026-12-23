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

// runDirTimes returns the modification time of every directory in RunsDir, by
// name. Taken before a run starts, it tells keepRunOutputs which handler runs
// changed since then without comparing the file system's clock to the
// process's: Linux stamps files a few milliseconds behind, so a run written
// right after the start could look older than it (issue #571).
func (r *Runner) runDirTimes(name string) map[string]time.Time {
	if r.LogDir == "" || r.RunsDir == "" {
		return nil
	}
	entries, err := os.ReadDir(r.RunsDir)
	if err != nil {
		if !os.IsNotExist(err) {
			r.say("listing the handler runs before %s, so earlier ones may be kept too: %v", name, err)
		}
		return nil
	}
	times := map[string]time.Time{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			if !os.IsNotExist(err) {
				r.say("reading the handler run %s before %s, so it may be kept too: %v", e.Name(), name, err)
			}
			continue
		}
		times[e.Name()] = info.ModTime()
	}
	return times
}

// keepRunOutputs keeps, for every handler run of the project that changed
// since before (runDirTimes, taken before the run started) and did not end
// done (its result.json is missing, unreadable or says anything but done),
// its result.json and run.log in LogDir/<name>/runs/<run directory>, redacted
// and capped like the other kept logs (issue #404). The worker's results
// directory is outside the gate's run directory, and a failed run's reason is
// in no other log.
func (r *Runner) keepRunOutputs(name, project string, before map[string]time.Time) {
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
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() || !strings.Contains(e.Name(), mark) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			if !os.IsNotExist(err) {
				r.say("keeping the handler run %s: %v", e.Name(), err)
			}
			continue
		}
		if t, ok := before[e.Name()]; ok && t.Equal(info.ModTime()) {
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
				if !os.IsNotExist(err) {
					r.say("keeping %s of the handler run %s: %v", f, d, err)
				}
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
