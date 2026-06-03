package app

import (
	"os"
	"path/filepath"
	"testing"
)

// ── loadConfigWithFallback ───────────────────────────────────────────────────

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

func TestLoadConfigWithFallbackNoFallbackWhenDisabled(t *testing.T) {
	projectDir := t.TempDir()
	cwdDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwdDir, "koda.yaml"), []byte("version: \"2.0\"\nproject: \"from-cwd\"\n"), 0644); err != nil {
		t.Fatalf("write cwd koda.yaml: %v", err)
	}

	cfg, meta, err := loadConfigWithFallback(projectDir, cwdDir, false)
	if err != nil {
		t.Fatalf("loadConfigWithFallback: %v", err)
	}
	// allowFallback=false: should return default config (no file found)
	if meta.ConfigFileFound {
		t.Fatal("expected no config to be found when fallback is disabled")
	}
	_ = cfg
}

// ── parseAssetsShortcut ──────────────────────────────────────────────────────

func TestParseAssetsShortcutWithRef(t *testing.T) {
	src, ref, err := parseAssetsShortcut("pongo@master")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "pongo" || ref != "master" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestParseAssetsShortcutSourceOnly(t *testing.T) {
	src, ref, err := parseAssetsShortcut("registry")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "registry" || ref != "" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestParseAssetsShortcutEmpty(t *testing.T) {
	src, ref, err := parseAssetsShortcut("")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "" || ref != "" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestParseAssetsShortcutRejectsUnknownSource(t *testing.T) {
	if _, _, err := parseAssetsShortcut("dir"); err == nil {
		t.Error("expected unknown source 'dir' to be rejected")
	}
}
