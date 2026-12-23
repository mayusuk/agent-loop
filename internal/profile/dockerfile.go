package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/command"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
)

// BaseImage is the base image every project environment extends
// (TECHNICAL-SPEC T10, §7.2 "The base rule").
const BaseImage = "ghcr.io/mayusuk/agent-loop-base"

// BaseRuleError says how a Dockerfile breaks the base rule, and on which of
// its lines (from 1).
type BaseRuleError struct {
	Line    int
	Message string
}

func (e *BaseRuleError) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Message) }

func ruleErr(line int, format string, a ...any) *BaseRuleError {
	return &BaseRuleError{Line: max(line, 1), Message: fmt.Sprintf(format, a...)}
}

var (
	baseRefRe = regexp.MustCompile(`^` + regexp.QuoteMeta(BaseImage) +
		`(?::(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:@sha256:[0-9a-f]{64})?|@sha256:[0-9a-f]{64})$`)
	directiveRe = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9]*)\s*=\s*(.+?)\s*$`)
	frontendRe  = regexp.MustCompile(`^docker/dockerfile(?::(?:latest|1|1\.(0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*))?)(?:-labs)?)?$`)
	stageNameRe = regexp.MustCompile(`^[a-z][a-z0-9-_.]*$`)
	// simpleVarRe is a ${...} form every Docker version reads alike.
	simpleVarRe = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*(?:\}|:-|:\+)`)
	// literalRe is a default that can be read in only one way, and
	// chainPartRe a piece of a FROM in the chain: such a literal, $V, ${V},
	// ${V:-literal} or ${V:+literal}.
	literalRe   = regexp.MustCompile(`^[A-Za-z0-9._/:@-]+$`)
	chainPartRe = regexp.MustCompile(`^(?:([A-Za-z0-9._/:@-]+)|\$([A-Za-z_][A-Za-z0-9_]*)|\$\{([A-Za-z_][A-Za-z0-9_]*)(?::([-+])([A-Za-z0-9._/:@-]*))?\})`)
	heredocRe   = regexp.MustCompile(`^[0-9]*<<-?(?:([A-Za-z0-9_][A-Za-z0-9_.-]*)|'([A-Za-z0-9_][A-Za-z0-9_.-]*)'|"([A-Za-z0-9_][A-Za-z0-9_.-]*)")$`)
	heredocWord = regexp.MustCompile(`^[0-9]*<<`)
	spacedDocRe = regexp.MustCompile(`<<-?\s`)
)

// minFrontendMinor is the oldest 1.<n> of docker/dockerfile the base rule
// accepts: the ones before it know no here-documents, so they would build a
// FROM that this check reads as text.
const minFrontendMinor = 4

// CheckDockerfile applies the base rule (TECHNICAL-SPEC §7.2) to a
// Dockerfile's content and returns the base image reference its final stage
// ends at. The error is a *BaseRuleError. It contacts nothing.
//
// The Dockerfile may be written by an agent, so this is a security check.
// It reads the file with BuildKit's own parser, and refuses the few forms
// that the Docker versions agent-loop supports read differently, since
// Docker could then build on another image than the one found here. For the
// same reason, what decides the final stage's image must be plain: see
// expand and base.
func CheckDockerfile(data []byte) (string, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if err := checkHead(data); err != nil {
		return "", err
	}
	res, err := parser.Parse(bytes.NewReader(data))
	if err != nil {
		line := 1
		var le *parser.LocationError
		if errors.As(err, &le) && len(le.Locations) > 0 && len(le.Locations[0]) > 0 {
			line = le.Locations[0][0].Start.Line
		}
		return "", ruleErr(line, "Docker can't read the Dockerfile: %v", err)
	}
	d := &dockerfile{escape: res.EscapeToken, args: map[string][]globalArg{}}
	for _, n := range res.AST.Children {
		if err := d.add(n); err != nil {
			return "", err
		}
	}
	return d.base()
}

// checkHead checks everything that can choose another frontend: the first
// line and the parser directives at the top of the file.
//
// The Docker daemon's own BuildKit picks the frontend. Older ones go on past
// a directive they don't know and take the last of a repeated one; newer
// ones stop at the first. So every directive either would read is checked.
func checkHead(data []byte) error {
	lines := strings.Split(string(data), "\n")
	for i, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		for _, p := range []string{"#!", "//", "{"} {
			if strings.HasPrefix(l, p) {
				return ruleErr(i+1, "the file starts with %q, from which Docker can take another frontend: start with a comment or an instruction", p)
			}
		}
		break
	}
	unknown := ""
	for i, l := range lines {
		l, ok := strings.CutPrefix(strings.TrimSpace(l), "#")
		if !ok {
			return nil
		}
		m := directiveRe.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			return nil
		}
		switch name := strings.ToLower(m[1]); name {
		case "syntax":
			if err := checkFrontend(m[2]); err != "" {
				return ruleErr(i+1, "%s", err)
			}
		case "escape":
			// "check" is a directive only since Dockerfile 1.8: an older
			// reader stops at it and keeps the default escape character.
			if unknown != "" {
				return ruleErr(i+1, "Docker versions read # escape= after # %s= differently: put # escape= first", unknown)
			}
		default:
			unknown = name
		}
	}
	return nil
}

