// Command agent-loop-claude is agent-loop's starter handler program
// (INTEGRATION-SPEC §12.4, PRODUCT-SPEC D38). It has one subcommand per
// stage, and version.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/handlers/internal/prompt"
	"github.com/mayusuk/agent-loop/handlers/internal/run"
	"github.com/mayusuk/agent-loop/handlers/internal/stage"
)

// Release is this release of agent-loop-claude, without a leading "v"; its
// git tag is "v" + Release (work plan #11 D1). CHANGELOG.md and README.md
// name the same release.
const Release = "0.4.0"

// version is what `version` reports: Release, unless a build overrides it
// with -ldflags "-X main.version=...".
var version = Release

// ExitUsage is the exit code for a command line this program doesn't
// understand outside a stage run (no subcommand, an unknown one, or a bad
// version flag).
const ExitUsage = 2

// ExitNoSetup is the exit code of `init` and `init --check`: this release
// has no repository setup, and agent-loop init reads 64 as "no setup"
// (INTEGRATION-SPEC §3.5, agent-loop work plan #167 D7).
const ExitNoSetup = 64

const usage = `usage: agent-loop-claude <command>

Stage commands (run by the agent-loop worker, INTEGRATION-SPEC §3):
  implement   implement a work item
  review      review a change
  address     address review findings, or update a change with its base
  mint        propose the next plan

Other commands:
  version [--json]             print the release and the supported contract versions
  init [--check]               repository setup for agent-loop init (none in this release)
  check-args <stage> [args]    check a stage's arguments for agent-loop project validate
`

// ExitRefused is check-args' exit code for arguments a stage run would
// refuse (INTEGRATION-SPEC §3.5, work plan #479 D4).
const ExitRefused = 1

func main() {
	os.Exit(realMain(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return ExitUsage
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "implement":
		env := stage.Env{Getenv: getenv, Environ: os.Environ()}
		return run.Main(contract.StageImplement, rest, getenv, stderr, withFlags(func(r *run.Run, f prompt.Flags) contract.Result {
			return stage.Implement(context.Background(), r, f, env)
		}))
	case "review":
		env := stage.Env{Getenv: getenv, Environ: os.Environ()}
		return run.Main(contract.StageReview, rest, getenv, stderr, withFlags(func(r *run.Run, f prompt.Flags) contract.Result {
			return stage.Review(context.Background(), r, f, env)
		}))
	case "address":
		env := stage.Env{Getenv: getenv, Environ: os.Environ()}
		return run.Main(contract.StageAddress, rest, getenv, stderr, withFlags(func(r *run.Run, f prompt.Flags) contract.Result {
			return stage.Address(context.Background(), r, f, env)
		}))
	case "mint":
		env := stage.Env{Getenv: getenv, Environ: os.Environ()}
		return run.Main(contract.StageMint, rest, getenv, stderr, withFlags(func(r *run.Run, f prompt.Flags) contract.Result {
			return stage.Mint(context.Background(), r, f, env)
		}))
	case "version":
		return printVersion(rest, stdout, stderr)
	case "init":
		fmt.Fprintln(stderr, "agent-loop-claude: no repository setup in this release")
		return ExitNoSetup
	case "check-args":
		return checkArgs(rest, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "agent-loop-claude: unknown command %q\n%s", cmd, usage)
	return ExitUsage
}

// stageBody is a stage subcommand's body, given its parsed arguments.
type stageBody func(r *run.Run, f prompt.Flags) contract.Result

// withFlags wraps a stage body with the argument parsing shared by every stage
// subcommand: --skill, --claude and --deadline-margin, and nothing else
// (work plan #4 D7, plan D3, D13).
func withFlags(body stageBody) run.Body {
	return func(r *run.Run) contract.Result {
		f, err := prompt.ParseFlags(r.Args)
		if err != nil {
			return run.Failed(fmt.Sprintf("%s: %v (usage: %s %s)", r.Stage, err, r.Stage, prompt.Usage))
		}
		return body(r, f)
	}
}

// checkArgs is the argument check hook (INTEGRATION-SPEC §3.5):
// `check-args <stage> <args...>` gets a stage's name and its command after
// the subcommand, and parses them as that stage's run would, so a flag the
// run would refuse, an agent flag outside the allow list included, is
// refused before any run (TECHNICAL-SPEC §7.2, work plan #479 D4).
func checkArgs(args []string, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "agent-loop-claude check-args: name a stage\nusage: agent-loop-claude check-args <stage> [args...]\n")
		return ExitUsage
	}
	st, rest := args[0], args[1:]
	switch contract.Stage(st) {
	case contract.StageImplement, contract.StageReview, contract.StageAddress, contract.StageMint:
	default:
		fmt.Fprintf(stderr, "agent-loop-claude check-args: %q isn't a stage this handler runs (implement, review, address, mint)\n", st)
		return ExitRefused
	}
	if _, err := prompt.ParseFlags(rest); err != nil {
		fmt.Fprintf(stderr, "agent-loop-claude check-args: %s: %v (usage: %s %s)\n", st, err, st, prompt.Usage)
		return ExitRefused
	}
	return 0
}

func printVersion(args []string, stdout, stderr io.Writer) int {
	asJSON := false
	for _, a := range args {
		switch a {
		case "--json":
			asJSON = true
		default:
			fmt.Fprintf(stderr, "agent-loop-claude version: unknown argument %q\nusage: agent-loop-claude version [--json]\n", a)
			return ExitUsage
		}
	}
	v := version
	if !asJSON {
		fmt.Fprintf(stdout, "agent-loop-claude %s\ncontract versions: %s\n", v, strings.Join(run.Contracts, ", "))
		return 0
	}
	data, err := json.Marshal(struct {
		Version   string   `json:"version"`
		Contracts []string `json:"contracts"`
	}{v, run.Contracts})
	if err != nil {
		fmt.Fprintf(stderr, "agent-loop-claude version: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "%s\n", data)
	return 0
}
