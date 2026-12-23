package profile

import (
	"errors"
	"strings"
	"testing"
)

const (
	good   = BaseImage + ":0.4.0"
	digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

// TestFR3AC4_BaseRuleAccepts: the Dockerfiles that follow the base rule, and
// the base image reference each one ends at (TECHNICAL-SPEC §7.2 "The base
// rule", product spec D53).
func TestFR3AC4_BaseRuleAccepts(t *testing.T) {
	cases := map[string]struct{ file, want string }{
		"version tag":                   {"FROM " + good, good},
		"digest":                        {"FROM " + BaseImage + digest, BaseImage + digest},
		"tag and digest":                {"FROM " + good + digest, good + digest},
		"instructions after it":         {"FROM " + good + "\nUSER root\nRUN apt-get update && apt-get install -y tmux\nUSER agent\n", good},
		"lower case and tabs":           {"from\t" + good + "\tas\tx\nrun true", good},
		"earlier stages of any kind":    {"FROM --platform=$BUILDPLATFORM golang:latest AS go\nARG TARGETARCH\nFROM alpine-${TARGETARCH-x} AS odd\nFROM scratch\nFROM " + good + " AS final\nCOPY --from=go /usr/local/go /usr/local/go\n", good},
		"platform on the final stage":   {"FROM --platform=linux/amd64 " + good, good},
		"final stage of a stage":        {"FROM " + good + " AS tools\nRUN true\nFROM golang AS go\nFROM Tools AS final\n", good},
		"chain of three":                {"FROM " + good + " AS a\nFROM a AS b\nFROM b\n", good},
		"stage name through a variable": {"ARG S=a\nFROM " + good + " AS a\nFROM $S\n", good},
		"ARG for the version":           {"ARG V=0.4.0\nFROM " + BaseImage + ":$V", good},
		"ARG in braces":                 {"ARG V=0.4.0\nFROM " + BaseImage + ":${V}", good},
		"several ARGs on a line":        {"ARG X V=0.4.0 Y=2\nFROM " + BaseImage + ":${V}", good},
		"ARG with an unused default":    {"ARG V=0.4.0\nFROM " + BaseImage + ":${V:-latest}", good},
		"ARG with :+":                   {"ARG V=1\nFROM " + BaseImage + ":${V:+0.4.0}", good},
		"ARG for the whole reference":   {"ARG BASE=" + good + "\nFROM ${BASE}", good},
		"ARG inside a stage":            {"ARG V=0.4.0\nFROM golang AS go\nARG V=latest\nFROM " + BaseImage + ":$V", good},
		"unusable ARGs nothing uses":    {"ARG A=\"x y\"\nARG B=$A\nARG A\nARG BUILDPLATFORM=x\nFROM " + good, good},
		"repeated stage nothing uses":   {"FROM golang AS x\nFROM alpine AS x\nFROM " + good, good},
		"byte order mark":               {"\xEF\xBB\xBFFROM " + good, good},
		"CRLF":                          {"FROM " + good + "\r\nRUN a \\\r\n  b\r\n", good},
		"comments and blank lines":      {"\n# base\n\nFROM " + good + "\n# FROM evil\n", good},
		"FROM in a continued line":      {"FROM " + good + "\nRUN echo \\\n# a comment\n\nFROM evil\n", good},
		"continued FROM":                {"FROM \\\n  " + good + "\n", good},
		"escape directive":              {"# escape=`\nFROM " + good + "\nRUN echo `\nFROM evil\nRUN dir C:\\\nRUN true\n", good},
		"FROM in a here-document":       {"FROM " + good + "\nRUN <<EOF\nFROM evil\nEOF\nRUN true\n", good},
		"quoted here-document":          {"FROM " + good + "\nCOPY <<'EOF' <<-\"END\" /etc/\nFROM evil\nEOF\nFROM evil\n\tEND\n", good},
		"here-document with variables":  {"FROM " + good + "\nRUN cat <<EOF > ${HOME:-/tmp}/x\nFROM evil\nEOF\n", good},
		"shift in quotes":               {"FROM " + good + "\nRUN python3 -c 'print(1 << 3)'\n", good},
		"shift in a JSON list":          {"FROM " + good + "\nRUN [\"python3\", \"-c\", \"print(1 << 3)\"]\n", good},
		"syntax":                        {"# syntax=docker/dockerfile\nFROM " + good, good},
		"syntax latest":                 {"# syntax=docker/dockerfile:latest\nFROM " + good, good},
		"syntax 1":                      {"#syntax = docker/dockerfile:1\nFROM " + good, good},
		"syntax 1.4":                    {"# SYNTAX=docker/dockerfile:1.4\nFROM " + good, good},
		"syntax 1.10.0-labs":            {"# syntax=docker/dockerfile:1.10.0-labs\r\nFROM " + good, good},
		"syntax then escape and check":  {"# syntax=docker/dockerfile:1-labs\n# escape=`\n# check=skip=all\nFROM " + good, good},
		"syntax in a later comment":     {"# The base image.\n# syntax=evil/frontend\nFROM " + good, good},
	}
	for name, c := range cases {
		got, err := CheckDockerfile([]byte(c.file))
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q\n%s", name, got, err, c.want, c.file)
		}
	}
}

