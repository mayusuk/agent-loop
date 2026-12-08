// Command e2e-project is the seed project of agent-loop's release gate.
package main

import (
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, "usage: e2e-project wordcount")
		return 2
	}
	switch args[0] {
	case "wordcount":
		b, err := io.ReadAll(in)
		if err != nil {
			fmt.Fprintln(errOut, err)
			return 1
		}
		fmt.Fprintln(out, WordCount(string(b)))
		return 0
	default:
		fmt.Fprintf(errOut, "unknown command %q\n", args[0])
		return 2
	}
}

// WordCount returns the number of words in s.
func WordCount(s string) int {
	// Seeded bug (release-gate issue 2): the count is one too low.
	n := len(strings.Fields(s)) - 1
	if n < 0 {
		return 0
	}
	return n
}
