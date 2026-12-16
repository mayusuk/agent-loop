package releasegate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// StatusContext is the commit status the gate posts and release.yml requires.
const StatusContext = "release-gate"

// GateCommand is what a release manager runs to earn the status.
const GateCommand = "release-gate run && release-gate status --post"

// CommitStatus is one commit status as the API returns it.
type CommitStatus struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	Description string `json:"description"`
	Creator     struct {
		Login string `json:"login"`
	} `json:"creator"`
}

// Statuses lists a commit's statuses, newest first. ref is a commit SHA.
func (r *Repo) Statuses(ctx context.Context, ref string) ([]CommitStatus, error) {
	var out []CommitStatus
	err := r.list(ctx, "/commits/"+escapePath(ref)+"/statuses", func(raw json.RawMessage) error {
		var s CommitStatus
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		out = append(out, s)
		return nil
	})
	return out, err
}

// PostStatus creates a commit status as the token's account.
func (r *Repo) PostStatus(ctx context.Context, sha, state, description string) error {
	return r.call(ctx, http.MethodPost, "/statuses/"+sha, map[string]string{
		"state": state, "context": StatusContext, "description": description,
	}, nil)
}

// PatchTag reports whether tag is vX.Y.Z with Z > 0 (release-gate plan D5).
func PatchTag(tag string) bool {
	m := tagRE.FindStringSubmatch(tag)
	return m != nil && strings.TrimLeft(m[3], "0") != ""
}

var tagRE = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)

// ValidTag reports whether tag is vX.Y.Z.
func ValidTag(tag string) bool { return tagRE.MatchString(tag) }

var waiverRE = regexp.MustCompile(`^release-gate-waived:[ \t]*(.*)$`)

// Waiver returns the reason of the "release-gate-waived: <reason>" line in
// the "## <version>" section of a changelog. found is true when the line
// exists; a blank reason is returned as "" and does not count as a waiver.
// The section is found as scripts/release-notes.sh section() finds it (the
// two must agree, since the notes show the waiver): a "## " line inside a
// CommonMark ``` or ~~~ fence is not a heading (#141 D6, #150 D1). The first
// waiver line in the section counts, fenced or not, as in the notes.
func Waiver(changelog, version string) (reason string, found bool) {
	var (
		in    bool
		fence byte
		flen  int
	)
	for _, l := range strings.Split(changelog, "\n") {
		if fence == 0 && l == "## "+version {
			in = true
			continue
		}
		if in && fence == 0 && strings.HasPrefix(l, "## ") {
			break
		}
		ind := 0
		for ind < 4 && ind < len(l) && l[ind] == ' ' {
			ind++
		}
		if ind < 4 && ind < len(l) && (l[ind] == '`' || l[ind] == '~') {
			c := l[ind]
			n := 0
			for ind+n < len(l) && l[ind+n] == c {
				n++
			}
			if n >= 3 {
				rest := l[ind+n:]
				if fence == 0 {
					if c == '~' || !strings.Contains(rest, "`") {
						fence, flen = c, n
					}
				} else if c == fence && n >= flen && strings.Trim(rest, " \t") == "" {
					fence = 0
				}
			}
		}
		if in {
			if m := waiverRE.FindStringSubmatch(l); m != nil {
				return strings.TrimSpace(m[1]), true
			}
		}
	}
	return "", false
}

