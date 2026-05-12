package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

// newDetectionEnv builds a minimal Environment suitable for exercising
// detectAssetsSource. Docker / network state is not touched.
func newDetectionEnv(t *testing.T, edition, ref, path, projectPath string, kongVersion string) *Environment {
	t.Helper()
	kv := &versions.KongVersion{Version: kongVersion}
	cfg := &config.ProjectConfig{}
	cfg.Gateway.Edition = edition
	cfg.Assets.Ref = ref
	cfg.Assets.Path = path
	return &Environment{
		kv:      kv,
		cfg:     cfg,
		project: projectPath,
	}
}

// ─── explicit source ────────────────────────────────────────────────────────

func TestDetectAssetsSourceExplicitRegistryWins(t *testing.T) {
	env := newDetectionEnv(t, "oss", "", "", "/tmp/proj", "3.9.0")
	res := env.detectAssetsSource("registry")
	if res.source != assets.SourceRegistry {
		t.Errorf("explicit source ignored: got %q", res.source)
	}
	if res.reason == "" {
		t.Errorf("explicit source must still produce a log reason")
	}
}

func TestDetectAssetsSourceExplicitPongo(t *testing.T) {
	env := newDetectionEnv(t, "enterprise", "", "", "/tmp/proj", "3.9.1.0")
	res := env.detectAssetsSource("pongo")
	if res.source != assets.SourcePongo {
		t.Errorf("explicit pongo ignored: got %q", res.source)
	}
}

// ─── explicit local + (path, ref) matrix ────────────────────────────────────

func TestDetectAssetsSourceExplicitLocalSnapshot(t *testing.T) {
	env := newDetectionEnv(t, "enterprise", "release/3.9.1.x", "/local/kong-ee", "/tmp/proj", "3.9.1.0")
	res := env.detectAssetsSource("local")
	if res.source != assets.SourceLocal {
		t.Fatalf("source = %q, want local", res.source)
	}
	if res.mode != assets.ModeSnapshot {
		t.Errorf("mode = %v, want snapshot", res.mode)
	}
}

func TestDetectAssetsSourceExplicitLocalLive(t *testing.T) {
	env := newDetectionEnv(t, "enterprise", "", "/local/kong-ee", "/tmp/proj", "3.9.1.0")
	res := env.detectAssetsSource("local")
	if res.source != assets.SourceLocal {
		t.Fatalf("source = %q, want local", res.source)
	}
	if res.mode != assets.ModeLive {
		t.Errorf("mode = %v, want live", res.mode)
	}
}

func TestDetectAssetsSourceExplicitLocalRemote(t *testing.T) {
	env := newDetectionEnv(t, "oss", "release/3.9.x", "", "/tmp/proj", "3.9.0")
	res := env.detectAssetsSource("local")
	if res.source != assets.SourceLocal {
		t.Fatalf("source = %q, want local", res.source)
	}
	if res.mode != assets.ModeRemote {
		t.Errorf("mode = %v, want remote", res.mode)
	}
}

func TestDetectAssetsSourceExplicitLocalAutoUsesSibling(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "my-plugin")
	kongEE := filepath.Join(tmp, "kong-ee")
	for _, d := range []string{projectDir, filepath.Join(kongEE, ".git")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	env := newDetectionEnv(t, "enterprise", "", "", projectDir, "3.9.1.0")
	res := env.detectAssetsSource("local")
	if res.source != assets.SourceLocal || res.mode != assets.ModeLive {
		t.Errorf("expected local:live, got source=%q mode=%v", res.source, res.mode)
	}
	if res.autoPath == "" {
		t.Errorf("expected autoPath to point at sibling kong-ee, got empty")
	}
}

