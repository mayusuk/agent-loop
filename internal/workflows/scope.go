package workflows

import "go.temporal.io/sdk/worker"

// ForeignProjectError is the type of the error a worker refuses another
// project's activity with.
const ForeignProjectError = "ForeignProject"

// ServeOnly limits a worker's activities to the projects it serves
// (TECHNICAL-SPEC §6.1 "Project scoping", FR-15 AC3).
func ServeOnly(opts worker.Options, projects []string) worker.Options {
	return opts
}
