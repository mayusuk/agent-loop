package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mayusuk/agent-loop/internal/releasegate"
)

// headCommit (a variable, so tests replace it) is the checked-out commit.
var headCommit = func(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output()
	return strings.TrimSpace(string(out)), err
}

// tagCommit (a variable, so tests replace it) is the commit a tag points at.
var tagCommit = func(tag string) (string, error) {
	out, err := exec.Command("git", "rev-parse", "--verify", "refs/tags/"+tag+"^{commit}").Output()
	return strings.TrimSpace(string(out)), err
}

// statusCmd is `release-gate status --post | --check <tag>` (release-gate
// plan T6, D2, D5, D11).
func statusCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		post      = fs.Bool("post", false, "post the release-gate status for HEAD, after a full passing run")
		check     = fs.String("check", "", "check that this tag may be released")
		api       = fs.String("api", envOr("AGENT_LOOP_GITHUB_API", "https://api.github.com"), "the GitHub API base")
		owner     = fs.String("owner", os.Getenv("AGENT_LOOP_GATE_OWNER"), "the owner account")
		repo      = fs.String("repo", os.Getenv("GITHUB_REPOSITORY"), "owner/name of the repository (default $GITHUB_REPOSITORY, else <owner>/agent-loop)")
		dir       = fs.String("dir", ".", "post only: where release-gate-result.json and release-gate-report.md are")
		sha       = fs.String("sha", os.Getenv("GITHUB_SHA"), "check only: the commit being built (default $GITHUB_SHA, else HEAD)")
		changelog = fs.String("changelog", "CHANGELOG.md", "check only: the changelog")
	)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *post == (*check != "") {
		fmt.Fprintln(stderr, "usage: release-gate status --post | --check <tag>")
		return 2
	}
	if *repo == "" {
		if *owner == "" {
			fmt.Fprintln(stderr, "release-gate: no repository: set --repo or GITHUB_REPOSITORY")
			return 2
		}
		*repo = *owner + "/agent-loop"
	}
	ctx := context.Background()
	if *check != "" {
		cl, err := os.ReadFile(*changelog)
		if err != nil {
			return report(stderr, err)
		}
		if *sha == "" {
			if *sha, err = headCommit(ctx); err != nil {
				return report(stderr, fmt.Errorf("reading HEAD: %w", err))
			}
		}
		r := &releasegate.Repo{API: *api, Full: *repo, Token: os.Getenv("GITHUB_TOKEN")}
		if err := releasegate.CheckTag(ctx, r, *owner, *check, *sha, tagCommit, string(cl)); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "release gate: %s may be released\n", *check)
		return 0
	}
	if *owner == "" {
		fmt.Fprintln(stderr, "release-gate: no owner: set --owner or AGENT_LOOP_GATE_OWNER")
		return 2
	}
	res, rep, err := releasegate.ReadResult(filepath.Join(*dir, "release-gate-result.json"), filepath.Join(*dir, "release-gate-report.md"))
	if err != nil {
		return report(stderr, err)
	}
	head, err := headCommit(ctx)
	if err != nil {
		return report(stderr, fmt.Errorf("reading HEAD: %w", err))
	}
	desc, err := releasegate.PostableDescription(res, head, rep)
	if err != nil {
		return report(stderr, fmt.Errorf("not posting the release-gate status: %w", err))
	}
	token, err := ownerToken(ctx)
	if err != nil {
		return report(stderr, err)
	}
	login, err := tokenAccount(ctx, *api, token)
	if err != nil {
		return report(stderr, err)
	}
	if !strings.EqualFold(login, *owner) {
		return report(stderr, fmt.Errorf("the token is %s's, not the owner %s's: the status must be posted by the owner", login, *owner))
	}
	r := &releasegate.Repo{API: *api, Full: *repo, Token: token}
	if err := r.PostStatus(ctx, head, "success", desc); err != nil {
		return report(stderr, err)
	}
	fmt.Fprintf(stdout, "posted %s = success on %s: %s\n", releasegate.StatusContext, head, desc)
	return 0
}
