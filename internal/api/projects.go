package api

import (
	"maps"
	"slices"
	"sync"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// Project is what the server holds of one registered project (PRODUCT-SPEC
// FR-15). A Project in the set is never changed in place, only replaced.
type Project struct {
	// Config is the config the server last sent the project's workflow, at
	// start or by a reload. A reload's server changes are counted from it
	// (work plan #525 D4), and its stage capabilities are the project's
	// current set for the capable-host wait (FR-14 AC2). For a project that
	// isn't loaded it was never sent: it is what its profile says, for that
	// wait alone, and empty when the profile couldn't be read. A run is then
	// judged by its recorded set only (work plan #667 D1).
	Config workflows.ProjectConfig
	// WorkerSettings are the worker settings, by key, of the profile the
	// server loaded the project with. A reload's worker changes are counted
	// from them (TECHNICAL-SPEC §11), so a reload keeps them.
	WorkerSettings map[string]string
	// NotLoaded is why the server couldn't load the project, on one line,
	// and empty for a loaded one. The server skips such a project: it
	// neither starts, signals nor stops its workflow, which may still run
	// (FR-15 AC5, TECHNICAL-SPEC §11 "Server start").
	NotLoaded string
}

// projectSet is the server's registered projects by name. The set can
// change while the server serves, so every read and write holds mu, for no
// longer than the map access: the board never waits on a reload's
// validation (#525 review R1). The zero value is an empty set.
type projectSet struct {
	mu sync.RWMutex
	m  map[string]Project
}

func (ps *projectSet) get(name string) (Project, bool) {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	p, ok := ps.m[name]
	return p, ok
}

// all is a copy of the set, for a call that must see one state of it.
func (ps *projectSet) all() map[string]Project {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return maps.Clone(ps.m)
}

// names are the registered projects, sorted.
func (ps *projectSet) names() []string {
	return slices.Sorted(maps.Keys(ps.all()))
}

// SetProject registers the project name, or replaces what the server holds
// of it. It is safe while the Service serves.
func (s *Service) SetProject(name string, p Project) {
	s.projects.mu.Lock()
	defer s.projects.mu.Unlock()
	if s.projects.m == nil {
		s.projects.m = map[string]Project{}
	}
	s.projects.m[name] = p
}

// RemoveProject drops the project name, if it is registered. It is safe
// while the Service serves, and stops no workflow. A reload of the project
// that is still going would put it back, so a caller holds reloading.
func (s *Service) RemoveProject(name string) {
	s.projects.mu.Lock()
	defer s.projects.mu.Unlock()
	delete(s.projects.m, name)
}

// runCaps are the capabilities the board judges a queued run's wait
// against: those recorded with the run, from its item's own settings, or
// the project's current set for a run recorded without them, by a build
// before 0.5.0 (TECHNICAL-SPEC §6.4, work plan #525 D9). A set that no stage
// has any more needs docker too when a stage uses it (work plan #640 D10).
// A stage with no capabilities needs the default, agent.
func (p Project) runCaps(st contract.Stage, caps []string, recorded bool) []string {
	if recorded {
		return workflows.RunNeeds(p.Config.Item.StageCaps, caps)
	}
	return p.Config.Item.StageCaps[st]
}
