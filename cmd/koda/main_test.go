package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kong/koda/internal/config"
)

type stubBuildAssetsValidator struct {
	called bool
	err    error
}

func (s *stubBuildAssetsValidator) PrepareAssets(_ context.Context) error {
	s.called = true
	return s.err
}

func TestInferEditionFromVersionSpec(t *testing.T) {
	tests := []struct {
		name    string
		spec    string
		edition string
	}{
		{name: "three-part exact is oss", spec: "3.9.0", edition: "oss"},
		{name: "three-part wildcard is oss", spec: "3.9.x", edition: "oss"},
		{name: "four-part exact is enterprise", spec: "3.9.1.2", edition: "enterprise"},
		{name: "four-part wildcard is enterprise", spec: "3.9.1.x", edition: "enterprise"},
		{name: "dev is oss", spec: "dev", edition: "oss"},
		{name: "dev-ee is enterprise", spec: "dev-ee", edition: "enterprise"},
		{name: "latest defaults to oss", spec: "latest", edition: "oss"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := inferEditionFromVersionSpec(test.spec); got != test.edition {
				t.Fatalf("expected %q for %q, got %q", test.edition, test.spec, got)
			}
		})
	}
}

func TestLoadConfigWithFallbackUsesCurrentDirectoryConfig(t *testing.T) {
	projectDir := t.TempDir()
	cwdDir := t.TempDir()
	configPath := filepath.Join(cwdDir, "koda.yaml")
	content := []byte("version: \"2.0\"\nproject: \"from-cwd\"\n")
	if err := os.WriteFile(configPath, content, 0644); err != nil {
		t.Fatalf("write koda.yaml: %v", err)
	}

	cfg, meta, err := loadConfigWithFallback(projectDir, cwdDir, true)
	if err != nil {
		t.Fatalf("loadConfigWithFallback: %v", err)
	}
	if !meta.ConfigFileFound {
		t.Fatal("expected fallback config to be found")
	}
	if meta.ConfigFilePath != configPath {
		t.Fatalf("expected config path %q, got %q", configPath, meta.ConfigFilePath)
	}
	if cfg.Project != "from-cwd" {
		t.Fatalf("expected cwd config to be loaded, got project %q", cfg.Project)
	}
}

func TestFindVersionsDirUsesFallbackConfigDirectory(t *testing.T) {
	repoRoot := t.TempDir()
	projectDir := filepath.Join(t.TempDir(), "plugin")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(projectDir): %v", err)
	}
	versionsDir := filepath.Join(repoRoot, "versions")
	if err := os.MkdirAll(versionsDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(versionsDir): %v", err)
	}
	configPath := filepath.Join(repoRoot, "koda.yaml")
	if err := os.WriteFile(configPath, []byte("version: \"2.0\"\ngateway:\n  version: \"3.9.1.2\"\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(koda.yaml): %v", err)
	}

	_, meta, err := loadConfigWithFallback(projectDir, repoRoot, true)
	if err != nil {
		t.Fatalf("loadConfigWithFallback: %v", err)
	}

	got, err := findVersionsDir(versionsDiscoveryRoot(projectDir, meta))
	if err != nil {
		t.Fatalf("findVersionsDir: %v", err)
	}
	if got != versionsDir {
		t.Fatalf("versions dir = %q, want %q", got, versionsDir)
	}
}

func TestVersionsDiscoveryRootFallsBackToProjectPathWithoutConfig(t *testing.T) {
	projectDir := t.TempDir()
	if got := versionsDiscoveryRoot(projectDir, config.LoadMetadata{}); got != projectDir {
		t.Fatalf("versionsDiscoveryRoot = %q, want %q", got, projectDir)
	}
}

