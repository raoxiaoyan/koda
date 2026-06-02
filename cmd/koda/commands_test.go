package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kong/koda/internal/buildinfo"
)

func TestNewRootCmdRegistersCoreCommands(t *testing.T) {
	root := newRootCmd()

	for _, name := range []string{"up", "run", "down", "exec", "tail", "test", "doctor", "build", "cache", "init", "version"} {
		if _, _, err := root.Find([]string{name}); err != nil {
			t.Fatalf("expected root command %q to be registered: %v", name, err)
		}
	}
}

func TestNewVersionCmdPrintsBuildInfo(t *testing.T) {
	cmd := newVersionCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	text := out.String()
	if !strings.Contains(text, "koda "+buildinfo.Version) {
		t.Fatalf("expected version output, got:\n%s", text)
	}
	if !strings.Contains(text, buildinfo.Description) {
		t.Fatalf("expected description output, got:\n%s", text)
	}
}

func TestNewInitCmdCreatesScaffold(t *testing.T) {
	projectDir := t.TempDir()
	gitignorePath := filepath.Join(projectDir, ".gitignore")
	if err := os.WriteFile(gitignorePath, []byte("node_modules/\n"), 0o644); err != nil {
		t.Fatalf("WriteFile .gitignore: %v", err)
	}

	prevProject := flagProject
	flagProject = projectDir
	t.Cleanup(func() {
		flagProject = prevProject
	})

	cmd := newInitCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	configPath := filepath.Join(projectDir, "koda.yaml")
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("expected koda.yaml to exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, "spec")); err != nil {
		t.Fatalf("expected spec dir to exist: %v", err)
	}
	gitignore, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("ReadFile .gitignore: %v", err)
	}
	if !strings.Contains(string(gitignore), ".koda/vendor/") {
		t.Fatalf("expected .gitignore to include .koda/vendor/, got:\n%s", string(gitignore))
	}
}

func TestNewTailCmdRejectsConflictingFileInputs(t *testing.T) {
	cmd := newTailCmd()
	cmd.SetArgs([]string{"--file", "/kong/custom.log", "/kong/error.log"})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected conflicting file inputs to fail")
	}
	if !strings.Contains(err.Error(), "specify the tail file either as a positional argument or with --file") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestNewRunCmdParsesAutoUpFlag(t *testing.T) {
	cmd := newRunCmd()

	flag := cmd.Flags().Lookup("auto-up")
	if flag == nil {
		t.Fatal("expected --auto-up flag to exist")
	}
	if flag.DefValue != "true" {
		t.Fatalf("expected --auto-up default true, got %q", flag.DefValue)
	}

	if err := cmd.ParseFlags([]string{"--auto-up=false"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	autoUp, err := cmd.Flags().GetBool("auto-up")
	if err != nil {
		t.Fatalf("GetBool: %v", err)
	}
	if autoUp {
		t.Fatal("expected --auto-up=false to parse as false")
	}
}

func TestNewBuildCmdParsesForceAndNoCacheFlags(t *testing.T) {
	cmd := newBuildCmd()

	forceFlag := cmd.Flags().Lookup("force")
	if forceFlag == nil {
		t.Fatal("expected --force flag to exist")
	}
	if forceFlag.Shorthand != "f" {
		t.Fatalf("expected --force shorthand -f, got %q", forceFlag.Shorthand)
	}
	if forceFlag.DefValue != "false" {
		t.Fatalf("expected --force default false, got %q", forceFlag.DefValue)
	}

	noCacheFlag := cmd.Flags().Lookup("no-cache")
	if noCacheFlag == nil {
		t.Fatal("expected --no-cache flag to exist")
	}
	if noCacheFlag.DefValue != "false" {
		t.Fatalf("expected --no-cache default false, got %q", noCacheFlag.DefValue)
	}

	if err := cmd.ParseFlags([]string{"-f", "--no-cache"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	force, err := cmd.Flags().GetBool("force")
	if err != nil {
		t.Fatalf("GetBool force: %v", err)
	}
	if !force {
		t.Fatal("expected -f to parse as true")
	}

	noCache, err := cmd.Flags().GetBool("no-cache")
	if err != nil {
		t.Fatalf("GetBool no-cache: %v", err)
	}
	if !noCache {
		t.Fatal("expected --no-cache to parse as true")
	}
}

func TestNewMatrixCmdParsesModeAndMatrixFlags(t *testing.T) {
	matrixCmd := newMatrixCmd()
	runCmd, _, err := matrixCmd.Find([]string{"run"})
	if err != nil {
		t.Fatalf("Find run subcommand: %v", err)
	}

	matrixFlag := runCmd.Flags().Lookup("matrix")
	if matrixFlag == nil {
		t.Fatal("expected --matrix flag to exist")
	}
	if matrixFlag.DefValue != "false" {
		t.Fatalf("expected --matrix default false, got %q", matrixFlag.DefValue)
	}

	modeFlag := runCmd.Flags().Lookup("mode")
	if modeFlag == nil {
		t.Fatal("expected --mode flag to exist")
	}
	if modeFlag.DefValue != "parallel" {
		t.Fatalf("expected --mode default parallel, got %q", modeFlag.DefValue)
	}

	if err := runCmd.ParseFlags([]string{"--matrix", "--mode=serial"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	matrixEnabled, err := runCmd.Flags().GetBool("matrix")
	if err != nil {
		t.Fatalf("GetBool matrix: %v", err)
	}
	if !matrixEnabled {
		t.Fatal("expected --matrix to parse as true")
	}

	mode, err := runCmd.Flags().GetString("mode")
	if err != nil {
		t.Fatalf("GetString mode: %v", err)
	}
	if mode != "serial" {
		t.Fatalf("expected --mode=serial, got %q", mode)
	}
}

func TestNewShellCmdRegistersShellAlias(t *testing.T) {
	cmd := newShellCmd()

	if cmd.Name() != "exec" {
		t.Fatalf("expected command name exec, got %q", cmd.Name())
	}
	if !cmd.HasAlias("shell") {
		t.Fatal("expected exec command to expose shell alias")
	}

	root := newRootCmd()
	resolved, _, err := root.Find([]string{"shell"})
	if err != nil {
		t.Fatalf("expected root to resolve shell alias: %v", err)
	}
	if resolved.Name() != "exec" {
		t.Fatalf("expected shell alias to resolve to exec, got %q", resolved.Name())
	}
}