// TestFR3AC4_BaseRuleRefuses: everything that isn't pinned to the base
// image, everything that can be read in more than one way, and the line each
// refusal names (TECHNICAL-SPEC §7.2 "Reading the Dockerfile", "The
// frontend").
func TestFR3AC4_BaseRuleRefuses(t *testing.T) {
	type tc struct {
		name, file string
		line       int
		want       string
	}
	const wrong, unclear = "not on the agent-loop base image", "can't tell what FROM"
	cases := []tc{
		{"empty file", "", 1, ""},
		{"comments only", "# nothing\n", 1, ""},
		{"no FROM", "ARG V=1\n", 1, "no FROM"},
		{"another image", "FROM golang:1.25", 1, wrong},
		{"scratch", "FROM scratch", 1, wrong},
		{"final stage on another image", "FROM " + good + " AS a\nRUN true\nFROM evil\nCOPY --from=a / /\n", 3, wrong},
		{"final stage of a stage on another image", "FROM evil AS a\nFROM " + good + " AS b\nFROM a\n", 1, wrong},
		{"numbered stage", "FROM " + good + "\nFROM 0", 2, wrong},
		{"stage declared later", "FROM b AS a\nFROM " + good + " AS b\nFROM a\n", 1, wrong},
		{"stage named after itself", "FROM a AS a\n", 1, wrong},
		{"repeated stage name, last one good", "FROM evil AS a\nFROM " + good + " AS a\nFROM a\n", 3, "2 stages have that name"},
		{"repeated stage name, last one bad", "FROM " + good + " AS a\nFROM evil AS A\nFROM a\n", 3, "2 stages have that name"},
		{"stage name taken again by the final stage", "FROM " + good + " AS a\nFROM a AS a\n", 2, "2 stages have that name"},
		{"FROM with no image", "FROM", 1, "FROM needs an image"},
		{"FROM with two words", "FROM " + good + " a", 1, "FROM needs an image"},
		{"bad stage name", "FROM " + good + " AS 1a", 1, "isn't a stage name"},
		{"quoted reference", "FROM \"" + good + "\"", 1, unclear},
		{"escaped reference", "FROM " + BaseImage + "\\:0.4.0", 1, unclear},
		{"other alphabet", "FROM ghcr.io/m\u0430yusuk/agent-loop-base:0.4.0", 1, unclear},

		{"FROM after a here-document", "FROM " + good + "\nRUN <<EOF\ntrue\nEOF\nFROM evil\n", 5, wrong},
		{"FROM after a continuation that ends", "FROM " + good + "\nRUN a \\\n  b\nFROM evil\n", 4, wrong},
		{"FROM after an escaped backslash", "FROM " + good + "\nRUN a \\\\\nFROM evil\n", 3, wrong},
		{"backslash with escape=`", "# escape=`\nFROM " + good + "\nRUN dir C:\\\nFROM evil\n", 4, wrong},
		{"continued FROM", "FROM " + good + "\nFR\\\nOM evil\n", 2, wrong},
		{"unterminated here-document", "FROM " + good + "\nRUN <<EOF\nFROM evil\n", 2, "can't read"},
		{"here-document with a space", "FROM evil\nRUN << EOF\ntrue\nEOF\nFROM " + good, 2, "a space after <<"},
		{"here-document that only older versions see", "FROM evil\nRUN << <<EOF\nFROM " + good + "\nEOF\n", 2, "a space after <<"},
		{"here-document hidden by a variable form", "FROM " + good + "\nRUN <<EOF ${X%y}\nFROM evil\nRUN true \\\nEOF\n", 2, "a ${...} form"},
		{"here-document hidden by a JSON list", "FROM " + good + "\nRUN [\"a\"] <<EOF\nFROM evil\nRUN true \\\nEOF\n", 2, "a JSON list"},
		{"here-document name with an escape", "FROM " + good + "\nRUN <<\"E\\\"F\"\nFROM evil\nE\"F\nE\\\"F\n", 2, "plain word"},
		{"here-document name with a separator", "FROM " + good + "\nRUN <<EOF;true\nx\nEOF;true\n", 2, "plain word"},
		{"unknown instruction", "FROM " + good + "\nINCLUDE evil\n", 2, "isn't a Dockerfile instruction"},
		{"text before FROM", "hello\nFROM " + good, 1, "isn't a Dockerfile instruction"},

		{"undeclared variable", "FROM " + BaseImage + ":$V", 1, "V has no value"},
		{"undeclared variable with a default", "FROM " + BaseImage + ":${V:-0.4.0}", 1, "V has no value"},
		{"variable declared after FROM", "FROM " + good + " AS a\nARG V=0.4.0\nFROM " + BaseImage + ":$V", 3, "V has no value"},
		{"ARG with no default", "ARG V\nFROM " + BaseImage + ":$V", 2, "V has no value"},
		{"ARG with an empty default", "ARG V=\nFROM " + BaseImage + ":0.4.0$V", 2, "V has no value"},
		{"ARG repeated with no default", "ARG V=0.4.0\nARG V\nFROM " + BaseImage + ":$V", 3, "declared 2 times"},
		{"ARG repeated, last one good", "ARG V=latest\nARG V=0.4.0\nFROM " + BaseImage + ":$V", 3, "declared 2 times"},
		{"ARG repeated, last one bad", "ARG V=0.4.0\nARG V=latest\nFROM " + BaseImage + ":$V", 3, "declared 2 times"},
		{"ARG repeated on one line", "ARG V=0.4.0 V=latest\nFROM " + BaseImage + ":$V", 2, "declared 2 times"},
		{"ARG changed after another took its value", "ARG A=evil\nARG B=$A\nARG A=" + good + "\nFROM $B", 4, "B isn't plain"},
		{"ARG default with a variable", "ARG A=0.4.0\nARG B=$A\nFROM " + BaseImage + ":$B", 3, "B isn't plain"},
		{"ARG default in quotes", "ARG V=\"0.4.0\"\nFROM " + BaseImage + ":$V", 2, "V isn't plain"},
		{"ARG default with an escape", "ARG V=0.4\\.0\nFROM " + BaseImage + ":$V", 2, "V isn't plain"},
		{"${V-default}", "ARG V=0.4.0\nFROM " + BaseImage + ":${V-0.4.0}", 2, unclear},
		{"${V%x}", "ARG V=0.4.0x\nFROM " + BaseImage + ":${V%x}", 2, unclear},
		{"${V/a/b}", "ARG V=0.4.1\nFROM " + BaseImage + ":${V/1/0}", 2, unclear},
		{"variable in a default", "ARG V=0.4.0\nARG W=latest\nFROM " + BaseImage + ":${V:-$W}", 3, unclear},
		{"variable joined to another letter", "ARG V=0.4.0\nFROM " + BaseImage + ":$V\u00e9", 2, unclear},
		{"ARG to a wrong tag", "ARG V=latest\nFROM " + BaseImage + ":$V", 2, wrong},
		{"variable in the chain below", "ARG V\nFROM evil:$V AS a\nFROM a\n", 2, "V has no value"},

		{"syntax of another frontend", "# syntax=evil/frontend\nFROM " + good, 1, "another Dockerfile frontend"},
		{"syntax by digest", "# syntax=docker/dockerfile" + digest + "\nFROM " + good, 1, "another Dockerfile frontend"},
		{"syntax from another registry", "# syntax=evil.io/docker/dockerfile:1\nFROM " + good, 1, "another Dockerfile frontend"},
		{"syntax with more words", "# syntax=docker/dockerfile:1 x\nFROM " + good, 1, "another Dockerfile frontend"},
		{"syntax 2", "# syntax=docker/dockerfile:2\nFROM " + good, 1, "another Dockerfile frontend"},
		{"syntax 1.4-rc1", "# syntax=docker/dockerfile:1.4.0-rc1\nFROM " + good, 1, "another Dockerfile frontend"},
		{"syntax master", "# syntax=docker/dockerfile-upstream:master\nFROM " + good, 1, "another Dockerfile frontend"},
		{"syntax 1.3", "# syntax=docker/dockerfile:1.3\nFROM " + good, 1, "too old"},
		{"syntax 1.3-labs", "# syntax=docker/dockerfile:1.3-labs\nFROM " + good, 1, "too old"},
		{"syntax 1.2.1", "# syntax=docker/dockerfile:1.2.1\nFROM " + good, 1, "too old"},
		{"syntax 1.0", "# syntax=docker/dockerfile:1.0\nFROM " + good, 1, "too old"},
		{"syntax with spaces and case", "#   SynTax   =   evil/frontend   \nFROM " + good, 1, "another Dockerfile frontend"},
		{"syntax after a byte order mark", "\xEF\xBB\xBF# syntax=evil/frontend\nFROM " + good, 1, "another Dockerfile frontend"},
		{"syntax after escape", "# escape=`\n# syntax=evil/frontend\nFROM " + good, 2, "another Dockerfile frontend"},
		{"syntax after an unknown directive", "# x=y\n# syntax=evil/frontend\nFROM " + good, 2, "another Dockerfile frontend"},
		{"syntax repeated", "# syntax=docker/dockerfile:1\n# syntax=evil/frontend\nFROM " + good, 2, "another Dockerfile frontend"},
		{"escape after check", "# check=skip=all\n# escape=`\nFROM " + good, 2, "put # escape= first"},
		{"escape of another character", "# escape=x\nFROM " + good, 1, "can't read"},
		{"escape in a FROM with escape=`", "# escape=`\nFROM --platform=a\\ b " + good, 2, "escape character"},
		{"// syntax", "// syntax=evil/frontend\nFROM " + good, 1, `starts with "//"`},
		{"// syntax after blank lines", "\n \n// syntax=docker/dockerfile:1\nFROM " + good, 3, `starts with "//"`},
		{"shebang", "#!/usr/bin/env x\n# syntax=evil/frontend\nFROM " + good, 1, `starts with "#!"`},
		{"JSON", `{"syntax": "evil/frontend"}`, 1, `starts with "{"`},
		{"JSON after a byte order mark", "\xEF\xBB\xBF\n {\"syntax\": \"evil/frontend\"}", 2, `starts with "{"`},
	}
	for _, tag := range []string{"", ":latest", ":", ":0.4", ":v0.4.0", ":0.4.0-rc1", ":00.4.0", ":0.4.0.1", "@sha256:abc",
		"@sha256:" + strings.Repeat("A", 64), ":latest" + digest, digest + ":0.4.0", "-evil:0.4.0", "/evil:0.4.0"} {
		cases = append(cases, tc{"base image" + tag, "FROM golang AS x\nFROM " + BaseImage + tag, 2, wrong})
	}
	for _, ref := range []string{"docker.io/" + good, "evil.io/" + good, "ghcr.io/evil/agent-loop-base:0.4.0", "agent-loop-base:0.4.0",
		"ghcr.io/Mayusuk/agent-loop-base:0.4.0", "ghcr.io:443/mayusuk/agent-loop-base:0.4.0"} {
		cases = append(cases, tc{ref, "FROM " + ref, 1, wrong})
	}
	for _, v := range []string{"BUILDPLATFORM", "BUILDARCH", "TARGETPLATFORM", "TARGETARCH", "TARGETVARIANT", "TARGETSTAGE", "HTTP_PROXY", "https_proxy", "no_proxy", "BUILDKIT_SYNTAX", "BUILDKIT_X"} {
		cases = append(cases, tc{"preset " + v, "ARG " + v + "=0.4.0\nFROM " + BaseImage + ":${" + v + "}", 2, "sets the variable " + v})
	}
	for _, c := range cases {
		got, err := CheckDockerfile([]byte(c.file))
		var re *BaseRuleError
		if !errors.As(err, &re) {
			t.Errorf("%s: accepted as %q (error %v)\n%s", c.name, got, err, c.file)
			continue
		}
		if re.Line != c.line || !strings.Contains(re.Message, c.want) || got != "" {
			t.Errorf("%s: line %d: %s; want line %d with %q\n%s", c.name, re.Line, re.Message, c.line, c.want, c.file)
		}
	}
}

// FuzzCheckDockerfile: no input makes the check panic, and what it accepts
// is always a pinned base image.
func FuzzCheckDockerfile(f *testing.F) {
	f.Add([]byte("# syntax=docker/dockerfile:1\nARG V=0.4.0\nFROM " + BaseImage + ":${V:-x} AS a\nRUN <<EOF\nx\nEOF\nFROM a"))
	f.Add([]byte("ONBUILD RUN <<A <<'B'\nA\nB\nFROM $X"))
	f.Fuzz(func(t *testing.T, data []byte) {
		ref, err := CheckDockerfile(data)
		var re *BaseRuleError
		if err != nil && (!errors.As(err, &re) || re.Line < 1) {
			t.Errorf("error %v isn't a BaseRuleError with a line", err)
		}
		if err == nil && !baseRefRe.MatchString(ref) {
			t.Errorf("accepted %q", ref)
		}
	})
}
