package assets

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveUsesAutoDetectedPath(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "my-plugin")
	kongDir := filepath.Join(tmp, "kong")
	for _, d := range []string{projectDir, filepath.Join(kongDir, ".git")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	resolved := Resolve(ResolveInput{
		Source:      "local",
		Edition:     EditionOSS,
		ProjectPath: projectDir,
	})
	if resolved.Path == "" {
		t.Fatal("expected auto-detected path")
	}
	if resolved.Mode != ModeLive {
		t.Fatalf("mode = %v, want live", resolved.Mode)
	}
}

func TestResolveAutopinsDevRevisionOutsideLiveMode(t *testing.T) {
	resolved := Resolve(ResolveInput{
		IsDevAlias:               true,
		Edition:                  EditionOSS,
		DevelopmentImageRevision: "abc123",
	})
	if resolved.Source != SourceLocal {
		t.Fatalf("source = %q, want local", resolved.Source)
	}
	if resolved.Mode != ModeSnapshot {
		t.Fatalf("mode = %v, want snapshot", resolved.Mode)
	}
	if resolved.Ref != "abc123" {
		t.Fatalf("ref = %q, want abc123", resolved.Ref)
	}
}

func TestResolveDoesNotAutopinLiveMode(t *testing.T) {
	resolved := Resolve(ResolveInput{
		Source:                   "local",
		Path:                     "/tmp/kong",
		Edition:                  EditionOSS,
		DevelopmentImageRevision: "abc123",
	})
	if resolved.Mode != ModeLive {
		t.Fatalf("mode = %v, want live", resolved.Mode)
	}
	if resolved.Ref != "" {
		t.Fatalf("ref = %q, want empty", resolved.Ref)
	}
}