// checkFrontend returns why a # syntax= value is refused, or "".
func checkFrontend(v string) string {
	const allowed = "only docker/dockerfile with no tag, or the tag latest, 1, or 1.4 and later, is allowed"
	m := frontendRe.FindStringSubmatch(v)
	if m == nil {
		return fmt.Sprintf("# syntax=%s names another Dockerfile frontend, which could read the file differently: %s", v, allowed)
	}
	if m[1] != "" {
		if n, err := strconv.Atoi(m[1]); err != nil || n < minFrontendMinor {
			return fmt.Sprintf("# syntax=%s is too old: it doesn't know here-documents, so it reads the file differently: %s", v, allowed)
		}
	}
	return ""
}

// dockerfile is what the base rule needs of a parsed Dockerfile.
type dockerfile struct {
	escape rune
	stages []buildStage
	args   map[string][]globalArg // the ARGs before the first FROM, by name
}

type buildStage struct {
	line int
	name string // in lower case, "" when the stage has none
	from string // the image or stage, before variables are replaced
	err  string // why the FROM can't be read
}

// globalArg is one declaration of an ARG before the first FROM.
type globalArg struct {
	value      string // as written
	hasDefault bool
}

// add reads one instruction.
func (d *dockerfile) add(n *parser.Node) error {
	name := strings.ToLower(n.Value)
	if _, ok := command.Commands[name]; !ok {
		return ruleErr(n.StartLine, "%q isn't a Dockerfile instruction", n.Value)
	}
	switch name {
	case command.From:
		// With # escape=` , older versions still take \ as the escape
		// character in a FROM's flags, so they could read another image or
		// stage name.
		if d.escape != parser.DefaultEscapeToken && strings.ContainsAny(n.Original, "\\`") {
			return ruleErr(n.StartLine, "Docker versions read an escape character in this FROM differently: remove it")
		}
		d.stages = append(d.stages, readFrom(n))
	case command.Arg:
		if len(d.stages) > 0 {
			return nil
		}
		for a := n.Next; a != nil; a = a.Next {
			k, v, ok := strings.Cut(a.Value, "=")
			d.args[k] = append(d.args[k], globalArg{value: v, hasDefault: ok})
		}
	case command.Run, command.Copy, command.Add, command.Onbuild:
		return checkHeredocs(n)
	}
	return nil
}

func readFrom(n *parser.Node) buildStage {
	var words []string
	for w := n.Next; w != nil; w = w.Next {
		words = append(words, w.Value)
	}
	s := buildStage{line: n.StartLine}
	switch {
	case len(words) == 1:
		s.from = words[0]
	case len(words) == 3 && strings.EqualFold(words[1], "as"):
		s.from, s.name = words[0], strings.ToLower(words[2])
		if !stageNameRe.MatchString(s.name) {
			s.err = fmt.Sprintf("%q isn't a stage name", words[2])
		}
	default:
		s.err = "FROM needs an image, or an image, AS and a stage name"
	}
	return s
}

// checkHeredocs refuses a here-document that Docker versions read
// differently: the lines after it would be text to one and instructions to
// the other. The plain forms <<NAME, <<'NAME' and <<"NAME" are read alike.
func checkHeredocs(n *parser.Node) error {
	if !strings.Contains(n.Original, "<<") {
		return nil
	}
	refuse := func(why string) error {
		return ruleErr(n.StartLine, "Docker versions read this here-document differently (%s): write it as <<NAME, with no space after <<", why)
	}
	docs := n.Heredocs
	if len(docs) == 0 && n.Attributes["json"] {
		return nil
	}
	if spacedDocRe.MatchString(unquoted(n.Original)) {
		return refuse("a space after <<")
	}
	// ${V%x} and the like are an error to older versions, which then see no
	// here-document in the line.
	for i := range n.Original {
		if strings.HasPrefix(n.Original[i:], "${") && !simpleVarRe.MatchString(n.Original[i:]) {
			return refuse("a ${...} form that isn't ${V}, ${V:-x} or ${V:+x}")
		}
	}
	if len(docs) == 0 {
		return nil
	}
	// Older versions read a JSON array with more text after it as JSON,
	// which holds no here-document.
	for i := range n.Original {
		if n.Original[i] == '[' {
			var list []any
			if json.NewDecoder(strings.NewReader(n.Original[i:])).Decode(&list) == nil {
				return refuse("a JSON list before it")
			}
		}
	}
	var names []string
	for _, w := range strings.Fields(n.Original) {
		if !heredocWord.MatchString(w) {
			continue
		}
		m := heredocRe.FindStringSubmatch(w)
		if m == nil {
			return refuse("its name isn't a plain word")
		}
		names = append(names, m[1]+m[2]+m[3])
	}
	if !slices.EqualFunc(names, docs, func(s string, h parser.Heredoc) bool { return s == h.Name }) {
		return refuse("its name isn't a plain word")
	}
	return nil
}

