package githubtest

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// GitHub Actions as reruns see it: workflow runs, their jobs (which are
// check runs with the same ID) and POST /actions/jobs/{id}/rerun. Measured
// on mayusuk/Focus run 50887048197 and mayusuk/agent-loop run 50964145264
// (#581): a rerun makes a new attempt of the same workflow run and check
// suite, in which every job gets a new ID; the jobs that didn't run again
// keep their result.

// workflowRun is one workflow run. conclusion is empty while it runs.
type workflowRun struct {
	id         int64
	sha        string
	attempt    int
	conclusion string
	reruns     int
}

// AddNeverStartedJobs adds a finished workflow run on a commit in which each
// named job got no runner: cancelled, with no steps. conclusion is the
// run's: "failure" when no runner took the jobs, "cancelled" when a person
// or a concurrency group cancelled the run, and "" while another job runs.
// It returns the run's ID.
func (s *Server) AddNeverStartedJobs(sha, conclusion string, names ...string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tick()
	if s.workflowRuns == nil {
		s.workflowRuns = map[int64]*workflowRun{}
	}
	r := &workflowRun{id: s.id(), sha: sha, attempt: 1, conclusion: conclusion}
	s.workflowRuns[r.id] = r
	for _, n := range names {
		s.addJob(r, checkRun{name: n, status: "completed", conclusion: "cancelled"})
	}
	return r.id
}

func (s *Server) addJob(r *workflowRun, c checkRun) {
	c.id, c.run, c.attempt, c.app, c.startedAt = s.id(), r.id, r.attempt, "github-actions", s.now
	c.htmlURL = fmt.Sprintf("https://github.test/actions/runs/%d/job/%d", r.id, c.id)
	c.detailsURL = c.htmlURL
	s.checkRuns[r.sha] = append(s.checkRuns[r.sha], c)
}

// FinishRun ends a workflow run's current attempt: its queued jobs get a
// runner and end with the conclusion, or never start when it is empty.
func (s *Server) FinishRun(run int64, conclusion string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tick()
	r := s.workflowRuns[run]
	r.conclusion = conclusion
	if conclusion == "" {
		r.conclusion = "failure"
	}
	for i := range s.checkRuns[r.sha] {
		c := &s.checkRuns[r.sha][i]
		if c.run != run || c.status == "completed" {
			continue
		}
		c.status, c.conclusion, c.steps = "completed", "cancelled", 0
		if conclusion != "" {
			c.conclusion, c.steps = conclusion, 9
		}
	}
}

// RerunsOf is how many reruns the workflow run got.
func (s *Server) RerunsOf(run int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workflowRuns[run].reruns
}

// SetRerunFault makes the next rerun fail with the HTTP status after taking
// effect, when applied, or instead of it.
func (s *Server) SetRerunFault(status int, applied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rerunFault, s.rerunFaultApplied = status, applied
}

func (s *Server) job(id string) *checkRun {
	n, _ := strconv.ParseInt(id, 10, 64)
	for _, runs := range s.checkRuns {
		for i := range runs {
			if runs[i].id == n && runs[i].run != 0 {
				return &runs[i]
			}
		}
	}
	return nil
}

// actionsAllowed reports whether the caller's app is installed with at least
// the level on actions.
func (s *Server) actionsAllowed(u *User, write bool) bool {
	p, ok := s.installPerms(u)
	return !ok || p["actions"] == "write" || !write && p["actions"] == "read"
}

func (s *Server) getJob(u *User, m []string, _ url.Values, _ map[string]any) response {
	if !s.actionsAllowed(u, false) {
		return errorResponse(http.StatusForbidden, "Resource not accessible by integration")
	}
	c := s.job(m[1])
	if c == nil {
		return errorResponse(http.StatusNotFound, "Not Found")
	}
	return response{body: map[string]any{"id": c.id, "run_id": c.run, "run_attempt": c.attempt, "status": c.status, "head_sha": s.workflowRuns[c.run].sha}}
}

func (s *Server) getRun(u *User, m []string, _ url.Values, _ map[string]any) response {
	if !s.actionsAllowed(u, false) {
		return errorResponse(http.StatusForbidden, "Resource not accessible by integration")
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	r := s.workflowRuns[n]
	if r == nil {
		return errorResponse(http.StatusNotFound, "Not Found")
	}
	return response{body: map[string]any{"id": r.id, "run_attempt": r.attempt, "status": r.status()}}
}

func (r *workflowRun) status() string {
	if r.conclusion == "" {
		return "in_progress"
	}
	return "completed"
}

func (s *Server) rerunJob(u *User, m []string, _ url.Values, _ map[string]any) response {
	if !s.actionsAllowed(u, true) {
		return errorResponse(http.StatusForbidden, "Resource not accessible by integration")
	}
	c := s.job(m[1])
	if c == nil {
		return errorResponse(http.StatusNotFound, "Not Found")
	}
	r := s.workflowRuns[c.run]
	if r.conclusion == "" {
		return errorResponse(http.StatusForbidden, "The workflow run containing this job is already running")
	}
	fault := s.rerunFault
	s.rerunFault = 0
	if fault != 0 && !s.rerunFaultApplied {
		return errorResponse(fault, "fault")
	}
	name := c.name
	var last []checkRun
	for _, j := range s.checkRuns[r.sha] {
		if j.run == r.id && j.attempt == r.attempt {
			last = append(last, j)
		}
	}
	r.attempt++
	r.reruns++
	r.conclusion = ""
	for _, j := range last {
		if j.name == name {
			j.status, j.conclusion, j.steps = "queued", "", 0
		}
		s.addJob(r, j)
	}
	if fault != 0 {
		return errorResponse(fault, "fault")
	}
	return response{status: http.StatusCreated, body: map[string]any{}}
}

func (s *Server) gqlJobStart(vars map[string]any) response {
	id, _ := vars["id"].(string)
	if s.jobStartRefused {
		return gqlError("FORBIDDEN", "Resource not accessible by integration")
	}
	n, _ := strconv.ParseInt(strings.TrimPrefix(id, "CR_"), 10, 64)
	for _, runs := range s.checkRuns {
		for _, c := range runs {
			if c.id != n {
				continue
			}
			suite := map[string]any{"status": "COMPLETED", "conclusion": strings.ToUpper(c.conclusion)}
			if r := s.workflowRuns[c.run]; r != nil {
				suite = map[string]any{"status": strings.ToUpper(r.status()), "conclusion": nilIfEmpty(strings.ToUpper(r.conclusion))}
			}
			return gqlData(map[string]any{"node": map[string]any{"steps": map[string]any{"totalCount": c.steps}, "checkSuite": suite}})
		}
	}
	return gqlError("NOT_FOUND", "Could not resolve to a node with the global id of '"+id+"'")
}

// RefuseJobStart makes GitHub refuse to say whether a job started.
func (s *Server) RefuseJobStart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobStartRefused = true
}
