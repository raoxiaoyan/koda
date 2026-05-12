package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kong/koda/internal/assets"
)

// seedCacheEntry writes a minimal cache entry under root so list/clear flows
// have something to operate on. It returns the descriptor and the path to the
// materialized kong/ subdirectory.
func seedCacheEntry(t *testing.T, root string, d assets.Descriptor) string {
	t.Helper()
	cache := assets.NewCacheAt(root)
	kongDir, err := cache.Prepare(d)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := os.WriteFile(filepath.Join(kongDir, "README"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	if err := cache.WriteMeta(d); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	return kongDir
}

func withCacheRoot(t *testing.T, root string) {
	t.Helper()
	t.Setenv("KODA_CACHE_DIR", root)
}

func TestCacheListShowsSeededEntries(t *testing.T) {
	root := t.TempDir()
	withCacheRoot(t, root)

	d := assets.Descriptor{Source: assets.SourceRegistry, KongVersion: "3.9.0", Ref: ""}
	seedCacheEntry(t, filepath.Join(root, "assets"), d)

	cmd := newCacheCmd()
	cmd.SetArgs([]string{"list"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	text := out.String()
	if !strings.Contains(text, "3.9.0") || !strings.Contains(text, "registry") {
		t.Fatalf("list output missing seeded entry, got:\n%s", text)
	}
}

func TestCacheListReportsEmptyCache(t *testing.T) {
	root := t.TempDir()
	withCacheRoot(t, root)

	cmd := newCacheCmd()
	cmd.SetArgs([]string{"list"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !strings.Contains(out.String(), "(empty)") {
		t.Fatalf("expected (empty) marker, got:\n%s", out.String())
	}
}

func TestCacheClearRemovesAllWithYes(t *testing.T) {
	root := t.TempDir()
	withCacheRoot(t, root)
	assetsRoot := filepath.Join(root, "assets")

	d1 := assets.Descriptor{Source: assets.SourceRegistry, KongVersion: "3.9.0"}
	d2 := assets.Descriptor{Source: assets.SourcePongo, KongVersion: "3.10.0", Ref: "master"}
	seedCacheEntry(t, assetsRoot, d1)
	seedCacheEntry(t, assetsRoot, d2)

	cmd := newCacheCmd()
	cmd.SetArgs([]string{"clear", "--yes"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !strings.Contains(out.String(), "Cleared 2 entries") {
		t.Fatalf("expected clear-2 summary, got:\n%s", out.String())
	}

	// Verify the cache is actually empty.
	entries, err := assets.NewCacheAt(assetsRoot).ListEntries()
	if err != nil {
		t.Fatalf("ListEntries: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected cache empty, got %d entries", len(entries))
	}
}

func TestCacheClearAppliesKongVersionFilter(t *testing.T) {
	root := t.TempDir()
	withCacheRoot(t, root)
	assetsRoot := filepath.Join(root, "assets")

	keep := assets.Descriptor{Source: assets.SourceRegistry, KongVersion: "3.9.0"}
	drop := assets.Descriptor{Source: assets.SourceRegistry, KongVersion: "3.10.0"}
	seedCacheEntry(t, assetsRoot, keep)
	seedCacheEntry(t, assetsRoot, drop)

	cmd := newCacheCmd()
	cmd.SetArgs([]string{"clear", "--yes", "--kong-version", "3.10.0"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}

	entries, err := assets.NewCacheAt(assetsRoot).ListEntries()
	if err != nil {
		t.Fatalf("ListEntries: %v", err)
	}
	if len(entries) != 1 || entries[0].Descriptor.KongVersion != "3.9.0" {
		t.Fatalf("expected only 3.9.0 to survive, got %+v", entries)
	}
}

func TestCacheClearRejectsInvalidSource(t *testing.T) {
	root := t.TempDir()
	withCacheRoot(t, root)

	cmd := newCacheCmd()
	cmd.SetArgs([]string{"clear", "--yes", "--source", "not-a-source"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error for invalid --source")
	}
	if !strings.Contains(err.Error(), "invalid --source") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCachePathPrintsRoot(t *testing.T) {
	root := t.TempDir()
	withCacheRoot(t, root)

	cmd := newCacheCmd()
	cmd.SetArgs([]string{"path"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	want := filepath.Join(root, "assets")
	if got := strings.TrimSpace(out.String()); got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
}

func TestConfirmAcceptsTrimmedAndCasedAnswers(t *testing.T) {
	cases := map[string]bool{
		"y":         true,
		"Y":         true,
		"yes":       true,
		"YES":       true,
		" y\r\n":    true,
		"Yes":       true,
		"":          false,
		"n":         false,
		"no":        false,
		"maybe":     false,
	}
	for input, want := range cases {
		var out bytes.Buffer
		got := confirm(&out, strings.NewReader(input+"\n"), "ok? ")
		if got != want {
			t.Errorf("confirm(%q) = %v, want %v", input, got, want)
		}
	}
}
