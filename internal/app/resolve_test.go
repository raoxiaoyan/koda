package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kong/koda/internal/config"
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

func TestResolveVersionsDirUsesConfigDirectoryFallback(t *testing.T) {
	projectDir := t.TempDir()
	configDir := t.TempDir()
	versionsDir := filepath.Join(configDir, "versions")
	if err := os.MkdirAll(versionsDir, 0755); err != nil {
		t.Fatalf("mkdir versions: %v", err)
	}
	configPath := filepath.Join(configDir, "koda.yaml")
	if err := os.WriteFile(configPath, []byte("version: \"2.0\"\n"), 0644); err != nil {
		t.Fatalf("write koda.yaml: %v", err)
	}

	got := resolveVersionsDir(&config.ProjectConfig{}, projectDir, configPath)
	if got != versionsDir {
		t.Fatalf("resolveVersionsDir = %q, want %q", got, versionsDir)
	}
}

func TestResolveVersionsDirPrefersConfigDirectoryOverProjectRoot(t *testing.T) {
	projectDir := t.TempDir()
	projectVersionsDir := filepath.Join(projectDir, "versions")
	if err := os.MkdirAll(projectVersionsDir, 0755); err != nil {
		t.Fatalf("mkdir project versions: %v", err)
	}

	configDir := t.TempDir()
	configVersionsDir := filepath.Join(configDir, "versions")
	if err := os.MkdirAll(configVersionsDir, 0755); err != nil {
		t.Fatalf("mkdir config versions: %v", err)
	}
	configPath := filepath.Join(configDir, "koda.yaml")
	if err := os.WriteFile(configPath, []byte("version: \"2.0\"\n"), 0644); err != nil {
		t.Fatalf("write koda.yaml: %v", err)
	}

	got := resolveVersionsDir(&config.ProjectConfig{}, projectDir, configPath)
	if got != configVersionsDir {
		t.Fatalf("resolveVersionsDir = %q, want %q", got, configVersionsDir)
	}
}

func TestResolveWithKODAProjectUsesFallbackConfigVersionsDir(t *testing.T) {
	projectDir := t.TempDir()
	projectVersionsDir := filepath.Join(projectDir, "versions")
	if err := os.MkdirAll(projectVersionsDir, 0755); err != nil {
		t.Fatalf("mkdir project versions: %v", err)
	}
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "koda.yaml")
	versionsDir := filepath.Join(configDir, "versions")

	if err := os.MkdirAll(versionsDir, 0755); err != nil {
		t.Fatalf("mkdir versions: %v", err)
	}
	if err := os.WriteFile(configPath, []byte("version: \"2.0\"\ngateway:\n  version: \"3.9.1.0\"\n"), 0644); err != nil {
		t.Fatalf("write koda.yaml: %v", err)
	}

	prevWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(configDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(prevWD)
	})
	t.Setenv("KODA_PROJECT", projectDir)

	rc, meta, err := Resolve(Flags{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if rc.ProjectRoot != projectDir {
		t.Fatalf("ProjectRoot = %q, want %q", rc.ProjectRoot, projectDir)
	}
	wantInfo, err := os.Stat(configPath)
	if err != nil {
		t.Fatalf("stat want config: %v", err)
	}
	gotInfo, err := os.Stat(rc.ConfigFile)
	if err != nil {
		t.Fatalf("stat got config: %v", err)
	}
	if !os.SameFile(wantInfo, gotInfo) {
		t.Fatalf("ConfigFile = %q, want same file as %q", rc.ConfigFile, configPath)
	}
	wantVersionsInfo, err := os.Stat(versionsDir)
	if err != nil {
		t.Fatalf("stat want versions dir: %v", err)
	}
	gotVersionsInfo, err := os.Stat(rc.VersionsDir)
	if err != nil {
		t.Fatalf("stat got versions dir: %v", err)
	}
	if !os.SameFile(wantVersionsInfo, gotVersionsInfo) {
		t.Fatalf("VersionsDir = %q, want same directory as %q", rc.VersionsDir, versionsDir)
	}
	if !meta.configMeta.ConfigFileFound {
		t.Fatal("expected fallback config to be found")
	}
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
