package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// Seams the tests replace.
var (
	// runningSignature reads the running binary's code signature.
	runningSignature = func(ctx context.Context) (secrets.CodeSignature, error) {
		bin, err := secrets.RunningBinary()
		if err != nil {
			return secrets.CodeSignature{}, err
		}
		return secrets.Signature(ctx, bin)
	}
	// openBackend opens the deployment's secret store.
	openBackend = secrets.Open
)

// identitySecretNames returns the names of the Keychain items the GitHub
// App identities use.
func identitySecretNames(ids profile.Identities) []string {
	var names []string
	for _, ref := range []string{ids.Coder, ids.Reviewer, ids.Loop} {
		name, err := secrets.ParseRef(ref)
		if err != nil {
			continue
		}
		for _, f := range []string{secrets.FieldAppID, secrets.FieldPrivateKey, secrets.FieldInstallationID} {
			names = append(names, name+"/"+f)
		}
	}
	return names
}

// agentSecretNames returns the names of the Keychain items the profile's
// stages read as agent secrets, so a stale one shows up when the server and
// the worker start instead of stalling a run at a password prompt
// (TECHNICAL-SPEC §7.2, §7.3). A nil profile has none.
func agentSecretNames(p *profile.Profile) []string {
	if p == nil {
		return nil
	}
	var names []string
	add := func(vs []string) {
		for _, v := range vs {
			if n := profile.AgentSecretName(v); !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	for _, st := range agentStages {
		add(p.Stages[st].AgentSecrets)
	}
	// Connector secrets too (work plan #488 D4).
	for _, name := range slices.Sorted(maps.Keys(p.Connectors)) {
		add(p.Connectors[name].AgentSecrets)
	}
	return names
}

// adHocWarning returns a warning when the deployment keeps its secrets in
// the Keychain and the running build is signed ad hoc, so the Keychain
// stops trusting it at the next rebuild (work plan #95 D6).
func adHocWarning(ctx context.Context, b secrets.Backend) string {
	if _, ok := b.(secrets.TrustChecker); !ok || goos != "darwin" {
		return ""
	}
	sig, err := runningSignature(ctx)
	if err != nil {
		return fmt.Sprintf("can't read this build's code signature: %v", err)
	}
	if sig.Stable() {
		return ""
	}
	return "this agent-loop build isn't signed with the agent-loop certificate, so the Keychain stops trusting it at the next rebuild or upgrade (fix: run agent-loop sign, then agent-loop init)"
}

// staleKeychainItems returns the named items that trust a different
// agent-loop build, when the deployment keeps its secrets in the Keychain.
func staleKeychainItems(ctx context.Context, b secrets.Backend, names []string) ([]string, error) {
	tc, ok := b.(secrets.TrustChecker)
	if !ok || goos != "darwin" {
		return nil, nil
	}
	return tc.Untrusted(ctx, names)
}

// staleTrustError describes stale items for server start, which skips the
// project, and worker, which stops, rather than wait at a password prompt
// (work plan #95 D5, TECHNICAL-SPEC §7.2 "Unattended commands").
func staleTrustError(stale []string) error {
	return fmt.Errorf("the Keychain items trust a different agent-loop build, so reading them would wait for your password: %s (fix: run agent-loop sign, then agent-loop init in the project's repository to re-trust them)", strings.Join(stale, ", "))
}

// errKeychainLocked is a locked keychain for server start and worker, which
// stop rather than wait for macOS to ask for the password that unlocks it
// (work plan #95 D9).
var errKeychainLocked = errors.New("the keychain is locked, so reading the secrets would wait for your password (fix: unlock it with security unlock-keychain, or by logging in to the Mac, then start again)")

// checkKeychainTrust is the startup check of worker: it warns about an
// ad-hoc build and fails on items that trust another build.
func checkKeychainTrust(ctx context.Context, b secrets.Backend, names []string, warn func(string)) error {
	if w := adHocWarning(ctx, b); w != "" {
		warn(w)
	}
	return checkItemTrust(ctx, b, names)
}

// checkItemTrust fails on named items that trust another build, and with
// errKeychainLocked when the keychain is locked.
func checkItemTrust(ctx context.Context, b secrets.Backend, names []string) error {
	stale, err := staleKeychainItems(ctx, b, names)
	if errors.Is(err, secrets.ErrKeychainLocked) {
		return errKeychainLocked
	}
	if err != nil {
		return err
	}
	if len(stale) > 0 {
		return staleTrustError(stale)
	}
	return nil
}
