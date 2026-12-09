package releasegate

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
)

// StatusContext is the commit status the gate posts and release.yml requires.
const StatusContext = "release-gate"

// GateCommand is what a release manager runs to earn the status.
const GateCommand = "release-gate run && release-gate status --post"

// CommitStatus is one commit status as the API returns it.
type CommitStatus struct {
	Context string `json:"context"`
	State   string `json:"state"`
	Creator struct {
		Login string `json:"login"`
	} `json:"creator"`
}

// Statuses lists a commit's statuses, newest first. ref may be a tag.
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
func Waiver(changelog, version string) (reason string, found bool) {
	in := false
	sc := bufio.NewScanner(strings.NewReader(changelog))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		l := strings.TrimRight(sc.Text(), " \t\r")
		if strings.HasPrefix(l, "## ") {
			in = l == "## "+version
			continue
		}
		if in {
			if m := waiverRE.FindStringSubmatch(l); m != nil {
				return strings.TrimSpace(m[1]), true
			}
		}
	}
	return "", false
}

// CheckTag is `status --check`: nil when tag may be released.
// changelog is the text of CHANGELOG.md.
func CheckTag(ctx context.Context, r *Repo, owner, tag, changelog string) error {
	if !ValidTag(tag) {
		return fmt.Errorf("release gate: %q is not a tag of the form vX.Y.Z", tag)
	}
	if PatchTag(tag) {
		return nil
	}
	if owner == "" {
		return errors.New("release gate: AGENT_LOOP_GATE_OWNER (the owner account) is not set")
	}
	sts, err := r.Statuses(ctx, tag)
	if err != nil {
		return fmt.Errorf("release gate: reading the statuses of %s: %w", tag, err)
	}
	// The newest release-gate status the owner created decides; anyone
	// else's is ignored (release-gate plan D11).
	state := ""
	for _, s := range sts {
		if s.Context == StatusContext && strings.EqualFold(s.Creator.Login, owner) {
			state = s.State
			break
		}
	}
	if state == "success" {
		return nil
	}
	reason, found := Waiver(changelog, strings.TrimPrefix(tag, "v"))
	if found && reason != "" {
		return nil
	}
	why := "has no " + StatusContext + " status created by " + owner
	if state != "" {
		why = "has " + StatusContext + " = " + state + " from " + owner
	}
	if found {
		why += ", and its release-gate-waived line gives no reason"
	}
	return fmt.Errorf("release gate: %s %s. Run `%s` on this commit as %s, or add a line `release-gate-waived: <reason>` to the %s section of CHANGELOG.md",
		tag, why, GateCommand, owner, strings.TrimPrefix(tag, "v"))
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
		return "", errors.New("the run was partial: every tier 0 to 4 must run")
	case !res.Passed:
		return "", errors.New("the run did not pass: " + res.FirstFailure)
	}
	have := map[int]bool{}
	for _, t := range res.Tiers {
		if t.Status != Pass {
			return "", fmt.Errorf("tier %d did not pass", t.N)
		}
		have[t.N] = true
	}
	for _, n := range RequiredTiers {
		if !have[n] {
			return "", fmt.Errorf("tier %d did not run", n)
		}
	}
	sum := sha256.Sum256(report)
	return fmt.Sprintf("tiers 0-4 passed; report sha256:%s", hex.EncodeToString(sum[:])), nil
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
