package runtime

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/docker/docker/api/types/mount"
	"github.com/kong/koda/internal/trust"
)

// TestKongMountsIncludesSpecFixturesOverlay verifies that when the plugin has a
// spec/fixtures directory, a merged bind mount is added at /kong/spec/fixtures.
func TestKongMountsIncludesSpecFixturesOverlay(t *testing.T) {
	tmpDir := t.TempDir()
	specFixturesPath := filepath.Join(tmpDir, "spec", "fixtures")
	if err := os.MkdirAll(specFixturesPath, 0o755); err != nil {
		t.Fatalf("mkdir spec/fixtures: %v", err)
	}

	// assetsDir must be non-empty to trigger the assets block (and the overlay).
	assetsDir := t.TempDir()

	mounts := kongMountsFrom(tmpDir, true, assetsDir, "assets-vol", "runtime-vol", trust.TrustResolution{})

	var found *mount.Mount
	for i := range mounts {
		if mounts[i].Target == "/kong/spec/fixtures" {
			found = &mounts[i]
			break
		}
	}

	if found == nil {
		t.Fatal("spec/fixtures overlay mount not found")
	}
	if found.Type != mount.TypeBind {
		t.Errorf("mount type = %v, want TypeBind", found.Type)
	}
	if found.ReadOnly {
		t.Error("spec/fixtures mount should be read-write")
	}
}

// TestKongMountsSpecFixturesMergesKongAndPlugin verifies the merged directory
// contains entries from both the kong base fixtures and the plugin fixtures,
// with the plugin winning on conflict.
func TestKongMountsSpecFixturesMergesKongAndPlugin(t *testing.T) {
	tmpDir := t.TempDir()

	// Kong (assets) side fixtures.
	assetsDir := t.TempDir()
	kongFixtures := filepath.Join(assetsDir, "spec", "fixtures")
	if err := os.MkdirAll(kongFixtures, 0o755); err != nil {
		t.Fatalf("mkdir kong fixtures: %v", err)
	}
	if err := os.WriteFile(filepath.Join(kongFixtures, "kong_clustering.crt"), []byte("kong-cert"), 0o644); err != nil {
		t.Fatalf("write kong cert: %v", err)
	}
	if err := os.WriteFile(filepath.Join(kongFixtures, "shared.crt"), []byte("kong-shared"), 0o644); err != nil {
		t.Fatalf("write shared kong cert: %v", err)
	}

	// Plugin side fixtures.
	pluginFixtures := filepath.Join(tmpDir, "spec", "fixtures")
	if err := os.MkdirAll(pluginFixtures, 0o755); err != nil {
		t.Fatalf("mkdir plugin fixtures: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginFixtures, "client_example.com.crt"), []byte("plugin-cert"), 0o644); err != nil {
		t.Fatalf("write plugin cert: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginFixtures, "shared.crt"), []byte("plugin-shared"), 0o644); err != nil {
		t.Fatalf("write shared plugin cert: %v", err)
	}

	mounts := kongMountsFrom(tmpDir, true, assetsDir, "assets-vol", "runtime-vol", trust.TrustResolution{})

	var mergedDir string
	for _, m := range mounts {
		if m.Target == "/kong/spec/fixtures" {
			mergedDir = m.Source
			break
		}
	}
	if mergedDir == "" {
		t.Fatal("spec/fixtures overlay mount not found")
	}

	// Both kong and plugin entries should be accessible as real files in the merged dir.
	checkFile := func(name, wantContent string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(mergedDir, name))
		if err != nil {
			t.Errorf("file %s missing: %v", name, err)
			return
		}
		if string(got) != wantContent {
			t.Errorf("%s content = %q, want %q", name, got, wantContent)
		}
	}

	checkFile("kong_clustering.crt", "kong-cert")
	checkFile("client_example.com.crt", "plugin-cert")
	// Plugin wins on conflict.
	checkFile("shared.crt", "plugin-shared")
}

// TestKongMountsSkipsSpecFixturesOverlayWhenAbsent verifies that no overlay
// mount is added when the plugin has no spec/fixtures directory.
func TestKongMountsSkipsSpecFixturesOverlayWhenAbsent(t *testing.T) {
	tmpDir := t.TempDir()
	// no spec/fixtures created

	mounts := kongMountsFrom(tmpDir, true, "/assets/dir", "assets-vol", "runtime-vol", trust.TrustResolution{})

	for _, m := range mounts {
		if m.Target == "/kong/spec/fixtures" {
			t.Fatal("should not mount /kong/spec/fixtures when spec/fixtures does not exist in plugin")
		}
	}
}

// TestKongMountsSkipsSpecFixturesOverlayWithNoAssets verifies that the overlay
// is not added when assets are not materialized (/kong is not mounted).
func TestKongMountsSkipsSpecFixturesOverlayWithNoAssets(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, "spec", "fixtures"), 0o755); err != nil {
		t.Fatalf("mkdir spec/fixtures: %v", err)
	}

	// assetsDir="" means /kong is not mounted; overlay would be useless.
	mounts := kongMountsFrom(tmpDir, true, "", "assets-vol", "runtime-vol", trust.TrustResolution{})

	for _, m := range mounts {
		if m.Target == "/kong/spec/fixtures" {
			t.Fatal("should not mount /kong/spec/fixtures when assets are not materialized")
		}
	}
}