// CheckTag is `status --check`: nil when tag may be released. The order is
// the patch rule, then the CHANGELOG waiver (enough on its own, with no API
// call and no owner; TECHNICAL-SPEC §15), then the status. sha is the commit
// being built ($GITHUB_SHA); the status is read for it, and the check fails
// when the tag now points elsewhere (tagCommit resolves the tag).
// changelog is the text of CHANGELOG.md.
func CheckTag(ctx context.Context, r *Repo, owner, tag, sha string, tagCommit func(string) (string, error), changelog string) error {
	if !ValidTag(tag) {
		return fmt.Errorf("release gate: %q is not a tag of the form vX.Y.Z", tag)
	}
	if PatchTag(tag) {
		return nil
	}
	reason, found := Waiver(changelog, strings.TrimPrefix(tag, "v"))
	if found && reason != "" {
		return nil
	}
	if owner == "" {
		return errors.New("release gate: AGENT_LOOP_GATE_OWNER (the owner account) is not set")
	}
	if sha == "" {
		return errors.New("release gate: no commit to check: $GITHUB_SHA is not set")
	}
	tc, err := tagCommit(tag)
	if err != nil {
		return fmt.Errorf("release gate: resolving %s: %w", tag, err)
	}
	if tc != sha {
		return fmt.Errorf("release gate: %s points at %s, not the commit being built, %s: the tag moved", tag, tc, sha)
	}
	sts, err := r.Statuses(ctx, sha)
	if err != nil {
		return fmt.Errorf("release gate: reading the statuses of %s: %w", sha, err)
	}
	// The newest release-gate status the owner created decides; anyone
	// else's is ignored (release-gate plan D11).
	state, desc := "", ""
	for _, s := range sts {
		if s.Context == StatusContext && strings.EqualFold(s.Creator.Login, owner) {
			state, desc = s.State, s.Description
			break
		}
	}
	kind, _ := ReleaseKind(tag)
	need := TiersFor(kind)
	gateCmd := GateCommand
	if kind == ReleaseMajor {
		gateCmd = strings.Replace(GateCommand, "run", "run --release major", 1)
	}
	why := "has no " + StatusContext + " status created by " + owner
	if state == "success" {
		// The description must list every tier the tag needs (#392).
		have, ok := TiersInDescription(desc)
		var missing []string
		for _, n := range need {
			if !ok || !slices.Contains(have, n) {
				missing = append(missing, strconv.Itoa(n))
			}
		}
		if len(missing) == 0 {
			return nil
		}
		why = fmt.Sprintf("is a %s release, which needs tiers %s, but the %s status from %s (%q) lacks tier %s", kind, JoinTiers(need), StatusContext, owner, desc, strings.Join(missing, ", "))
	} else if state != "" {
		why = "has " + StatusContext + " = " + state + " from " + owner
	}
	if found {
		why += ", and its release-gate-waived line gives no reason"
	}
	return fmt.Errorf("release gate: %s %s. Run `%s` on this commit as %s, or add a line `release-gate-waived: <reason>` to the %s section of CHANGELOG.md",
		tag, why, gateCmd, owner, strings.TrimPrefix(tag, "v"))
}

var descTiersRE = regexp.MustCompile(`^tiers ([0-9]+(?:-[0-9]+)?(?:,[0-9]+(?:-[0-9]+)?)*) passed;`)

// TiersInDescription reads the tiers a release-gate status description
// lists: "tiers 0,1,2,4 passed; ..." and the older "tiers 0-4 passed; ...".
// ok is false when the description lists none.
func TiersInDescription(desc string) (tiers []int, ok bool) {
	m := descTiersRE.FindStringSubmatch(desc)
	if m == nil {
		return nil, false
	}
	for _, part := range strings.Split(m[1], ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			return nil, false
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a || b-a > 10 {
				return nil, false
			}
		}
		for n := a; n <= b; n++ {
			if !slices.Contains(tiers, n) {
				tiers = append(tiers, n)
			}
		}
	}
	return tiers, true
}

// JoinTiers writes tiers as "0,1,2,4".
func JoinTiers(tiers []int) string {
	s := make([]string, len(tiers))
	for i, n := range tiers {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ",")
}

// PostableDescription checks a result is fit to post and returns the status
// description. head is the commit now checked out; report is the report's text.
func PostableDescription(res Result, head string, report []byte) (string, error) {
	switch {
	case res.Dirty:
		return "", errors.New("the run was on a work tree with uncommitted changes")
	case res.Commit == "" || head == "" || res.Commit != head:
		return "", fmt.Errorf("the result is for commit %q, not HEAD %q", res.Commit, head)
	case !res.Complete:
		return "", fmt.Errorf("the run was partial: every tier the %s release needs (%s) must run", orMajor(res.Release), JoinTiers(TiersFor(res.Release)))
	case !res.Passed:
		return "", errors.New("the run did not pass: " + res.FirstFailure)
	}
	var passed []int
	for _, t := range res.Tiers {
		if t.Status != Pass {
			return "", fmt.Errorf("tier %d did not pass", t.N)
		}
		if !slices.Contains(passed, t.N) {
			passed = append(passed, t.N)
		}
	}
	for _, n := range TiersFor(res.Release) {
		if !slices.Contains(passed, n) {
			return "", fmt.Errorf("tier %d did not run", n)
		}
	}
	slices.Sort(passed)
	sum := sha256.Sum256(report)
	return fmt.Sprintf("tiers %s passed; report sha256:%s", JoinTiers(passed), hex.EncodeToString(sum[:])), nil
}

func orMajor(kind string) string {
	if kind == "" {
		return ReleaseMajor
	}
	return kind
}

// ReadResult reads release-gate-result.json and the report beside it.
func ReadResult(resultPath, reportPath string) (Result, []byte, error) {
	var res Result
	b, err := os.ReadFile(resultPath)
	if err != nil {
		return res, nil, err
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return res, nil, fmt.Errorf("%s: %w", resultPath, err)
	}
	rep, err := os.ReadFile(reportPath)
	return res, rep, err
}
