// Package releasegate holds the release gate's seed project data
// (release-gate plan D12).
package releasegate

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// issuesYAML is a copy of testdata/e2e-project/issues.yaml: go:embed cannot
// reach outside the package directory, and testdata has its own go.mod. A
// test keeps the two files identical.
//
//go:embed issues.yaml
var issuesYAML []byte

// SeedIssue is one issue the gate files in the e2e project.
type SeedIssue struct {
	Title string `yaml:"title"`
	Body  string `yaml:"body"`
	// Check says what the gate verifies on the merged head.
	Check string `yaml:"check"`
}

// SeedIssues returns the embedded seed issues, validated.
func SeedIssues() ([]SeedIssue, error) { return ParseIssues(issuesYAML) }

// ParseIssues decodes and validates an issues.yaml: exactly three issues,
// each with a title, body and check.
func ParseIssues(data []byte) ([]SeedIssue, error) {
	var f struct {
		Issues []SeedIssue `yaml:"issues"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("issues.yaml: %w", err)
	}
	var errs []error
	if len(f.Issues) != 3 {
		errs = append(errs, fmt.Errorf("issues.yaml: want 3 issues, got %d", len(f.Issues)))
	}
	for i, is := range f.Issues {
		// A slice, not a map: errors come out in the same order every run.
		for _, fld := range []struct{ name, v string }{{"title", is.Title}, {"body", is.Body}, {"check", is.Check}} {
			if strings.TrimSpace(fld.v) == "" {
				errs = append(errs, fmt.Errorf("issues.yaml: issue %d has no %s", i+1, fld.name))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return f.Issues, nil
}
