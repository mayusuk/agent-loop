// Package prompt builds the prompt a stage gives Claude Code
// (INTEGRATION-SPEC §12.4): the stage prompt, which is built in, a project
// override read from the base branch, or a --skill instruction, followed by
// the rules, the run facts and the draft format for the stage, which every
// prompt gets whatever its source (work plan D1).
package prompt

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"unicode"
	"unicode/utf8"

	"github.com/mayusuk/agent-loop/contract"
)

// MaxOverride is the largest prompt file accepted, in bytes (plan D5).
const MaxOverride = 64 << 10

// MaxProblems is the most problems a fix pass lists, and MaxProblemLen
// the most bytes of each; the rest is cut, so the prompt, which is one
// command-line argument, stays well under Linux's 128 KiB limit on one
// argument (work plan #428 D8).
const (
	MaxProblems   = 50
	MaxProblemLen = 512
)

// FixProblems is the problem list a fix pass shows: the first
// MaxProblems problems, each cut to MaxProblemLen bytes with "…", then
// "and K more problem(s)" when there are more (work plan #428 D8).
func FixProblems(problems []string) []string {
	n := min(len(problems), MaxProblems)
	out := make([]string, 0, n+1)
	for _, p := range problems[:n] {
		if len(p) > MaxProblemLen {
			cut := MaxProblemLen - len("…")
			for cut > 0 && !utf8.RuneStart(p[cut]) {
				cut--
			}
			p = p[:cut] + "…"
		}
		out = append(out, p)
	}
	if k := len(problems) - n; k > 0 {
		out = append(out, fmt.Sprintf("and %d more problem(s)", k))
	}
	return out
}

// OverrideDir is where a project keeps its prompt files (§12.4).
const OverrideDir = ".agent-loop/prompts"

// Separator separates the parts of a prompt.
const Separator = "\n\n---\n\n"

//go:embed builtin
var builtin embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"list": func(ids []string) string {
		if len(ids) == 0 {
			return "none"
		}
		return strings.Join(ids, ", ")
	},
	"deref": func(p *int) int { return *p },
	"json":  jsonList,
}).ParseFS(builtin, "builtin/*.tmpl"))

// jsonList is a command as one line of JSON, so its arguments can't be
// misread, with <, > and & left as they are.
func jsonList(args []string) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(args)
	return strings.TrimSpace(b.String()), err
}

// Source is where a prompt's stage part came from.
type Source string

// The prompt sources.
const (
	SourceBuiltin  Source = "builtin"
	SourceOverride Source = "override"
	SourceSkill    Source = "skill"
)

// Options are what Build needs.
type Options struct {
	// Input is the run's parsed input.
	Input contract.Input
	// InputPath is AGENT_LOOP_INPUT.
	InputPath string
	// DraftPath is where the agent writes its draft (plan D1).
	DraftPath string
	// Skill is the --skill name, or empty.
	Skill string
	// Dir is the git workspace; empty means Input.Workspace.Path.
	Dir string
	// InContainer is true in a docker run (AGENT_LOOP_SANDBOX), where the
	// agent may install tools (INTEGRATION-SPEC §3.6).
	InContainer bool
	// Logf logs to the run log; nil discards.
	Logf func(format string, a ...any)
	// Problems, when not empty, makes this a fix pass: a section that
	// lists them follows the stage prompt (real-mint plan D4, work plan
	// #428 D3).
	Problems []string
}

// Prompt is a built prompt.
type Prompt struct {
	Text   string
	Source Source
	// Path is the override's path on the base branch, for SourceOverride.
	Path string
}

// Stages lists the stages that have a built-in prompt.
var Stages = []contract.Stage{contract.StageImplement, contract.StageReview, contract.StageAddress, contract.StageMint}

// OverridePath is the stage's prompt file in a project repository.
func OverridePath(stage contract.Stage) string {
	return OverrideDir + "/" + string(stage) + ".md"
}

