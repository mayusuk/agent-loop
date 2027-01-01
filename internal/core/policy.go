package core

import (
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// Policy is the profile's limits as the core uses them (TECHNICAL-SPEC §4).
// The workflow fills it from profile.Policy, which core can't import. A zero
// value uses the TECHNICAL-SPEC §13 and FR-16 AC1 defaults (work plan D2).
type Policy struct {
	MaxRounds         int
	ResumeRounds      int
	BlockingThreshold int
	// AddressThreshold is address_threshold: unresolved findings at or
	// above it go to the coder while round allowance is left (product spec
	// FR-6 AC2, D50). Zero is DefaultAddressThreshold.
	AddressThreshold int `json:",omitempty"`
	MaxBaseUpdates   int
	// MaxGateFixes is max_gate_fixes: the gate fixes an item gets between
	// owner resumes (product spec FR-6 AC11).
	MaxGateFixes int `json:",omitempty"`
	// MaxGateReruns is max_gate_reruns: how often the loop runs one gate's
	// never-started job again on one head between owner resumes
	// (TECHNICAL-SPEC §8.4 rule 4a).
	MaxGateReruns int `json:",omitempty"`
	// NoGateFixes: the address stage declares contract 1.0, so a failed
	// gate escalates instead of starting a gate fix (INTEGRATION-SPEC §2,
	// plan #481 D3).
	NoGateFixes bool `json:",omitempty"`
	// Environment: the project has a container environment, and
	// MaxEnvironmentFixes is its environment.max_fixes (product spec FR-3
	// AC4, AC6, TECHNICAL-SPEC §8.5). With an environment a review also
	// needs the trust check (§8.3). EnvironmentFixStages are the coder stages
	// whose contract has environment fixes (1.2 or later).
	Environment          bool             `json:",omitempty"`
	MaxEnvironmentFixes  int              `json:",omitempty"`
	EnvironmentFixStages []contract.Stage `json:",omitempty"`
	// Stages holds each stage's limits, keyed by stage (implement, review,
	// address, merge, mint, materialise; work plan #155 D9).
	Stages map[contract.Stage]StageLimits
	// ProviderWait is limits.provider_wait, the most time one claim (or
	// mint) waits on provider limits; zero is DefaultProviderWait (FR-16,
	// v0.2 plan D13).
	ProviderWait time.Duration `json:",omitempty"`
	// NoGateCheck starts reviews without checking the gates first. Only
	// an item workflow that started before the checking state sets it, so
	// its recorded history replays (work plan #485 D8); every other item
	// checks (TECHNICAL-SPEC §8.4).
	NoGateCheck bool `json:",omitempty"`
	// NoPushCheck leaves a coder's commit that has no held result without its
	// environment check. Only an item workflow that started before that rule
	// sets it, so its recorded history replays (TECHNICAL-SPEC §8.5, work
	// plan #640 D6).
	NoPushCheck bool `json:",omitempty"`
	// OldFixCount counts a gate or environment fix that a limit stops as
	// before #688. Only a decision that an item's history already holds sets
	// it, so the history replays (TECHNICAL-SPEC §8.4 "The record", §8.5
	// "Counting", work plan #688 D1).
	OldFixCount bool `json:",omitempty"`
}

// StageLimits are a stage's time and attempt limits (FR-16 AC1).
type StageLimits struct {
	TimeLimit time.Duration
	Attempts  int
}

// The defaults (TECHNICAL-SPEC §13, FR-16 AC1).
const (
	DefaultMaxRounds           = 3
	DefaultResumeRounds        = 1
	DefaultBlockingThreshold   = 4
	DefaultAddressThreshold    = 1
	DefaultMaxBaseUpdates      = 3
	DefaultMaxGateFixes        = 2
	DefaultMaxGateReruns       = 2
	DefaultMaxEnvironmentFixes = 2
	DefaultTimeLimit           = 2 * time.Hour
	DefaultAttempts            = 2
)

func orDefault(v, d int) int {
	if v > 0 {
		return v
	}
	return d
}

func (p Policy) maxRounds() int    { return orDefault(p.MaxRounds, DefaultMaxRounds) }
func (p Policy) resumeRounds() int { return orDefault(p.ResumeRounds, DefaultResumeRounds) }
func (p Policy) blockingThreshold() int {
	return orDefault(p.BlockingThreshold, DefaultBlockingThreshold)
}
func (p Policy) addressThreshold() int {
	return orDefault(p.AddressThreshold, DefaultAddressThreshold)
}
func (p Policy) maxBaseUpdates() int { return orDefault(p.MaxBaseUpdates, DefaultMaxBaseUpdates) }
func (p Policy) maxGateFixes() int   { return orDefault(p.MaxGateFixes, DefaultMaxGateFixes) }
func (p Policy) maxGateReruns() int  { return orDefault(p.MaxGateReruns, DefaultMaxGateReruns) }

func (p Policy) maxEnvironmentFixes() int {
	return orDefault(p.MaxEnvironmentFixes, DefaultMaxEnvironmentFixes)
}

func (p Policy) limits(st contract.Stage) StageLimits {
	l := p.Stages[st]
	if l.TimeLimit <= 0 {
		l.TimeLimit = DefaultTimeLimit
	}
	if l.Attempts <= 0 {
		l.Attempts = DefaultAttempts
	}
	return l
}
