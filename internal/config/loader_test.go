package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRejectsLegacyCustomServiceList(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(projectDir, "koda.yaml")
	configText := `version: "2.0"
services:
  custom:
    - name: "opa"
      image: "openpolicyagent/opa:latest"
      mounts:
        - source: "spec/opa/fixture.rego"
          target: "/fixture.rego"
          read_only: true
`
	if err := os.WriteFile(configPath, []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, _, err := Load(projectDir)
	if err == nil {
		t.Fatal("expected legacy list syntax to fail")
	}
	if !strings.Contains(err.Error(), "services.custom list syntax is no longer supported") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLoadSupportsComposeLikeCustomServiceMap(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(projectDir, "koda.yaml")
	configText := "version: \"2.0\"\n" +
		"services:\n" +
		"  custom:\n" +
		"    ocspserver:\n" +
		"      hostname: \"ocspserver\"\n" +
		"      build: \"${KODA_PROJECT}/spec/fixtures/ocsp-responder-docker\"\n" +
		"      volumes:\n" +
		"        - \"${KODA_PROJECT}/spec/fixtures/ocsp-responder-docker/certificates:/data:ro\"\n" +
		"      restart: \"on-failure\"\n" +
		"      stop_signal: \"SIGKILL\"\n" +
		"      ports:\n" +
		"        - \"2560:2560\"\n" +
		"        - \"10080:10080\"\n" +
		"      networks:\n" +
		"        - \"${NETWORK_NAME}\"\n"
	if err := os.WriteFile(configPath, []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, _, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	rawService, ok := cfg.Services.CustomCompose["ocspserver"].(map[string]any)
	if !ok {
		t.Fatalf("expected raw compose service for ocspserver, got %#v", cfg.Services.CustomCompose)
	}
	if rawService["hostname"] != "ocspserver" {
		t.Fatalf("unexpected hostname %#v", rawService["hostname"])
	}
	if rawService["restart"] != "on-failure" {
		t.Fatalf("unexpected restart %#v", rawService["restart"])
	}
	if rawService["stop_signal"] != "SIGKILL" {
		t.Fatalf("unexpected stop_signal %#v", rawService["stop_signal"])
	}
	buildValue, ok := rawService["build"].(string)
	if !ok || buildValue != "${KODA_PROJECT}/spec/fixtures/ocsp-responder-docker" {
		t.Fatalf("unexpected build value %#v", rawService["build"])
	}
	ports, ok := rawService["ports"].([]any)
	if !ok || len(ports) != 2 {
		t.Fatalf("unexpected ports: %#v", rawService["ports"])
	}
	networks, ok := rawService["networks"].([]any)
	if !ok || len(networks) != 1 || networks[0] != "${NETWORK_NAME}" {
		t.Fatalf("unexpected networks: %#v", rawService["networks"])
	}
}

func TestLoadParsesAssetsSection(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(projectDir, "koda.yaml")
	configText := `version: "2.0"
assets: "pongo@master"
assets_path: ./vendor/kong
`
	if err := os.WriteFile(configPath, []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, _, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AssetsShortcut != "pongo@master" {
		t.Errorf("assets = %q, want pongo@master", cfg.AssetsShortcut)
	}
	if cfg.Assets.Source != "pongo" {
		t.Errorf("assets normalized source = %q, want pongo", cfg.Assets.Source)
	}
	if cfg.Assets.Ref != "master" {
		t.Errorf("assets normalized ref = %q, want master", cfg.Assets.Ref)
	}
	if cfg.AssetsPath != "./vendor/kong" {
		t.Errorf("assets_path = %q, want ./vendor/kong", cfg.AssetsPath)
	}
	if cfg.Assets.Path != "./vendor/kong" {
		t.Errorf("normalized assets path = %q, want ./vendor/kong", cfg.Assets.Path)
	}
}

func TestLoadRejectsNestedAssetsMapping(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(projectDir, "koda.yaml")
	configText := `version: "2.0"
assets:
  use: pongo@master
  path: ./vendor/kong
`
	if err := os.WriteFile(configPath, []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, _, err := Load(projectDir)
	if err == nil {
		t.Fatal("expected nested assets mapping to fail")
	}
	if !strings.Contains(err.Error(), "top-level assets: <source>[@<ref>] and assets_path") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLoadDefaultAssetsSourceIsEmpty(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "koda.yaml"), []byte(`version: "2.0"`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AssetsShortcut != "" {
		t.Errorf("expected default assets empty, got %q", cfg.AssetsShortcut)
	}
	if cfg.Assets.Source != "" {
		t.Errorf("expected default source empty (resolver picks default), got %q", cfg.Assets.Source)
	}
}

func TestApplyAssetsFlagsOverridesConfig(t *testing.T) {
	cfg := &ProjectConfig{Assets: AssetsConfig{Use: "registry", Source: "registry", Path: "./old"}}

	if err := ApplyAssetsFlags(cfg, "pongo@master", "./new"); err != nil {
		t.Fatalf("ApplyAssetsFlags: %v", err)
	}

	if cfg.Assets.Use != "pongo@master" {
		t.Errorf("Use = %q, want pongo@master", cfg.Assets.Use)
	}
	if cfg.Assets.Source != "pongo" {
		t.Errorf("Source = %q, want pongo", cfg.Assets.Source)
	}
	if cfg.Assets.Ref != "master" {
		t.Errorf("Ref = %q, want master", cfg.Assets.Ref)
	}
	if cfg.Assets.Path != "./new" {
		t.Errorf("Path = %q, want ./new", cfg.Assets.Path)
	}
}

func TestApplyAssetsFlagsPreservesUnsetFlags(t *testing.T) {
	cfg := &ProjectConfig{Assets: AssetsConfig{Use: "registry", Source: "registry", Ref: "abc123", Path: "./vendor"}}

	if err := ApplyAssetsFlags(cfg, "", ""); err != nil {
		t.Fatalf("ApplyAssetsFlags: %v", err)
	}

	if cfg.Assets.Use != "registry" {
		t.Errorf("Use mutated to %q", cfg.Assets.Use)
	}
	if cfg.Assets.Source != "registry" {
		t.Errorf("Source mutated to %q", cfg.Assets.Source)
	}
	if cfg.Assets.Ref != "abc123" {
		t.Errorf("Ref mutated to %q", cfg.Assets.Ref)
	}
	if cfg.Assets.Path != "./vendor" {
		t.Errorf("Path mutated to %q", cfg.Assets.Path)
	}
}

func TestApplyAssetsFlagsAppliesPathOnlyOverride(t *testing.T) {
	cfg := &ProjectConfig{Assets: AssetsConfig{Use: "local@old", Source: "local", Ref: "old", Path: "./old"}}

	if err := ApplyAssetsFlags(cfg, "", "./new"); err != nil {
		t.Fatalf("ApplyAssetsFlags: %v", err)
	}

	if cfg.Assets.Use != "local@old" {
		t.Errorf("Use mutated to %q", cfg.Assets.Use)
	}
	if cfg.Assets.Source != "local" {
		t.Errorf("Source mutated to %q", cfg.Assets.Source)
	}
	if cfg.Assets.Ref != "old" {
		t.Errorf("Ref mutated to %q", cfg.Assets.Ref)
	}
	if cfg.Assets.Path != "./new" {
		t.Errorf("Path = %q, want ./new", cfg.Assets.Path)
	}
}

func TestApplyAssetsFlagsRejectsInvalidUse(t *testing.T) {
	cfg := &ProjectConfig{}
	if err := ApplyAssetsFlags(cfg, "dir", ""); err == nil {
		t.Fatal("expected invalid assets.use to fail")
	}
}

func TestValidateAssetsSourceAcceptsCanonicalValues(t *testing.T) {
	for _, src := range []string{"registry", "pongo", "local", "REGISTRY", "Local"} {
		if err := ValidateAssetsSource(src); err != nil {
			t.Errorf("ValidateAssetsSource(%q) returned %v", src, err)
		}
	}
}

func TestValidateAssetsSourceAcceptsEmpty(t *testing.T) {
	if err := ValidateAssetsSource(""); err != nil {
		t.Errorf("empty should be allowed (runtime fills default), got %v", err)
	}
}

func TestValidateAssetsSourceRejectsLegacyAndUnknown(t *testing.T) {
	for _, src := range []string{"local-kong", "local-kong-ee", "dir", "junk"} {
		if err := ValidateAssetsSource(src); err == nil {
			t.Errorf("ValidateAssetsSource(%q) accepted a value it should reject", src)
		}
	}
}

func TestParseAssetsShortcutEmpty(t *testing.T) {
	src, ref, err := ParseAssetsShortcut("")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if src != "" || ref != "" {
		t.Errorf("expected empty result, got (%q, %q)", src, ref)
	}
}

func TestParseAssetsShortcutSourceOnly(t *testing.T) {
	src, ref, err := ParseAssetsShortcut("pongo")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "pongo" || ref != "" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestParseAssetsShortcutSourceAndRef(t *testing.T) {
	src, ref, err := ParseAssetsShortcut("local@release/3.9.1.x")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "local" || ref != "release/3.9.1.x" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestParseAssetsShortcutLowercasesSource(t *testing.T) {
	src, _, err := ParseAssetsShortcut("Pongo@master")
	if err != nil || src != "pongo" {
		t.Errorf("expected lowercase pongo, got %q (err=%v)", src, err)
	}
}

func TestParseAssetsShortcutRejectsEmptySource(t *testing.T) {
	if _, _, err := ParseAssetsShortcut("@master"); err == nil {
		t.Error("expected error for missing source before '@'")
	}
}

func TestParseAssetsShortcutRejectsTrailingAt(t *testing.T) {
	if _, _, err := ParseAssetsShortcut("pongo@"); err == nil {
		t.Error("expected error for empty ref after '@'")
	}
}

func TestParseAssetsShortcutRejectsUnknownSource(t *testing.T) {
	if _, _, err := ParseAssetsShortcut("dir@master"); err == nil {
		t.Error("expected error for retired source 'dir'")
	}
}

func TestLoadParsesComposeFiles(t *testing.T) {
	projectDir := t.TempDir()

	// Write two stub compose files that the loader must stat.
	f1 := filepath.Join(projectDir, "services", "a.yml")
	f2 := filepath.Join(projectDir, "services", "b.yml")
	if err := os.MkdirAll(filepath.Dir(f1), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	for _, p := range []string{f1, f2} {
		if err := os.WriteFile(p, []byte("services: {}\n"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}

	configText := "version: \"2.0\"\nservices:\n  compose_files:\n    - ./services/a.yml\n    - ./services/b.yml\n"
	if err := os.WriteFile(filepath.Join(projectDir, "koda.yaml"), []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, _, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Services.ComposeFiles) != 2 {
		t.Fatalf("expected 2 compose files, got %d: %v", len(cfg.Services.ComposeFiles), cfg.Services.ComposeFiles)
	}
	if cfg.Services.ComposeFiles[0] != f1 {
		t.Errorf("ComposeFiles[0] = %q, want %q", cfg.Services.ComposeFiles[0], f1)
	}
	if cfg.Services.ComposeFiles[1] != f2 {
		t.Errorf("ComposeFiles[1] = %q, want %q", cfg.Services.ComposeFiles[1], f2)
	}
}

func TestLoadRejectsComposeFileNotFound(t *testing.T) {
	projectDir := t.TempDir()
	configText := "version: \"2.0\"\nservices:\n  compose_files:\n    - ./missing.yml\n"
	if err := os.WriteFile(filepath.Join(projectDir, "koda.yaml"), []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, _, err := Load(projectDir)
	if err == nil {
		t.Fatal("expected missing compose file to fail")
	}
	if !strings.Contains(err.Error(), "file not found") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLoadRejectsComposeFilesNotAList(t *testing.T) {
	projectDir := t.TempDir()
	configText := "version: \"2.0\"\nservices:\n  compose_files: \"not-a-list\"\n"
	if err := os.WriteFile(filepath.Join(projectDir, "koda.yaml"), []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, _, err := Load(projectDir)
	if err == nil {
		t.Fatal("expected non-list compose_files to fail")
	}
	if !strings.Contains(err.Error(), "must be a list") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLoadComposeFilesCoexistsWithCustom(t *testing.T) {
	projectDir := t.TempDir()

	extFile := filepath.Join(projectDir, "extra.yml")
	if err := os.WriteFile(extFile, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	configText := "version: \"2.0\"\nservices:\n  compose_files:\n    - ./extra.yml\n  custom:\n    sidecar:\n      image: nginx:alpine\n"
	if err := os.WriteFile(filepath.Join(projectDir, "koda.yaml"), []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, _, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Services.ComposeFiles) != 1 {
		t.Fatalf("expected 1 compose file, got %d", len(cfg.Services.ComposeFiles))
	}
	if _, ok := cfg.Services.CustomCompose["sidecar"]; !ok {
		t.Fatalf("expected inline custom service 'sidecar' to be parsed")
	}
}

func TestLoadRejectsDirectServicesEntry(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(projectDir, "koda.yaml")
	configText := `version: "2.0"
services:
  postgres: false
  ocspserver:
    image: "nginx:alpine"
    environment:
      FOO: "bar"
`
	if err := os.WriteFile(configPath, []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, _, err := Load(projectDir)
	if err == nil {
		t.Fatal("expected direct services entry to fail")
	}
	if !strings.Contains(err.Error(), "define custom services under services.custom.<name>") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLoadParsesCustomCACert(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(projectDir, "koda.yaml")
	configText := `version: "2.0"
runtime:
  custom_ca_cert: "/etc/ssl/certs/custom-ca.pem"
`
	if err := os.WriteFile(configPath, []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, _, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Runtime.CustomCACert != "/etc/ssl/certs/custom-ca.pem" {
		t.Errorf("custom_ca_cert = %q, want /etc/ssl/certs/custom-ca.pem", cfg.Runtime.CustomCACert)
	}
}

func TestApplyFlagsOverridesCustomCACert(t *testing.T) {
	cfg := &ProjectConfig{
		Runtime: RuntimeConfig{CustomCACert: "/old/path/ca.pem"},
	}

	ApplyFlags(cfg, "", "", "", "/new/path/ca.pem", 0)

	if cfg.Runtime.CustomCACert != "/new/path/ca.pem" {
		t.Errorf("custom_ca_cert = %q, want /new/path/ca.pem", cfg.Runtime.CustomCACert)
	}
}

func TestApplyFlagsPreservesCustomCACertWhenEmpty(t *testing.T) {
	cfg := &ProjectConfig{
		Runtime: RuntimeConfig{CustomCACert: "/existing/ca.pem"},
	}

	ApplyFlags(cfg, "", "", "", "", 0)

	if cfg.Runtime.CustomCACert != "/existing/ca.pem" {
		t.Errorf("custom_ca_cert mutated to %q", cfg.Runtime.CustomCACert)
	}
}