// Build builds the stage's prompt. Its errors are one-line reasons for a
// failed result (plan D5).
func Build(ctx context.Context, opts Options) (Prompt, error) {
	logf := opts.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	in := opts.Input
	stage := in.Stage
	if !hasBuiltin(stage) {
		return Prompt{}, fmt.Errorf("no prompt for stage %q", stage)
	}
	if in.Repo.BaseBranch == "" {
		return Prompt{}, errors.New("the input names no base branch")
	}
	if stage == contract.StageMint && in.Mint == nil {
		return Prompt{}, errors.New("the input has no mint object")
	}
	if err := CheckEnvironmentFix(in); err != nil {
		return Prompt{}, err
	}
	dir := opts.Dir
	if dir == "" {
		dir = in.Workspace.Path
	}
	ref := "origin/" + in.Repo.BaseBranch
	path := OverridePath(stage)

	var p Prompt
	var head string
	switch {
	case opts.Skill != "":
		if err := CheckSkill(opts.Skill); err != nil {
			return Prompt{}, err
		}
		// The file is not read, so one that isn't a regular file is
		// ignored like any other (plan D5).
		found, _, err := lookup(ctx, dir, ref, path)
		if errors.Is(err, errNotRegular) {
			err = nil
		}
		if err != nil {
			return Prompt{}, err
		}
		if found {
			logf("prompt: %s on %s is ignored: --skill %s wins", path, ref, opts.Skill)
		}
		head, err = render("skill.md.tmpl", struct {
			Skill string
			Stage contract.Stage
		}{opts.Skill, stage})
		if err != nil {
			return Prompt{}, err
		}
		p = Prompt{Source: SourceSkill}
		logf("prompt: skill %s", opts.Skill)
	default:
		text, found, err := readOverride(ctx, dir, ref, path)
		if err != nil {
			return Prompt{}, err
		}
		if found {
			head = text
			p = Prompt{Source: SourceOverride, Path: path}
			logf("prompt: %s from %s", path, ref)
		} else {
			data, err := builtin.ReadFile("builtin/" + string(stage) + ".md")
			if err != nil {
				return Prompt{}, fmt.Errorf("internal error: %v", err)
			}
			head = string(data)
			p = Prompt{Source: SourceBuiltin}
			logf("prompt: built-in %s prompt", stage)
		}
	}

	tail, err := Tail(opts)
	if err != nil {
		return Prompt{}, err
	}
	head = strings.TrimSpace(head)
	if len(opts.Problems) > 0 {
		fix, err := render("fix.md.tmpl", struct{ Problems []string }{FixProblems(opts.Problems)})
		if err != nil {
			return Prompt{}, err
		}
		head += Separator + strings.TrimSpace(fix)
		logf("prompt: fix pass for %d problem(s)", len(opts.Problems))
	}
	p.Text = head + Separator + tail
	return p, nil
}

// Tail is the part of every prompt that follows the stage prompt: the
// rules, whose commit rule depends on the stage, the run facts and the
// draft format (plan D1).
func Tail(opts Options) (string, error) {
	f := newFacts(opts)
	rules, err := render("rules.md.tmpl", f)
	if err != nil {
		return "", err
	}
	facts, err := render("facts.md.tmpl", f)
	if err != nil {
		return "", err
	}
	draft, err := render("draft-"+string(opts.Input.Stage)+".md.tmpl", f)
	if err != nil {
		return "", err
	}
	parts := []string{rules, facts, draft}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, Separator) + "\n", nil
}

type facts struct {
	Stage         contract.Stage
	InputPath     string
	RunID         string
	Attempt       int
	Deadline      string
	RepoURL       string
	BaseBranch    string
	WorkspacePath string
	Branch        string
	Head          string
	ItemRef       string
	ItemType      string
	ItemURL       string
	Change        *contract.ChangeRef
	Review        *contract.ReviewInput
	Address       *contract.AddressInput
	Mint          *contract.MintInput
	PlansDir      string
	DraftPath     string
	// Environment is set for implement, review and address when the input
	// has it. A review reports a tool the environment lacks and changes
	// nothing (#630 D5). InContainer is set only for implement and address,
	// and EnvironmentCheck and EnvironmentLog, the log's path, in an
	// environment fix (INTEGRATION-SPEC §3.6, §12.4).
	Environment      *contract.Environment
	EnvironmentCheck *contract.EnvironmentCheck
	EnvironmentLog   string
	InContainer      bool
}

func newFacts(opts Options) facts {
	in := opts.Input
	f := facts{
		Stage:         in.Stage,
		InputPath:     opts.InputPath,
		RunID:         in.RunID,
		Attempt:       in.Attempt,
		Deadline:      in.Deadline,
		RepoURL:       in.Repo.URL,
		BaseBranch:    in.Repo.BaseBranch,
		WorkspacePath: in.Workspace.Path,
		Branch:        in.Workspace.Branch,
		Head:          in.Workspace.Head,
		ItemRef:       in.Item.Ref,
		ItemType:      in.Item.Type,
		ItemURL:       in.Item.URL,
		Change:        in.Change,
		DraftPath:     opts.DraftPath,
	}
	if in.Stage == contract.StageReview {
		f.Review, f.Environment = in.Review, in.Environment
	}
	if in.Stage == contract.StageAddress {
		f.Address = in.Address
	}
	if in.Stage == contract.StageMint && in.Mint != nil {
		f.Mint = in.Mint
		f.PlansDir = in.Mint.PlansDir
	}
	if in.Stage == contract.StageImplement || in.Stage == contract.StageAddress {
		f.Environment, f.InContainer = in.Environment, opts.InContainer
		if EnvironmentFix(in) && in.EnvironmentCheck != nil {
			f.EnvironmentCheck = in.EnvironmentCheck
			f.EnvironmentLog = filepath.Join(filepath.Dir(opts.InputPath), in.EnvironmentCheck.Log)
		}
	}
	return f
}

