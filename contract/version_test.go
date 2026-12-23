package contract

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestContractVersion_Check(t *testing.T) {
	cases := map[string]bool{
		"1.0":   true,
		"1.1":   true,
		"1.2":   true,
		"1.3":   false, // a newer minor than the core's (§2)
		"0.9":   false,
		"2.0":   false,
		"1":     false,
		"1.":    false,
		".0":    false,
		"01.0":  false,
		"1.00":  false,
		"1.-1":  false,
		"1.0.0": false,
		"v1.0":  false,
		"":      false,
	}
	for v, ok := range cases {
		err := CheckVersion(v)
		if (err == nil) != ok {
			t.Errorf("CheckVersion(%q) = %v, want ok=%v", v, err, ok)
		}
		if err != nil && !errors.Is(err, ErrUnsupportedVersion) {
			t.Errorf("CheckVersion(%q) error %v does not wrap ErrUnsupportedVersion", v, err)
		}
	}
	if ma, mi, err := ParseVersion("1.12"); err != nil || ma != 1 || mi != 12 {
		t.Errorf("ParseVersion(1.12) = %d, %d, %v", ma, mi, err)
	}
	if ma, mi, err := ParseVersion(Version); err != nil || ma != Major || mi != Minor {
		t.Errorf("Version %q does not match Major.Minor", Version)
	}
}

// TestContractVersion_InputIgnoresUnknownFields proves §2: handlers ignore
// unknown input fields, so a 1.x input with new fields still parses.
func TestContractVersion_InputIgnoresUnknownFields(t *testing.T) {
	var d map[string]any
	if err := json.Unmarshal(readExample(t, "input-review.json"), &d); err != nil {
		t.Fatal(err)
	}
	d["contract_version"] = "1.3"
	d["new_top_level"] = map[string]any{"x": 1}
	d["review"].(map[string]any)["new_review_field"] = "y"
	b, _ := json.Marshal(d)
	in, err := ParseInput(b)
	if err != nil {
		t.Fatalf("ParseInput: %v", err)
	}
	if in.Stage != StageReview || in.Review == nil || in.Review.Commit == "" || len(in.Review.RuleFindings) != 2 {
		t.Errorf("parsed %+v", in)
	}
	if err := schemaCheck(t, InputSchema, b); err != nil {
		t.Errorf("input schema rejects unknown fields: %v", err)
	}
}

func TestContractVersion_InputOtherMajorRejected(t *testing.T) {
	for _, v := range []string{"2.0", "0.1", "x", ""} {
		b := []byte(`{"contract_version":"` + v + `","stage":"implement"}`)
		if _, err := ParseInput(b); !errors.Is(err, ErrUnsupportedVersion) {
			t.Errorf("ParseInput with version %q: %v, want ErrUnsupportedVersion", v, err)
		}
	}
	if _, err := ParseInput([]byte(`{`)); err == nil || errors.Is(err, ErrUnsupportedVersion) {
		t.Errorf("ParseInput of bad JSON: %v", err)
	}
}

func TestInputExamplesParse(t *testing.T) {
	for _, n := range []string{"input-implement.json", "input-review.json", "input-review-base-update.json", "input-address.json", "input-address-gate-failed.json", "input-implement-environment-failed.json", "input-address-environment-failed.json", "input-mint.json"} {
		in, err := ParseInput(readExample(t, n))
		if err != nil {
			t.Errorf("%s: %v", n, err)
			continue
		}
		if !strings.Contains(n, string(in.Stage)) {
			t.Errorf("%s: stage %q", n, in.Stage)
		}
	}
	in, _ := ParseInput(readExample(t, "input-implement.json"))
	if in.Change != nil {
		t.Error("implement example has a change")
	}
	in, _ = ParseInput(readExample(t, "input-review-base-update.json"))
	if in.Review.Round != nil || len(in.Review.ResolvedPaths) != 1 {
		t.Errorf("base_update review input %+v", in.Review)
	}
}

