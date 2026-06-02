package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubBuildAssetsValidator struct {
	called bool
	err    error
}

func (s *stubBuildAssetsValidator) PrepareAssets(_ context.Context) error {
	s.called = true
	return s.err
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
