package runtime

import (
	"context"
	"testing"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

// newDetectionEnv builds a minimal Environment suitable for unit tests that
// exercise detection or image-name helpers. Docker / network state is not touched.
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
	p, err := env.buildLocalProvider(nil, assets.Resolution{Mode: assets.ModeLive, Path: "/tmp/kong"})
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
	p, err := env.buildLocalProvider(nil, assets.Resolution{Mode: assets.ModeLive, Path: "/tmp/kong-ee"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p == nil {
		t.Fatal("expected a non-nil provider")
	}
}
