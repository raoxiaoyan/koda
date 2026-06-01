package assets

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DetectInput holds all inputs needed for DetectSource. All string fields are
// expected to be pre-trimmed by the caller.
type DetectInput struct {
	// Source is the explicit asset source ("registry", "pongo", "local"), or
	// empty when no explicit choice was made.
	Source string
	// Ref is the explicit git ref, or empty.
	Ref string
	// Path is the explicit local checkout path, or empty.
	Path string
	// IsDevEE is true when the Kong version is the "dev-ee" alias.
	IsDevEE bool
	// IsDevAlias is true for any development alias (dev or dev-ee).
	IsDevAlias bool
	// Edition controls which sibling repo name and env var to check.
	Edition Edition
	// ProjectPath is the abs path of the plugin project root, used for sibling
	// checkout discovery.
	ProjectPath string
}

// DetectResult records the chosen asset source, sub-mode, and why.
type DetectResult struct {
	// Source is the chosen asset source.
	Source Source
	// Mode is the local sub-mode; meaningful only when Source == SourceLocal.
	Mode LocalMode
	// AutoPath is a sibling checkout discovered by auto-detection; empty when
	// the user supplied an explicit path or none was found.
	AutoPath string
	// Reason is a human-readable explanation suitable for Info-level logging.
	Reason string
}

// DetectSource determines the asset source and mode from the supplied inputs.
// It is a pure function (no config mutation; I/O limited to filesystem presence
// checks) safe to call from the runtime, koda doctor, and tests alike.
//
// Resolution priority (highest first):
//
//  1. Explicit source set (in.Source non-empty) → use it; for "local", pick
//     sub-mode from the (Path, Ref) matrix.
//  2. dev-ee alias → local snapshot.
//  3. Any other dev alias → local snapshot.
//  4. Ref set + sibling checkout auto-detected → local snapshot.
//  5. Default: pongo.
func DetectSource(in DetectInput) DetectResult {
	pathSet := in.Path != ""
	refSet := in.Ref != ""

	if in.Source != "" {
		src := Source(in.Source)
		if src == SourceLocal {
			mode, autoPath, reason := pickLocalMode(pathSet, refSet, in.Edition, in.ProjectPath)
			return DetectResult{Source: SourceLocal, Mode: mode, AutoPath: autoPath, Reason: reason}
		}
		return DetectResult{Source: src, Reason: "explicit, via --assets / koda.yaml assets"}
	}

	switch {
	case in.IsDevEE:
		return DetectResult{Source: SourceLocal, Mode: ModeSnapshot, Reason: "dev-ee alias → local kong-ee snapshot"}
	case in.IsDevAlias:
		return DetectResult{Source: SourceLocal, Mode: ModeSnapshot, Reason: "dev alias → local kong snapshot"}
	}

	// Sibling auto-detection (snapshot only): only promote when the user has
	// supplied an explicit ref. Without one we have no git revision to extract
	// and live mode wasn't asked for.
	if refSet {
		if dir, ok := siblingCheckout(in.Edition, in.ProjectPath); ok {
			return DetectResult{
				Source:   SourceLocal,
				Mode:     ModeSnapshot,
				AutoPath: dir,
				Reason:   fmt.Sprintf("auto-detected local %s checkout at %s", in.Edition.Repo(), dir),
			}
		}
	}

	return DetectResult{Source: SourcePongo, Reason: "default for non-dev versions"}
}

// LocalKongCheckout returns the absolute path of a Kong source checkout.
// It checks envVar first, then looks for a sibling directory
// <projectParent>/<repoSlug>/.git. Returns ("", false) when none is found.
func LocalKongCheckout(envVar, projectPath, repoSlug string) (string, bool) {
	if v := strings.TrimSpace(os.Getenv(envVar)); v != "" {
		if abs, err := filepath.Abs(v); err == nil {
			if _, err := os.Stat(filepath.Join(abs, ".git")); err == nil {
				return abs, true
			}
		}
	}
	if projectPath == "" {
		return "", false
	}
	candidate := filepath.Join(filepath.Dir(projectPath), repoSlug)
	if _, err := os.Stat(filepath.Join(candidate, ".git")); err == nil {
		abs, err := filepath.Abs(candidate)
		if err != nil {
			return "", false
		}
		return abs, true
	}
	return "", false
}

// pickLocalMode applies the (path, ref) matrix when source is explicitly "local".
func pickLocalMode(pathSet, refSet bool, edition Edition, projectPath string) (LocalMode, string, string) {
	switch {
	case pathSet && refSet:
		return ModeSnapshot, "", "explicit local (snapshot: path + ref)"
	case pathSet && !refSet:
		return ModeLive, "", "explicit local (live: path only)"
	case !pathSet && refSet:
		return ModeRemote, "", "explicit local (remote: ref only)"
	}
	// Both unset → auto-detect sibling checkout, fall through to live mode.
	if dir, ok := siblingCheckout(edition, projectPath); ok {
		return ModeLive, dir, fmt.Sprintf("explicit local (auto: sibling %s at %s → live)", edition.Repo(), dir)
	}
	return ModeLive, "", "explicit local (auto)"
}

// siblingCheckout returns the abs path of a sibling Kong source checkout for
// the given edition, or ("", false) if none is found.
func siblingCheckout(edition Edition, projectPath string) (string, bool) {
	envVar := "KODA_KONG_SOURCE_DIR"
	repo := "kong"
	if edition == EditionEnterprise {
		envVar = "KODA_KONG_EE_SOURCE_DIR"
		repo = "kong-ee"
	}
	return LocalKongCheckout(envVar, projectPath, repo)
}