func TestDetectAssetsSourceExplicitLocalAutoFallsBackToLiveWhenNoSibling(t *testing.T) {
	// No sibling exists; resolver still reports live, but with empty autoPath
	// so the caller can produce an actionable error at materialize time.
	env := newDetectionEnv(t, "enterprise", "", "", "/nonexistent/project", "3.9.1.0")
	res := env.detectAssetsSource("local")
	if res.mode != assets.ModeLive {
		t.Errorf("expected live mode, got %v", res.mode)
	}
	if res.autoPath != "" {
		t.Errorf("expected empty autoPath without sibling, got %q", res.autoPath)
	}
}

// ─── dev / dev-ee aliases ───────────────────────────────────────────────────

func TestDetectAssetsSourceDevAliasPicksLocal(t *testing.T) {
	env := newDetectionEnv(t, "oss", "", "", "/tmp/proj", versions.DevelopmentVersionAlias)
	res := env.detectAssetsSource("")
	if res.source != assets.SourceLocal {
		t.Errorf("dev alias should auto-pick local; got %q", res.source)
	}
}

func TestDetectAssetsSourceDevEEAliasPicksLocal(t *testing.T) {
	env := newDetectionEnv(t, "enterprise", "", "", "/tmp/proj", versions.DevelopmentEEVersionAlias)
	res := env.detectAssetsSource("")
	if res.source != assets.SourceLocal {
		t.Errorf("dev-ee alias should auto-pick local; got %q", res.source)
	}
}

// ─── implicit default (no source set, no dev alias) ─────────────────────────

func TestDetectAssetsSourceNonDevDefaultsToPongo(t *testing.T) {
	env := newDetectionEnv(t, "oss", "", "", "/tmp/proj", "3.9.0")
	res := env.detectAssetsSource("")
	if res.source != assets.SourcePongo {
		t.Errorf("non-dev OSS without local checkout should default to pongo; got %q", res.source)
	}
}

// ─── implicit auto-detect of sibling checkout (requires ref) ────────────────

func TestDetectAssetsSourceImplicitSiblingKongEEPromotesToLocal(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "my-plugin")
	kongEEDir := filepath.Join(tmp, "kong-ee")
	if err := os.MkdirAll(projectDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(kongEEDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}

	env := newDetectionEnv(t, "enterprise", "release/3.9.0.x", "", projectDir, "3.9.1.0")
	res := env.detectAssetsSource("")
	if res.source != assets.SourceLocal {
		t.Errorf("sibling kong-ee should auto-promote to local; got %q (reason=%q)", res.source, res.reason)
	}
	if res.mode != assets.ModeSnapshot {
		t.Errorf("implicit sibling promotion should be snapshot mode; got %v", res.mode)
	}
	if res.autoPath == "" {
		t.Errorf("expected detected checkout path to be returned, got empty string")
	}
	if env.cfg.Assets.Path != "" {
		t.Errorf("detectAssetsSource must not mutate cfg.Assets.Path; got %q", env.cfg.Assets.Path)
	}
}

func TestDetectAssetsSourceImplicitSiblingKongPromotesToLocalForOSS(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "my-plugin")
	kongDir := filepath.Join(tmp, "kong")
	for _, d := range []string{projectDir, filepath.Join(kongDir, ".git")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	env := newDetectionEnv(t, "oss", "release/3.9.x", "", projectDir, "3.9.0")
	res := env.detectAssetsSource("")
	if res.source != assets.SourceLocal || res.mode != assets.ModeSnapshot {
		t.Errorf("expected OSS sibling kong to promote to local:snapshot, got source=%q mode=%v", res.source, res.mode)
	}
}

func TestDetectAssetsSourceImplicitSkipsLocalWhenRefMissing(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "my-plugin")
	kongEEDir := filepath.Join(tmp, "kong-ee")
	for _, d := range []string{projectDir, filepath.Join(kongEEDir, ".git")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	env := newDetectionEnv(t, "enterprise", "", "", projectDir, "3.9.1.0")
	res := env.detectAssetsSource("")
	if res.source == assets.SourceLocal {
		t.Errorf("local must not be auto-picked without an explicit assets.ref; got %q", res.source)
	}
}

