package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// runCheckEnvironment is `agent-loop project check-environment [<dir>]`
// (TECHNICAL-SPEC §11, product spec D53). It checks the base rule for the
// repository in dir from its files alone: no deployment config, secrets,
// network or Docker, so a project can run it in its own CI.
func runCheckEnvironment(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 || len(args) == 1 && strings.HasPrefix(args[0], "-") {
		return usageErr(stderr, "project check-environment [<dir>]")
	}
	dir := "."
	if len(args) == 1 {
		dir = args[0]
	}
	report := func(code, location, message string) {
		fmt.Fprintf(stdout, "%-7s %s: %s: %s\n", ports.SeverityError, code, location, message)
	}
	noEnvironment := func() {
		report(profile.CodeEnvironmentMissing, "environment", "the profile has no [environment], so there is no Dockerfile to check")
	}
	p, err := profile.LoadProfile(filepath.Join(dir, profile.ProfileFileName), nil)
	if err != nil {
		var pe *profile.Error
		if !errors.As(err, &pe) {
			report("profile", profile.ProfileFileName, err.Error())
			return 1
		}
		missing := false
		for _, q := range pe.Problems {
			switch {
			case q.Code == profile.CodeEnvironmentMissing:
				missing = true
			case q.Key == "":
				report("profile", q.File, q.Message)
			default:
				report("profile", q.File+": "+q.Key, q.Message)
			}
		}
		if missing {
			noEnvironment()
		}
		return 1
	}
	if !p.Environment.Set() {
		noEnvironment()
		return 1
	}
	base, probs := p.Environment.CheckTree(dir)
	for _, q := range probs {
		loc := q.Key
		if q.Code == profile.CodeEnvironmentBase {
			loc = fmt.Sprintf("%s:%d", p.Environment.Dockerfile, q.Line)
		}
		report(q.Code, loc, q.Message)
	}
	if len(probs) > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "%s: extends %s\n", p.Environment.Dockerfile, base)
	return 0
}
