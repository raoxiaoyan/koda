package assets

import (
	"os"
	"path/filepath"
	"testing"
)

// ─── explicit source ─────────────────────────────────────────────────────────

func TestDetectSourceExplicitRegistryWins(t *testing.T) {
	res := DetectSource(DetectInput{Source: "registry"})
	if res.Source != SourceRegistry {
		t.Errorf("explicit source ignored: got %q", res.Source)
	}
	if res.Reason == "" {
		t.Errorf("explicit source must still produce a log reason")
	}
}

func TestDetectSourceExplicitPongo(t *testing.T) {
	res := DetectSource(DetectInput{Source: "pongo", Edition: EditionEnterprise})
	if res.Source != SourcePongo {
		t.Errorf("explicit pongo ignored: got %q", res.Source)
	}
}

// ─── explicit local + (path, ref) matrix ────────────────────────────────────

func TestDetectSourceExplicitLocalSnapshot(t *testing.T) {
	res := DetectSource(DetectInput{
		Source:  "local",
		Ref:     "release/3.9.1.x",
		Path:    "/local/kong-ee",
		Edition: EditionEnterprise,
	})
	if res.Source != SourceLocal {
		t.Fatalf("source = %q, want local", res.Source)
	}
	if res.Mode != ModeSnapshot {
		t.Errorf("mode = %v, want snapshot", res.Mode)
	}
}

func TestDetectSourceExplicitLocalLive(t *testing.T) {
	res := DetectSource(DetectInput{
		Source:  "local",
		Path:    "/local/kong-ee",
		Edition: EditionEnterprise,
	})
	if res.Source != SourceLocal {
		t.Fatalf("source = %q, want local", res.Source)
	}
	if res.Mode != ModeLive {
		t.Errorf("mode = %v, want live", res.Mode)
	}
}

func TestDetectSourceExplicitLocalRemote(t *testing.T) {
	res := DetectSource(DetectInput{
		Source:  "local",
		Ref:     "release/3.9.x",
		Edition: EditionOSS,
	})
	if res.Source != SourceLocal {
		t.Fatalf("source = %q, want local", res.Source)
	}
	if res.Mode != ModeRemote {
		t.Errorf("mode = %v, want remote", res.Mode)
	}
}

func TestDetectSourceExplicitLocalAutoUsesSibling(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "my-plugin")
	kongEE := filepath.Join(tmp, "kong-ee")
	for _, d := range []string{projectDir, filepath.Join(kongEE, ".git")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	res := DetectSource(DetectInput{
		Source:      "local",
		Edition:     EditionEnterprise,
		ProjectPath: projectDir,
	})
	if res.Source != SourceLocal || res.Mode != ModeLive {
		t.Errorf("expected local:live, got source=%q mode=%v", res.Source, res.Mode)
	}
	if res.AutoPath == "" {
		t.Errorf("expected AutoPath to point at sibling kong-ee, got empty")
	}
}

func TestDetectSourceExplicitLocalAutoFallsBackToLiveWhenNoSibling(t *testing.T) {
	res := DetectSource(DetectInput{
		Source:      "local",
		Edition:     EditionEnterprise,
		ProjectPath: "/nonexistent/project",
	})
	if res.Mode != ModeLive {
		t.Errorf("expected live mode, got %v", res.Mode)
	}
	if res.AutoPath != "" {
		t.Errorf("expected empty AutoPath without sibling, got %q", res.AutoPath)
	}
}

// ─── dev / dev-ee aliases ────────────────────────────────────────────────────

func TestDetectSourceDevAliasPicksLocal(t *testing.T) {
	res := DetectSource(DetectInput{IsDevAlias: true, Edition: EditionOSS, ProjectPath: "/tmp/proj"})
	if res.Source != SourceLocal {
		t.Errorf("dev alias should auto-pick local; got %q", res.Source)
	}
	if res.Mode != ModeSnapshot {
		t.Errorf("dev alias should pick snapshot mode; got %v", res.Mode)
	}
}

func TestDetectSourceDevEEAliasPicksLocal(t *testing.T) {
	res := DetectSource(DetectInput{IsDevEE: true, IsDevAlias: true, Edition: EditionEnterprise, ProjectPath: "/tmp/proj"})
	if res.Source != SourceLocal {
		t.Errorf("dev-ee alias should auto-pick local; got %q", res.Source)
	}
	if res.Mode != ModeSnapshot {
		t.Errorf("dev-ee alias should pick snapshot mode; got %v", res.Mode)
	}
}

// ─── implicit default (no source set, no dev alias) ──────────────────────────

func TestDetectSourceNonDevDefaultsToPongo(t *testing.T) {
	res := DetectSource(DetectInput{Edition: EditionOSS, ProjectPath: "/tmp/proj"})
	if res.Source != SourcePongo {
		t.Errorf("non-dev OSS without local checkout should default to pongo; got %q", res.Source)
	}
}