// EnvironmentFix reports whether the run is in environment_failed mode
// (INTEGRATION-SPEC §3.6).
func EnvironmentFix(in contract.Input) bool {
	switch in.Stage {
	case contract.StageImplement:
		return in.Implement != nil && in.Implement.Mode == contract.ImplementEnvironmentFailed
	case contract.StageAddress:
		return in.Address != nil && in.Address.Mode == contract.ModeEnvironmentFailed
	}
	return false
}

// CheckEnvironmentFix checks that an environment_failed run has the fields
// its prompt needs. The log must be a plain file name beside input.json, so
// the prompt never points the agent anywhere else (INTEGRATION-SPEC §3.6).
// It can't hold a backtick or an unprintable character such as a newline
// either: the run facts give it between backticks, and the rest of such a
// name would read as part of the prompt.
func CheckEnvironmentFix(in contract.Input) error {
	if !EnvironmentFix(in) {
		return nil
	}
	if in.Environment == nil || in.EnvironmentCheck == nil {
		return errors.New("an environment_failed run needs environment and environment_check")
	}
	unprintable := func(r rune) bool { return !unicode.IsPrint(r) }
	if l := in.EnvironmentCheck.Log; l == "" || l == "." || l == ".." || strings.ContainsAny(l, "/\\`") || strings.ContainsFunc(l, unprintable) {
		return fmt.Errorf("environment_check.log %q is not a file name", l)
	}
	return nil
}

func render(name string, data any) (string, error) {
	var b strings.Builder
	if err := templates.ExecuteTemplate(&b, name, data); err != nil {
		return "", fmt.Errorf("internal error: prompt template %s: %v", name, err)
	}
	return b.String(), nil
}

func hasBuiltin(stage contract.Stage) bool {
	for _, s := range Stages {
		if s == stage {
			return true
		}
	}
	return false
}

var skillName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

// CheckSkill checks a --skill name (plan D6).
func CheckSkill(name string) error {
	if !skillName.MatchString(name) {
		return fmt.Errorf("invalid skill name %q", name)
	}
	return nil
}

// readOverride reads path from ref, the base branch (plan D5). found is
// false when the file isn't there.
func readOverride(ctx context.Context, dir, ref, path string) (text string, found bool, err error) {
	found, size, err := lookup(ctx, dir, ref, path)
	if err != nil || !found {
		return "", found, err
	}
	if size > MaxOverride {
		return "", true, fmt.Errorf("prompt file %s on %s is %d bytes, over the %d-byte limit", path, ref, size, MaxOverride)
	}
	data, err := git(ctx, dir, "cat-file", "blob", ref+":"+path)
	if err != nil {
		return "", true, fmt.Errorf("cannot read prompt file %s on %s: %v", path, ref, err)
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return "", true, fmt.Errorf("prompt file %s on %s is not UTF-8", path, ref)
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", true, fmt.Errorf("prompt file %s on %s is empty", path, ref)
	}
	return string(data), true, nil
}

// errNotRegular marks a prompt path on the base that is not a regular file.
var errNotRegular = errors.New("not a regular file")

// lookup finds path on ref with git ls-tree. A path that isn't a regular
// file is found, with an error that wraps errNotRegular (plan D3).
func lookup(ctx context.Context, dir, ref, path string) (found bool, size int64, err error) {
	if _, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		return false, 0, fmt.Errorf("cannot read the base branch %s: %v", ref, err)
	}
	out, err := git(ctx, dir, "ls-tree", "-l", "-z", ref, "--", path)
	if err != nil {
		return false, 0, fmt.Errorf("cannot look up prompt file %s on %s: %v", path, ref, err)
	}
	entry := strings.TrimSuffix(string(out), "\x00")
	if entry == "" {
		return false, 0, nil
	}
	// <mode> SP <type> SP <object> SP+ <size> TAB <path>
	meta, name, ok := strings.Cut(entry, "\t")
	fields := strings.Fields(meta)
	if !ok || name != path || len(fields) != 4 {
		return false, 0, fmt.Errorf("cannot look up prompt file %s on %s: unexpected git output %q", path, ref, entry)
	}
	if fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
		return true, 0, fmt.Errorf("prompt file %s on %s is %w (mode %s, %s)", path, ref, errNotRegular, fields[0], fields[1])
	}
	size, err = strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return true, 0, fmt.Errorf("cannot look up prompt file %s on %s: bad size %q", path, ref, fields[3])
	}
	return true, size, nil
}

func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.Join(strings.Fields(stderr.String()), " "); msg != "" {
			return nil, fmt.Errorf("git %s: %s", args[0], msg)
		}
		return nil, fmt.Errorf("git %s: %v", args[0], err)
	}
	return out, nil
}
