//go:build integration
// +build integration

package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestKODAProjectFallbackRunThenUpKeepsMigrationsHealthy reproduces the
// KODA_PROJECT fallback scenario and asserts a second startup still succeeds.
func TestKODAProjectFallbackRunThenUpKeepsMigrationsHealthy(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test skipped in short mode")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skipf("docker is required for integration test: %v", err)
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	repoRoot := filepath.Clean(filepath.Join(cwd, "..", ".."))
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err != nil {
		t.Fatalf("repo root not found from %s: %v", cwd, err)
	}

	tmpRoot := t.TempDir()
	binPath := filepath.Join(tmpRoot, "koda")
	if out, err := runCmd(repoRoot, nil, "go", "build", "-o", binPath, "./cmd/koda"); err != nil {
		t.Fatalf("build koda failed: %v\n%s", err, out)
	}

	pluginDir := filepath.Join(tmpRoot, "plugin")
	if err := copyDir(filepath.Join(repoRoot, "fixtures", "cli-smoke-plugin"), pluginDir); err != nil {
		t.Fatalf("copy plugin fixture: %v", err)
	}
	if err := os.Remove(filepath.Join(pluginDir, "koda.yaml")); err != nil {
		t.Fatalf("remove plugin fixture koda.yaml: %v", err)
	}

	cfgDir := filepath.Join(tmpRoot, "cfg")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir cfg dir: %v", err)
	}

	licensePath := filepath.Join(repoRoot, "license.json")
	configPath := filepath.Join(cfgDir, "koda.yaml")
	configBody := strings.Join([]string{
		`version: "2.0"`,
		`project: "koda-regression-fallback"`,
		``,
		`gateway:`,
		`  version: "3.9.1.0"`,
		`  edition: "enterprise"`,
		fmt.Sprintf("  license_path: %q", licensePath),
		``,
		`services:`,
		`  postgres: true`,
		``,
		`plugins:`,
		`  - name: "koda-smoke"`,
		`    type: "lua"`,
		`    path: "."`,
		``,
		`test:`,
		`  spec_dir: "spec"`,
		``,
	}, "\n")
	if err := os.WriteFile(configPath, []byte(configBody), 0o644); err != nil {
		t.Fatalf("write fallback koda.yaml: %v", err)
	}

	env := []string{"KODA_PROJECT=" + pluginDir}
	t.Cleanup(func() {
		_, _ = runCmd(cfgDir, env, binPath, "down")
	})

	if out, err := runCmd(cfgDir, env, binPath, "run", "--", "--output=gtest", "spec/01-smoke_spec.lua"); err != nil {
		t.Fatalf("first koda run failed: %v\n%s", err, out)
	}
	if out, err := runCmd(cfgDir, env, binPath, "up"); err != nil {
		t.Fatalf("koda up after run failed: %v\n%s", err, out)
	}
}

func runCmd(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}