func TestResolveAssetsFlagInputsShortcutAlone(t *testing.T) {
	src, ref, err := resolveAssetsFlagInputs("pongo@master")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "pongo" || ref != "master" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestResolveAssetsFlagInputsShortcutSourceOnly(t *testing.T) {
	src, ref, err := resolveAssetsFlagInputs("registry")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "registry" || ref != "" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestResolveAssetsFlagInputsEmptyShortcut(t *testing.T) {
	src, ref, err := resolveAssetsFlagInputs("")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "" || ref != "" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestResolveAssetsFlagInputsRejectsUnknownSource(t *testing.T) {
	if _, _, err := resolveAssetsFlagInputs("dir"); err == nil {
		t.Error("expected unknown source 'dir' to be rejected")
	}
}

func TestValidateAssetsForBuildCallsPrepareAssets(t *testing.T) {
	stub := &stubBuildAssetsValidator{}
	if err := validateAssetsForBuild(context.Background(), stub); err != nil {
		t.Fatalf("validateAssetsForBuild: %v", err)
	}
	if !stub.called {
		t.Fatal("expected PrepareAssets to be called")
	}
}

func TestValidateAssetsForBuildWrapsError(t *testing.T) {
	stub := &stubBuildAssetsValidator{err: errors.New("download kong-pongo 3.9.1.x: status 404 Not Found")}
	err := validateAssetsForBuild(context.Background(), stub)
	if err == nil {
		t.Fatal("expected validateAssetsForBuild to fail")
	}
	if !strings.Contains(err.Error(), "validating test assets") {
		t.Fatalf("expected wrapped error, got %v", err)
	}
}

func TestTailCommandOutputReturnsContentWhenPresent(t *testing.T) {
	got := tailCommandOutput("hello\n", defaultTailFile, false)
	if got != "hello\n" {
		t.Fatalf("tailCommandOutput returned %q, want original content", got)
	}
}

func TestTailCommandOutputReportsEmptyContent(t *testing.T) {
	got := tailCommandOutput("", defaultTailFile, false)
	if !strings.Contains(got, "No content yet from "+defaultTailFile) {
		t.Fatalf("expected empty-tail notice, got %q", got)
	}
}

func TestTailCommandOutputSuppressesNoticeInFollowMode(t *testing.T) {
	got := tailCommandOutput("", defaultTailFile, true)
	if got != "" {
		t.Fatalf("follow mode should not emit empty-tail notice, got %q", got)
	}
}

func TestValidateGatewayLicenseContentAcceptsLicenseObject(t *testing.T) {
	err := validateGatewayLicenseContent(`{"license":{"payload":"test"}}`)
	if err != nil {
		t.Fatalf("validateGatewayLicenseContent: %v", err)
	}
}

func TestValidateGatewayLicenseContentRejectsInvalidJSON(t *testing.T) {
	err := validateGatewayLicenseContent(`{"license":`)
	if err == nil {
		t.Fatal("expected invalid JSON to fail")
	}
}

func TestValidateGatewayLicenseContentRejectsMissingLicenseField(t *testing.T) {
	err := validateGatewayLicenseContent(`{"payload":"test"}`)
	if err == nil {
		t.Fatal("expected missing license field to fail")
	}
}

func TestInspectGatewayLicenseUsesLicensePath(t *testing.T) {
	licensePath := filepath.Join(t.TempDir(), "license.json")
	if err := os.WriteFile(licensePath, []byte(`{"license":{"payload":"test"}}`), 0644); err != nil {
		t.Fatal(err)
	}

	status, err := inspectGatewayLicense(&config.ProjectConfig{Gateway: config.GatewayConfig{LicensePath: licensePath}})
	if err != nil {
		t.Fatalf("inspectGatewayLicense: %v", err)
	}
	if !strings.Contains(status.Source, "gateway.license_path") {
		t.Fatalf("expected license_path source, got %q", status.Source)
	}
}

func TestInspectGatewayLicenseRejectsInvalidLicensePathContent(t *testing.T) {
	licensePath := filepath.Join(t.TempDir(), "license.json")
	if err := os.WriteFile(licensePath, []byte(`not-json`), 0644); err != nil {
		t.Fatal(err)
	}

	_, err := inspectGatewayLicense(&config.ProjectConfig{Gateway: config.GatewayConfig{LicensePath: licensePath}})
	if err == nil {
		t.Fatal("expected invalid license_path content to fail")
	}
}

func TestLoadConfigWithFallbackPrefersProjectConfig(t *testing.T) {
	projectDir := t.TempDir()
	cwdDir := t.TempDir()
	projectConfigPath := filepath.Join(projectDir, "koda.yaml")
	if err := os.WriteFile(projectConfigPath, []byte("version: \"2.0\"\nproject: \"from-project\"\n"), 0644); err != nil {
		t.Fatalf("write project koda.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cwdDir, "koda.yaml"), []byte("version: \"2.0\"\nproject: \"from-cwd\"\n"), 0644); err != nil {
		t.Fatalf("write cwd koda.yaml: %v", err)
	}

	cfg, meta, err := loadConfigWithFallback(projectDir, cwdDir, true)
	if err != nil {
		t.Fatalf("loadConfigWithFallback: %v", err)
	}
	if !meta.ConfigFileFound {
		t.Fatal("expected project config to be found")
	}
	if meta.ConfigFilePath != projectConfigPath {
		t.Fatalf("expected project config path %q, got %q", projectConfigPath, meta.ConfigFilePath)
	}
	if cfg.Project != "from-project" {
		t.Fatalf("expected project config to win, got project %q", cfg.Project)
	}
}
