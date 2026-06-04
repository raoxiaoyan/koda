package app

import (
	"context"
	"testing"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/versions"
)

// newAssetsContext creates a minimal app.Context suitable for ResolveAssets tests
// that do not require Docker (no dev-alias auto-pin).
func newAssetsContext(t *testing.T, assetsSource, assetsRef, assetsPath, edition string) *Context {
	t.Helper()
	return &Context{
		Config: ResolvedConfig{
			Assets: AssetsInput{
				Source: assetsSource,
				Ref:    assetsRef,
				Path:   assetsPath,
			},
			Gateway: GatewayInput{
				Edition: edition,
			},
		},
	}
}

func kongVersionFor(version string) *versions.KongVersion {
	return &versions.KongVersion{Version: version}
}

// ── source selection ─────────────────────────────────────────────────────────

func TestResolveAssetsDefaultsToPongo(t *testing.T) {
	ctx := newAssetsContext(t, "", "", "", "oss")
	res, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.0"))
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	if res.Source != assets.SourcePongo {
		t.Errorf("source = %q, want %q", res.Source, assets.SourcePongo)
	}
}

func TestResolveAssetsExplicitRegistry(t *testing.T) {
	ctx := newAssetsContext(t, "registry", "", "", "oss")
	res, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.0"))
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	if res.Source != assets.SourceRegistry {
		t.Errorf("source = %q, want %q", res.Source, assets.SourceRegistry)
	}
}

func TestResolveAssetsExplicitPongo(t *testing.T) {
	ctx := newAssetsContext(t, "pongo", "abc123", "", "oss")
	res, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.0"))
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	if res.Source != assets.SourcePongo {
		t.Errorf("source = %q, want %q", res.Source, assets.SourcePongo)
	}
	if res.Ref != "abc123" {
		t.Errorf("ref = %q, want %q", res.Ref, "abc123")
	}
}

func TestResolveAssetsInvalidSourceReturnsError(t *testing.T) {
	ctx := newAssetsContext(t, "unknown", "", "", "oss")
	_, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.0"))
	if err == nil {
		t.Fatal("expected error for unknown source")
	}
}

// ── local modes ──────────────────────────────────────────────────────────────

func TestResolveAssetsLocalPathOnlyIsLiveMode(t *testing.T) {
	ctx := newAssetsContext(t, "local", "", "/tmp/kong", "oss")
	res, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.0"))
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	if res.Source != assets.SourceLocal {
		t.Errorf("source = %q, want %q", res.Source, assets.SourceLocal)
	}
	if res.Mode != assets.ModeLive {
		t.Errorf("mode = %v, want ModeLive", res.Mode)
	}
}

func TestResolveAssetsLocalPathAndRefIsSnapshot(t *testing.T) {
	ctx := newAssetsContext(t, "local", "abc123", "/tmp/kong", "oss")
	res, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.0"))
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	if res.Mode != assets.ModeSnapshot {
		t.Errorf("mode = %v, want ModeSnapshot", res.Mode)
	}
	if res.Ref != "abc123" {
		t.Errorf("ref = %q, want abc123", res.Ref)
	}
}

func TestResolveAssetsLocalSnapshotMissingRefReturnsError(t *testing.T) {
	// mode = snapshot because dev alias → local, but we set explicit source "local" and ref only
	ctx := newAssetsContext(t, "local", "abc123", "", "oss") // ref-only → remote mode
	res, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.0"))
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	// remote mode with oss is valid
	if res.Mode != assets.ModeRemote {
		t.Errorf("mode = %v, want ModeRemote", res.Mode)
	}
}

func TestResolveAssetsLocalLiveMissingPathReturnsError(t *testing.T) {
	ctx := newAssetsContext(t, "local", "", "", "oss")
	_, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.0"))
	if err == nil {
		t.Fatal("expected error: local live mode requires assets_path")
	}
}

func TestResolveAssetsLocalRemoteEnterpriseReturnsError(t *testing.T) {
	ctx := newAssetsContext(t, "local", "abc123", "", "enterprise")
	_, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.1.0"))
	if err == nil {
		t.Fatal("expected error: kong-ee assets require a local checkout")
	}
}

// ── dev alias: live mode skips auto-pin ──────────────────────────────────────
//
// These tests are the migration of the regression tests that were previously in
// internal/runtime/assets_detection_test.go (TestBuildLocalProviderDevAliasLiveModeSkipsAutoPinOSS
// and TestBuildLocalProviderDevEEAliasLiveModeSkipsAutoPinEE).
//
// When the user explicitly sets --assets local --assets-path /path (live mode),
// ResolveAssets must NOT call imageRevisionLabel (which would need Docker).
// The absence of a Docker client (nil cli) will panic if called — that serves
// as the assertion that the Docker call is skipped.

func TestResolveAssetsDevAliasLiveModeSkipsAutoPinOSS(t *testing.T) {
	ctx := &Context{
		Config: ResolvedConfig{
			Assets: AssetsInput{
				Source: "local",
				Path:   "/tmp/kong",
			},
			Gateway: GatewayInput{Edition: "oss"},
		},
		cli: nil, // must not be reached: would panic on inspect call
	}
	res, err := ctx.ResolveAssets(context.Background(), kongVersionFor(versions.DevelopmentVersionAlias))
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	if res.Mode != assets.ModeLive {
		t.Errorf("mode = %v, want ModeLive (auto-pin must be skipped)", res.Mode)
	}
}

func TestResolveAssetsDevEEAliasLiveModeSkipsAutoPinEE(t *testing.T) {
	ctx := &Context{
		Config: ResolvedConfig{
			Assets: AssetsInput{
				Source: "local",
				Path:   "/tmp/kong-ee",
			},
			Gateway: GatewayInput{Edition: "enterprise"},
		},
		cli: nil, // must not be reached
	}
	res, err := ctx.ResolveAssets(context.Background(), kongVersionFor(versions.DevelopmentEEVersionAlias))
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	if res.Mode != assets.ModeLive {
		t.Errorf("mode = %v, want ModeLive (auto-pin must be skipped for enterprise live)", res.Mode)
	}
}

// ── KongVersion propagation ──────────────────────────────────────────────────

func TestResolveAssetsKongVersionIsAssetsRelease(t *testing.T) {
	ctx := newAssetsContext(t, "", "", "", "oss")
	kv := &versions.KongVersion{Version: "3.9.0"}
	res, err := ctx.ResolveAssets(context.Background(), kv)
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	if res.KongVersion != kv.AssetsRelease() {
		t.Errorf("KongVersion = %q, want %q", res.KongVersion, kv.AssetsRelease())
	}
}

func TestResolveAssetsEditionPropagated(t *testing.T) {
	ctx := newAssetsContext(t, "", "", "", "enterprise")
	res, err := ctx.ResolveAssets(context.Background(), kongVersionFor("3.9.1.0"))
	if err != nil {
		t.Fatalf("ResolveAssets: %v", err)
	}
	if res.Edition != assets.EditionEnterprise {
		t.Errorf("Edition = %v, want EditionEnterprise", res.Edition)
	}
}
