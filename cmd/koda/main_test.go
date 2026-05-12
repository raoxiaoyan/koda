package main

import (
	"os"
	"path/filepath"
	"testing"
)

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

func TestResolveAssetsFlagInputsShortcutAlone(t *testing.T) {
	src, ref, err := resolveAssetsFlagInputs("pongo@master", "", "")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "pongo" || ref != "master" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestResolveAssetsFlagInputsLongFormAlone(t *testing.T) {
	src, ref, err := resolveAssetsFlagInputs("", "registry", "")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "registry" || ref != "" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestResolveAssetsFlagInputsLongRefWithoutSource(t *testing.T) {
	// CI users sometimes pass only --assets-ref so the koda.yaml source wins
	// but the ref is overridden from a commit SHA.
	src, ref, err := resolveAssetsFlagInputs("", "", "abc123")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "" || ref != "abc123" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestResolveAssetsFlagInputsShortcutWithLongRefWhenShortcutHasNoRef(t *testing.T) {
	src, ref, err := resolveAssetsFlagInputs("local", "", "abc123")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if src != "local" || ref != "abc123" {
		t.Errorf("got (%q, %q)", src, ref)
	}
}

func TestResolveAssetsFlagInputsRejectsBothShortcutAndLongSource(t *testing.T) {
	if _, _, err := resolveAssetsFlagInputs("pongo", "registry", ""); err == nil {
		t.Error("expected mutex error for --assets vs --assets-source")
	}
}

func TestResolveAssetsFlagInputsRejectsShortcutRefWithLongRef(t *testing.T) {
	if _, _, err := resolveAssetsFlagInputs("pongo@master", "", "other"); err == nil {
		t.Error("expected mutex error for --assets <s>@<r> vs --assets-ref")
	}
}

func TestResolveAssetsFlagInputsRejectsUnknownSource(t *testing.T) {
	if _, _, err := resolveAssetsFlagInputs("dir", "", ""); err == nil {
		t.Error("expected unknown source 'dir' to be rejected")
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
