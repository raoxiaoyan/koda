package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveConfigUsesCurrentDirectoryFallback(t *testing.T) {
	projectDir := t.TempDir()
	cwdDir := t.TempDir()
	configPath := filepath.Join(cwdDir, "koda.yaml")
	writeFile(t, configPath, "version: \"2.0\"\nproject: \"from-cwd\"\n")

	resolved, err := ResolveConfig(ResolveInput{
		EnvProject: projectDir,
		Cwd:        cwdDir,
		VersionsDirFinder: func(string) (string, error) {
			return "", errNotFound{}
		},
	})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if !resolved.ConfigMeta.ConfigFileFound {
		t.Fatal("expected fallback config to be found")
	}
	if resolved.ConfigMeta.ConfigFilePath != configPath {
		t.Fatalf("config path = %q, want %q", resolved.ConfigMeta.ConfigFilePath, configPath)
	}
	if resolved.Config.Project != "from-cwd" {
		t.Fatalf("project = %q, want from-cwd", resolved.Config.Project)
	}
}

func TestResolveConfigAppliesEnvCustomCACertWhenFlagEmpty(t *testing.T) {
	projectDir := t.TempDir()
	writeFile(t, filepath.Join(projectDir, "koda.yaml"), "version: \"2.0\"\n")

	resolved, err := ResolveConfig(ResolveInput{
		FlagProject:     projectDir,
		EnvCustomCACert: "/tmp/test-ca.pem",
		VersionsDirFinder: func(string) (string, error) {
			return "", errNotFound{}
		},
	})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if resolved.Config.Runtime.CustomCACert != "/tmp/test-ca.pem" {
		t.Fatalf("custom_ca_cert = %q, want /tmp/test-ca.pem", resolved.Config.Runtime.CustomCACert)
	}
}

func TestResolveConfigUsesKodaVersionsDirBeforeFinder(t *testing.T) {
	projectDir := t.TempDir()
	versionsDir := filepath.Join(t.TempDir(), "versions")
	writeFile(t, filepath.Join(projectDir, "koda.yaml"), "version: \"2.0\"\nkoda_versions_dir: \""+versionsDir+"\"\n")

	finderCalled := false
	resolved, err := ResolveConfig(ResolveInput{
		FlagProject: projectDir,
		VersionsDirFinder: func(string) (string, error) {
			finderCalled = true
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if finderCalled {
		t.Fatal("versions dir finder should not be called when koda_versions_dir is set")
	}
	if resolved.VersionsDir != versionsDir {
		t.Fatalf("versions dir = %q, want %q", resolved.VersionsDir, versionsDir)
	}
}

type errNotFound struct{}

func (errNotFound) Error() string { return "not found" }

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}