func TestDetectAssetsSourceEnvOverrideTakesPrecedence(t *testing.T) {
	tmp := t.TempDir()
	override := filepath.Join(tmp, "private-kong-ee")
	if err := os.MkdirAll(filepath.Join(override, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KODA_KONG_EE_SOURCE_DIR", override)

	env := newDetectionEnv(t, "enterprise", "release/3.9.0.x", "", "/nonexistent/project", "3.9.1.0")
	res := env.detectAssetsSource("")
	if res.source != assets.SourceLocal {
		t.Fatalf("env override should auto-promote to local; got %q", res.source)
	}
	wantPath, _ := filepath.Abs(override)
	if res.autoPath != wantPath {
		t.Errorf("expected autoPath = %q, got %q", wantPath, res.autoPath)
	}
}

func TestDetectAssetsSourceOSSEnvOverride(t *testing.T) {
	tmp := t.TempDir()
	override := filepath.Join(tmp, "private-kong")
	if err := os.MkdirAll(filepath.Join(override, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KODA_KONG_SOURCE_DIR", override)

	env := newDetectionEnv(t, "oss", "release/3.9.x", "", "/nonexistent/project", "3.9.0")
	res := env.detectAssetsSource("")
	if res.source != assets.SourceLocal {
		t.Fatalf("OSS env override should promote to local; got %q", res.source)
	}
	wantPath, _ := filepath.Abs(override)
	if res.autoPath != wantPath {
		t.Errorf("expected autoPath = %q, got %q", wantPath, res.autoPath)
	}
}

// ─── buildLocalProvider: dev alias + explicit live mode ─────────────────────

// newBuildLocalEnv creates an Environment wired for buildLocalProvider tests.
// revisionLabelFn is set to the provided stub so Docker is never called.
func newBuildLocalEnv(
	t *testing.T,
	kongVersion, edition string,
	revisionLabelFn func(context.Context, *dockerclient.Client, string) (string, error),
) *Environment {
	t.Helper()
	cfg := &config.ProjectConfig{}
	cfg.Gateway.Edition = edition
	return &Environment{
		kv:              &versions.KongVersion{Version: kongVersion},
		cfg:             cfg,
		cli:             nil, // must not be reached when live mode skips auto-pin
		revisionLabelFn: revisionLabelFn,
	}
}

// mustNotAutoPinFn returns a revisionLabelFn stub that fails the test if called.
func mustNotAutoPinFn(t *testing.T) func(context.Context, *dockerclient.Client, string) (string, error) {
	t.Helper()
	return func(_ context.Context, _ *dockerclient.Client, img string) (string, error) {
		t.Errorf("auto-pin must not be called in live mode (image=%q)", img)
		return "", nil
	}
}

// TestBuildLocalProviderDevAliasLiveModeSkipsAutoPinOSS reproduces the bug
// where --kong-version dev --assets local --assets-path ../kong was silently
// downgraded to snapshot mode because auto-pin fired unconditionally.
func TestBuildLocalProviderDevAliasLiveModeSkipsAutoPinOSS(t *testing.T) {
	env := newBuildLocalEnv(t, versions.DevelopmentVersionAlias, "oss", mustNotAutoPinFn(t))
	p, err := env.buildLocalProvider(context.Background(), nil, assets.ModeLive, "/tmp/kong")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p == nil {
		t.Fatal("expected a non-nil provider")
	}
}

// TestBuildLocalProviderDevEEAliasLiveModeSkipsAutoPinEE is the enterprise
// counterpart: --kong-version dev-ee --assets local --assets-path ../kong-ee.
func TestBuildLocalProviderDevEEAliasLiveModeSkipsAutoPinEE(t *testing.T) {
	env := newBuildLocalEnv(t, versions.DevelopmentEEVersionAlias, "enterprise", mustNotAutoPinFn(t))
	p, err := env.buildLocalProvider(context.Background(), nil, assets.ModeLive, "/tmp/kong-ee")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p == nil {
		t.Fatal("expected a non-nil provider")
	}
}