// ─── implicit auto-detect of sibling checkout (requires ref) ─────────────────

func TestDetectSourceImplicitSiblingKongEEPromotesToLocal(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "my-plugin")
	kongEEDir := filepath.Join(tmp, "kong-ee")
	for _, d := range []string{projectDir, filepath.Join(kongEEDir, ".git")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	res := DetectSource(DetectInput{
		Ref:         "release/3.9.0.x",
		Edition:     EditionEnterprise,
		ProjectPath: projectDir,
	})
	if res.Source != SourceLocal {
		t.Errorf("sibling kong-ee should auto-promote to local; got %q (reason=%q)", res.Source, res.Reason)
	}
	if res.Mode != ModeSnapshot {
		t.Errorf("implicit sibling promotion should be snapshot mode; got %v", res.Mode)
	}
	if res.AutoPath == "" {
		t.Errorf("expected detected checkout path to be returned, got empty string")
	}
}

func TestDetectSourceImplicitSiblingKongPromotesToLocalForOSS(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "my-plugin")
	kongDir := filepath.Join(tmp, "kong")
	for _, d := range []string{projectDir, filepath.Join(kongDir, ".git")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	res := DetectSource(DetectInput{
		Ref:         "release/3.9.x",
		Edition:     EditionOSS,
		ProjectPath: projectDir,
	})
	if res.Source != SourceLocal || res.Mode != ModeSnapshot {
		t.Errorf("expected OSS sibling kong to promote to local:snapshot, got source=%q mode=%v", res.Source, res.Mode)
	}
}

func TestDetectSourceImplicitSkipsLocalWhenRefMissing(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "my-plugin")
	kongEEDir := filepath.Join(tmp, "kong-ee")
	for _, d := range []string{projectDir, filepath.Join(kongEEDir, ".git")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	res := DetectSource(DetectInput{
		Edition:     EditionEnterprise,
		ProjectPath: projectDir,
	})
	if res.Source == SourceLocal {
		t.Errorf("local must not be auto-picked without an explicit ref; got %q", res.Source)
	}
}

func TestDetectSourceEnvOverrideTakesPrecedence(t *testing.T) {
	tmp := t.TempDir()
	override := filepath.Join(tmp, "private-kong-ee")
	if err := os.MkdirAll(filepath.Join(override, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KODA_KONG_EE_SOURCE_DIR", override)

	res := DetectSource(DetectInput{
		Ref:         "release/3.9.0.x",
		Edition:     EditionEnterprise,
		ProjectPath: "/nonexistent/project",
	})
	if res.Source != SourceLocal {
		t.Fatalf("env override should auto-promote to local; got %q", res.Source)
	}
	wantPath, _ := filepath.Abs(override)
	if res.AutoPath != wantPath {
		t.Errorf("expected AutoPath = %q, got %q", wantPath, res.AutoPath)
	}
}

func TestDetectSourceOSSEnvOverride(t *testing.T) {
	tmp := t.TempDir()
	override := filepath.Join(tmp, "private-kong")
	if err := os.MkdirAll(filepath.Join(override, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KODA_KONG_SOURCE_DIR", override)

	res := DetectSource(DetectInput{
		Ref:         "release/3.9.x",
		Edition:     EditionOSS,
		ProjectPath: "/nonexistent/project",
	})
	if res.Source != SourceLocal {
		t.Fatalf("OSS env override should promote to local; got %q", res.Source)
	}
	wantPath, _ := filepath.Abs(override)
	if res.AutoPath != wantPath {
		t.Errorf("expected AutoPath = %q, got %q", wantPath, res.AutoPath)
	}
}

// ─── LocalKongCheckout ───────────────────────────────────────────────────────

func TestLocalKongCheckoutEnvVarWins(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KODA_TEST_REPO", dir)

	got, ok := LocalKongCheckout("KODA_TEST_REPO", "/some/project", "repo")
	if !ok {
		t.Fatal("expected checkout found via env var")
	}
	want, _ := filepath.Abs(dir)
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLocalKongCheckoutSiblingFallback(t *testing.T) {
	tmp := t.TempDir()
	project := filepath.Join(tmp, "my-plugin")
	sibling := filepath.Join(tmp, "kong")
	for _, d := range []string{project, filepath.Join(sibling, ".git")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	got, ok := LocalKongCheckout("KODA_NONEXISTENT_VAR", project, "kong")
	if !ok {
		t.Fatal("expected sibling checkout found")
	}
	want, _ := filepath.Abs(sibling)
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLocalKongCheckoutNotFound(t *testing.T) {
	_, ok := LocalKongCheckout("KODA_NONEXISTENT_VAR", "/nonexistent/project", "kong")
	if ok {
		t.Error("expected not found")
	}
}