func TestInputSchemaRejects(t *testing.T) {
	var base map[string]any
	if err := json.Unmarshal(readExample(t, "input-review.json"), &base); err != nil {
		t.Fatal(err)
	}
	edits := map[string]func(d map[string]any){
		"version 2.0":       func(d map[string]any) { d["contract_version"] = "2.0" },
		"unknown stage":     func(d map[string]any) { d["stage"] = "materialise" },
		"attempt 0":         func(d map[string]any) { d["attempt"] = 0 },
		"bad deadline":      func(d map[string]any) { d["deadline"] = "tomorrow" },
		"review missing":    func(d map[string]any) { delete(d, "review") },
		"no run_id":         func(d map[string]any) { delete(d, "run_id") },
		"bad review kind":   func(d map[string]any) { d["review"].(map[string]any)["kind"] = "x" },
		"duplicate rule id": func(d map[string]any) { d["review"].(map[string]any)["rule_findings"] = []any{"F3", "F3"} },
	}
	for name, edit := range edits {
		var d map[string]any
		b, _ := json.Marshal(base)
		_ = json.Unmarshal(b, &d)
		edit(d)
		b, _ = json.Marshal(d)
		if err := schemaCheck(t, InputSchema, b); err == nil {
			t.Errorf("%s: input schema accepted it", name)
		}
	}
}

func TestDecodeStrictRejectsTrailingData(t *testing.T) {
	var v struct{ A int }
	if err := decodeStrict([]byte(`{"A":1} 2`), &v); err == nil {
		t.Error("trailing data accepted")
	}
	if err := decodeStrict([]byte(`{"A":1}`), &v); err != nil || v.A != 1 {
		t.Errorf("decodeStrict: %v", err)
	}
}