// unquoted drops the quoted parts of a shell line.
func unquoted(s string) string {
	var b strings.Builder
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == 0 && c == '\\':
			i++
			b.WriteByte('x')
		case quote == '"' && c == '\\':
			i++
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		case c == quote:
			quote = 0
			b.WriteByte('x')
		case quote == 0:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// base follows the final stage to the image it is built on.
func (d *dockerfile) base() (string, error) {
	if len(d.stages) == 0 {
		return "", ruleErr(1, "the Dockerfile has no FROM")
	}
	i := len(d.stages) - 1
	for {
		s := d.stages[i]
		if s.err != "" {
			return "", ruleErr(s.line, "%s", s.err)
		}
		ref, problem := d.expand(s.from)
		if problem != "" {
			return "", ruleErr(s.line, "can't tell what FROM %s names: %s", s.from, problem)
		}
		// An earlier stage of that name. Docker takes the nearest one, but a
		// chain through a repeated name is refused.
		prev, count := -1, 0
		for j, t := range d.stages {
			if t.name != "" && t.name == strings.ToLower(ref) {
				count++
				if j < i {
					prev = j
				}
			}
		}
		if prev >= 0 {
			if count > 1 {
				return "", ruleErr(s.line, "FROM %s names a stage, and %d stages have that name: give each its own", s.from, count)
			}
			i = prev
			continue
		}
		if !baseRefRe.MatchString(ref) {
			return "", ruleErr(s.line, "the final stage is built on %q, not on the agent-loop base image: use %s:<X.Y.Z>, %s@sha256:<digest>, or both", ref, BaseImage, BaseImage)
		}
		return ref, nil
	}
}

// expand replaces the variables of a FROM in the chain, or says why it
// can't. The FROM may hold only literals, $V, ${V}, ${V:-literal} and
// ${V:+literal}, and V must be declared once before the first FROM with a
// literal default (TECHNICAL-SPEC §7.2 "Reading the Dockerfile").
func (d *dockerfile) expand(word string) (value, problem string) {
	var out strings.Builder
	for rest := word; rest != ""; {
		m := chainPartRe.FindStringSubmatch(rest)
		if m == nil {
			return "", "it may have only letters, digits, . _ - / : @ and the forms $V, ${V}, ${V:-default} and ${V:+value}"
		}
		rest = rest[len(m[0]):]
		name := m[2] + m[3]
		if name == "" {
			out.WriteString(m[1])
			continue
		}
		v, problem := d.arg(name)
		if problem != "" {
			return "", problem
		}
		if m[4] == "+" { // v is never empty, so ${V:-x} is always v
			v = m[5]
		}
		out.WriteString(v)
	}
	return out.String(), ""
}

// arg is the value of a variable the chain uses.
func (d *dockerfile) arg(name string) (value, problem string) {
	decl := d.args[name]
	switch {
	case presetArg(name):
		return "", fmt.Sprintf("Docker or agent-loop sets the variable %s", name)
	case len(decl) == 0:
		return "", fmt.Sprintf("the variable %s has no value: no ARG before the first FROM declares it", name)
	case len(decl) > 1:
		return "", fmt.Sprintf("the variable %s is declared %d times before the first FROM: declare it once", name, len(decl))
	case !decl[0].hasDefault || decl[0].value == "":
		return "", fmt.Sprintf("the variable %s has no value: its ARG has no default", name)
	case !literalRe.MatchString(decl[0].value):
		return "", fmt.Sprintf("the default of the variable %s isn't plain: use only letters, digits and . _ - / : @", name)
	}
	return decl[0].value, ""
}

// presetArg reports whether Docker or agent-loop gives a build argument a
// value itself, whatever the Dockerfile's ARG says.
func presetArg(name string) bool {
	if strings.HasPrefix(name, "BUILDKIT_") {
		return true
	}
	switch strings.ToUpper(name) {
	case "HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "NO_PROXY", "ALL_PROXY":
		return true
	}
	switch name {
	case "BUILDPLATFORM", "BUILDOS", "BUILDOSVERSION", "BUILDARCH", "BUILDVARIANT",
		"TARGETPLATFORM", "TARGETOS", "TARGETOSVERSION", "TARGETARCH", "TARGETVARIANT", "TARGETSTAGE":
		return true
	}
	return false
}