// TestFR5AC8_GateFailedInput: a gate_failed address input carries its failed
// gates and round-trips; the schema requires failed_gates in gate_failed mode
// and forbids it, or an empty list, anywhere else (contract 1.1,
// INTEGRATION-SPEC §4.2).
func TestFR5AC8_GateFailedInput(t *testing.T) {
	raw := readExample(t, "input-address-gate-failed.json")
	in, err := ParseInput(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := FailedGate{Name: "test", Conclusion: "failure", URL: "https://github.com/o/r/actions/runs/1/job/2",
		BuildSystem: "github-actions", RunRef: "2", Hint: "Read the job log with gh run view --job 2 --log-failed."}
	if in.Address == nil || in.Address.Mode != ModeGateFailed || len(in.Address.FailedGates) != 1 || in.Address.FailedGates[0] != want {
		t.Fatalf("address = %+v", in.Address)
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := schemaCheck(t, InputSchema, b); err != nil {
		t.Fatalf("round-tripped input fails the schema: %v\n%s", err, b)
	}
	back, err := ParseInput(b)
	if err != nil || back.Address.FailedGates[0] != want {
		t.Fatalf("round trip = %+v, %v", back.Address, err)
	}

	// run_ref and hint may be left out.
	in.Address.FailedGates[0].RunRef, in.Address.FailedGates[0].Hint = "", ""
	b, _ = json.Marshal(in)
	if strings.Contains(string(b), "run_ref") || strings.Contains(string(b), "hint") {
		t.Errorf("empty run_ref and hint are written: %s", b)
	}
	if err := schemaCheck(t, InputSchema, b); err != nil {
		t.Errorf("gate without run_ref and hint: %v", err)
	}

	// failed_gates is left out of an input in another mode.
	other, _ := ParseInput(readExample(t, "input-address.json"))
	if b, _ := json.Marshal(other); strings.Contains(string(b), "failed_gates") {
		t.Errorf("findings-mode input writes failed_gates: %s", b)
	}

	var base map[string]any
	if err := json.Unmarshal(raw, &base); err != nil {
		t.Fatal(err)
	}
	addr := func(d map[string]any) map[string]any { return d["address"].(map[string]any) }
	gate := func(d map[string]any) map[string]any { return addr(d)["failed_gates"].([]any)[0].(map[string]any) }
	edits := map[string]func(d map[string]any){
		"gate_failed without failed_gates": func(d map[string]any) { delete(addr(d), "failed_gates") },
		"gate_failed with empty list":      func(d map[string]any) { addr(d)["failed_gates"] = []any{} },
		"failed_gates in findings mode":    func(d map[string]any) { addr(d)["mode"] = "findings" },
		"failed_gates in manual mode":      func(d map[string]any) { addr(d)["mode"] = "manual" },
		"failed_gates in base_update mode": func(d map[string]any) { addr(d)["mode"] = "base_update" },
		"gate without name":                func(d map[string]any) { delete(gate(d), "name") },
		"gate with empty name":             func(d map[string]any) { gate(d)["name"] = "" },
		"gate without conclusion":          func(d map[string]any) { delete(gate(d), "conclusion") },
		"gate without url":                 func(d map[string]any) { delete(gate(d), "url") },
		"gate without build_system":        func(d map[string]any) { delete(gate(d), "build_system") },
		"failed_gates not a list":          func(d map[string]any) { addr(d)["failed_gates"] = "test" },
		"unknown address mode":             func(d map[string]any) { addr(d)["mode"] = "gate_fix" },
	}
	for name, edit := range edits {
		var d map[string]any
		b, _ := json.Marshal(base)
		_ = json.Unmarshal(b, &d)
		edit(d)
		b, _ = json.Marshal(d)
		if err := schemaCheck(t, InputSchema, b); err == nil {
			t.Errorf("%s: input schema accepted it", name)
		}
	}
}

// TestContractVersion_SupportsEnvironment: only a stage that declares 1.2 or
// a later 1.x gets the 1.2 fields (INTEGRATION-SPEC §2, §3.6).
func TestContractVersion_SupportsEnvironment(t *testing.T) {
	for v, want := range map[string]bool{"1.0": false, "1.1": false, "1.2": true, "1.10": true, "2.2": false, "0.2": false, "": false, "x": false} {
		if got := SupportsEnvironment(v); got != want {
			t.Errorf("SupportsEnvironment(%q) = %v, want %v", v, got, want)
		}
	}
}

// TestFR3AC5_EnvironmentFailedInput: an environment fix by either coder
// stage carries the environment and its failed check, and round-trips; the
// schema refuses the mode without them, the check anywhere else, and every
// 1.2 field in a 1.0 or 1.1 input (INTEGRATION-SPEC §3.6).
func TestFR3AC5_EnvironmentFailedInput(t *testing.T) {
	impl, address := readExample(t, "input-implement-environment-failed.json"), readExample(t, "input-address-environment-failed.json")
	in, err := ParseInput(impl)
	if err != nil {
		t.Fatal(err)
	}
	if in.Implement == nil || in.Implement.Mode != ImplementEnvironmentFailed || in.Environment == nil || in.Environment.Context != "agent" ||
		in.EnvironmentCheck == nil || in.EnvironmentCheck.Step != StepCheck || in.EnvironmentCheck.ExitCode != 127 || in.EnvironmentCheck.Log != "environment-check.log" {
		t.Fatalf("implement input = %+v", in)
	}
	in, err = ParseInput(address)
	if err != nil {
		t.Fatal(err)
	}
	if in.Address.Mode != ModeEnvironmentFailed || in.EnvironmentCheck.Step != StepBuild || in.EnvironmentCheck.ExitCode != NoExitCode {
		t.Fatalf("address input = %+v", in)
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := schemaCheck(t, InputSchema, b); err != nil {
		t.Errorf("round-tripped input fails the schema: %v\n%s", err, b)
	}

	// An input with none of the fields writes none of them.
	plain, _ := ParseInput(readExample(t, "input-implement.json"))
	if b, _ := json.Marshal(plain); strings.Contains(string(b), "environment") || strings.Contains(string(b), `"implement":`) {
		t.Errorf("an ordinary input writes 1.2 fields: %s", b)
	}

	obj := func(d map[string]any, k string) map[string]any { return d[k].(map[string]any) }
	fixes := func(d map[string]any) { delete(d, "implement"); delete(d, "environment_check") }
	cases := []struct {
		name string
		raw  []byte
		edit func(d map[string]any)
		ok   bool
	}{
		{"unchanged implement", impl, func(map[string]any) {}, true},
		{"environment on an ordinary run", impl, fixes, true},
		{"later minor", impl, func(d map[string]any) { d["contract_version"] = "1.3" }, true},
		{"empty later check argument", impl, func(d map[string]any) { obj(d, "environment")["check"] = []any{"x", ""} }, true},
		{"build exit code", address, func(d map[string]any) { obj(d, "environment_check")["exit_code"] = 1 }, true},
		{"environment_check of an environment_failed implement run missing", impl, func(d map[string]any) { delete(d, "environment_check") }, false},
		{"environment_check of an environment_failed address run missing", address, func(d map[string]any) { delete(d, "environment_check") }, false},
		{"environment missing", impl, func(d map[string]any) { delete(d, "environment") }, false},
		{"environment_check without the mode", impl, func(d map[string]any) { delete(d, "implement") }, false},
		{"environment_check in findings mode", address, func(d map[string]any) { obj(d, "address")["mode"] = "findings" }, false},
		{"other implement mode", impl, func(d map[string]any) { obj(d, "implement")["mode"] = "findings" }, false},
		{"implement object on address", address, func(d map[string]any) { d["implement"] = map[string]any{"mode": "environment_failed"} }, false},
		{"answers in environment_failed mode", address, func(d map[string]any) { obj(d, "address")["answer_findings"] = []any{"F1"} }, false},
		{"failed_gates in environment_failed mode", address, func(d map[string]any) {
			obj(d, "address")["failed_gates"] = []any{map[string]any{"name": "t", "conclusion": "failure", "url": "", "build_system": ""}}
		}, false},
		{"exit code 0", address, func(d map[string]any) { obj(d, "environment_check")["exit_code"] = 0 }, false},
		{"exit code -2", address, func(d map[string]any) { obj(d, "environment_check")["exit_code"] = -2 }, false},
		{"no exit code from a check", impl, func(d map[string]any) { obj(d, "environment_check")["exit_code"] = -1 }, false},
		{"unknown step", impl, func(d map[string]any) { obj(d, "environment_check")["step"] = "pull" }, false},
		{"log with a path", impl, func(d map[string]any) { obj(d, "environment_check")["log"] = "/run/x.log" }, false},
		{"log is ..", impl, func(d map[string]any) { obj(d, "environment_check")["log"] = ".." }, false},
		{"empty command", impl, func(d map[string]any) { obj(d, "environment_check")["command"] = []any{} }, false},
		{"empty check program", impl, func(d map[string]any) { obj(d, "environment")["check"] = []any{""} }, false},
		{"context missing", impl, func(d map[string]any) { delete(obj(d, "environment"), "context") }, false},
		{"dockerfile is the root", impl, func(d map[string]any) { obj(d, "environment")["dockerfile"] = "." }, false},
		{"dockerfile absolute", impl, func(d map[string]any) { obj(d, "environment")["dockerfile"] = "/Dockerfile" }, false},
		{"dockerfile with ./", impl, func(d map[string]any) { obj(d, "environment")["dockerfile"] = "./Dockerfile" }, false},
		{"dockerfile outside", impl, func(d map[string]any) { obj(d, "environment")["dockerfile"] = "a/../../Dockerfile" }, false},
	}
	for _, v := range []string{"1.0", "1.1"} {
		old := func(edit func(d map[string]any)) func(d map[string]any) {
			return func(d map[string]any) { d["contract_version"] = v; edit(d) }
		}
		cases = append(cases, []struct {
			name string
			raw  []byte
			edit func(d map[string]any)
			ok   bool
		}{
			{v + " with every 1.2 field", impl, old(func(map[string]any) {}), false},
			{v + " with environment", impl, old(fixes), false},
			{v + " with the address mode", address, old(func(d map[string]any) { delete(d, "environment"); delete(d, "environment_check") }), false},
			{v + " with none", impl, old(func(d map[string]any) { fixes(d); delete(d, "environment") }), true},
		}...)
	}
	for _, c := range cases {
		var d map[string]any
		if err := json.Unmarshal(c.raw, &d); err != nil {
			t.Fatal(err)
		}
		c.edit(d)
		b, _ := json.Marshal(d)
		if err := schemaCheck(t, InputSchema, b); (err == nil) != c.ok {
			t.Errorf("%s: schema error %v, want ok=%v", c.name, err, c.ok)
		}
	}
}
