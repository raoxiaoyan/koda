package assets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEntryDirIsKongVersionScoped(t *testing.T) {
	c := NewCacheAt(t.TempDir())
	d := Descriptor{Source: SourcePongo, KongVersion: "3.9.0", Ref: "master@abc"}

	got := c.EntryDir(d)
	want := filepath.Join(c.Root(), "3.9.0", "pongo", "master-abc")
	if got != want {
		t.Errorf("EntryDir = %q, want %q", got, want)
	}

	if !strings.HasSuffix(c.KongDir(d), filepath.Join("master-abc", "kong")) {
		t.Errorf("KongDir = %q", c.KongDir(d))
	}
}

func TestEntryDirSanitisesUnsafeChars(t *testing.T) {
	c := NewCacheAt(t.TempDir())
	d := Descriptor{Source: SourceLocal, KongVersion: "dev/master", Ref: "feature/foo@v1"}
	dir := c.EntryDir(d)
	for _, char := range []string{"/", "\\", " ", "*", "?", "<", ">", "|"} {
		seg := filepath.Base(dir)
		if strings.Contains(seg, char) && char != string(filepath.Separator) {
			t.Errorf("EntryDir segment %q contained unsafe char %q", seg, char)
		}
	}
}

func TestPrepareCreatesEmptyKongDir(t *testing.T) {
	c := NewCacheAt(t.TempDir())
	d := Descriptor{Source: SourcePongo, KongVersion: "3.9.0", Ref: "master"}

	// Seed with stale content to verify Prepare wipes.
	stale := filepath.Join(c.KongDir(d), "stale.lua")
	if err := os.MkdirAll(filepath.Dir(stale), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	kongDir, err := c.Prepare(d)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if kongDir != c.KongDir(d) {
		t.Errorf("Prepare returned %q, want %q", kongDir, c.KongDir(d))
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale file still present: err=%v", err)
	}
	if c.Has(d) {
		t.Error("Has should be false before WriteMeta")
	}
}

func TestWriteMetaThenHas(t *testing.T) {
	c := NewCacheAt(t.TempDir())
	d := Descriptor{Source: SourcePongo, KongVersion: "3.9.0", Ref: "master"}

	kongDir, err := c.Prepare(d)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := os.WriteFile(filepath.Join(kongDir, "Makefile"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteMeta(d); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	if !c.Has(d) {
		t.Error("Has = false after WriteMeta")
	}

	entries, err := c.ListEntries()
	if err != nil {
		t.Fatalf("ListEntries: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	if entries[0].Descriptor != d {
		t.Errorf("descriptor = %+v, want %+v", entries[0].Descriptor, d)
	}
	if entries[0].Meta.SizeBytes != int64(len("hello")) {
		t.Errorf("SizeBytes = %d, want %d", entries[0].Meta.SizeBytes, len("hello"))
	}
}

func TestClearEntriesByKongVersion(t *testing.T) {
	c := NewCacheAt(t.TempDir())
	d390 := Descriptor{Source: SourcePongo, KongVersion: "3.9.0", Ref: "master"}
	d3140 := Descriptor{Source: SourcePongo, KongVersion: "3.14.0", Ref: "master"}
	d390registry := Descriptor{Source: SourceRegistry, KongVersion: "3.9.0", Ref: ""}

	for _, d := range []Descriptor{d390, d3140, d390registry} {
		if _, err := c.Prepare(d); err != nil {
			t.Fatal(err)
		}
		if err := c.WriteMeta(d); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := c.ClearEntries(Filter{KongVersion: "3.9.0"})
	if err != nil {
		t.Fatalf("ClearEntries: %v", err)
	}
	if len(removed) != 2 {
		t.Errorf("removed %d, want 2", len(removed))
	}
	if c.Has(d390) || c.Has(d390registry) {
		t.Error("3.9.0 entries should be gone")
	}
	if !c.Has(d3140) {
		t.Error("3.14.0 entry should remain")
	}
}

func TestClearEntriesBySource(t *testing.T) {
	c := NewCacheAt(t.TempDir())
	dPongo := Descriptor{Source: SourcePongo, KongVersion: "3.9.0", Ref: "master"}
	dReg := Descriptor{Source: SourceRegistry, KongVersion: "3.9.0", Ref: ""}
	for _, d := range []Descriptor{dPongo, dReg} {
		if _, err := c.Prepare(d); err != nil {
			t.Fatal(err)
		}
		if err := c.WriteMeta(d); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := c.ClearEntries(Filter{Source: SourceRegistry})
	if err != nil {
		t.Fatalf("ClearEntries: %v", err)
	}
	if len(removed) != 1 || removed[0].Descriptor.Source != SourceRegistry {
		t.Errorf("unexpected removed: %+v", removed)
	}
	if c.Has(dReg) {
		t.Error("registry entry should be gone")
	}
	if !c.Has(dPongo) {
		t.Error("pongo entry should remain")
	}
}

func TestClearEntriesAllPrunesEmptyDirs(t *testing.T) {
	root := t.TempDir()
	c := NewCacheAt(root)
	d := Descriptor{Source: SourcePongo, KongVersion: "3.9.0", Ref: "master"}
	if _, err := c.Prepare(d); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteMeta(d); err != nil {
		t.Fatal(err)
	}

	if _, err := c.ClearEntries(Filter{}); err != nil {
		t.Fatalf("ClearEntries: %v", err)
	}
	// Cache root may still exist but inner version/source/ scaffolding should be gone.
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("expected empty cache root, got entries: %v", entries)
	}
}

func TestFilterMatches(t *testing.T) {
	d := Descriptor{Source: SourcePongo, KongVersion: "3.9.0", Ref: "master"}
	cases := []struct {
		f    Filter
		want bool
	}{
		{Filter{}, true},
		{Filter{KongVersion: "3.9.0"}, true},
		{Filter{KongVersion: "3.14.0"}, false},
		{Filter{Source: SourcePongo}, true},
		{Filter{Source: SourceRegistry}, false},
		{Filter{KongVersion: "3.9.0", Source: SourcePongo}, true},
		{Filter{KongVersion: "3.9.0", Source: SourceRegistry}, false},
	}
	for _, c := range cases {
		if got := c.f.Matches(d); got != c.want {
			t.Errorf("Filter%+v.Matches() = %v, want %v", c.f, got, c.want)
		}
	}
}

func TestDefaultCacheRootRespectsEnv(t *testing.T) {
	t.Setenv("KODA_CACHE_DIR", filepath.Join(t.TempDir(), "custom"))
	root, err := DefaultCacheRoot()
	if err != nil {
		t.Fatalf("DefaultCacheRoot: %v", err)
	}
	if !strings.HasSuffix(root, filepath.Join("custom", "assets")) {
		t.Errorf("root = %q does not end with custom/assets", root)
	}
}

func TestDefaultCacheRootNormalizesRelativeXDGCacheHome(t *testing.T) {
	t.Setenv("KODA_CACHE_DIR", "")
	t.Setenv("LOCALAPPDATA", "")

	cwd := t.TempDir()
	prevWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(cwd); err != nil {
		t.Fatalf("Chdir(%q): %v", cwd, err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(prevWD); err != nil {
			t.Fatalf("restoring working directory: %v", err)
		}
	})

	t.Setenv("XDG_CACHE_HOME", filepath.Join("relative", "cache"))

	root, err := DefaultCacheRoot()
	if err != nil {
		t.Fatalf("DefaultCacheRoot: %v", err)
	}

	wantBase, err := filepath.Abs(filepath.Join("relative", "cache"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	want := filepath.Join(wantBase, "koda", "assets")
	if root != want {
		t.Errorf("root = %q, want %q", root, want)
	}
}

func TestAbsPathFromEnvNormalizesRelativePath(t *testing.T) {
	cwd := t.TempDir()
	prevWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(cwd); err != nil {
		t.Fatalf("Chdir(%q): %v", cwd, err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(prevWD); err != nil {
			t.Fatalf("restoring working directory: %v", err)
		}
	})

	relative := filepath.Join("relative", "cache")
	want, err := filepath.Abs(relative)
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}

	for _, envName := range []string{"XDG_CACHE_HOME", "LOCALAPPDATA"} {
		got, err := absPathFromEnv(envName, relative)
		if err != nil {
			t.Fatalf("absPathFromEnv(%q): %v", envName, err)
		}
		if got != want {
			t.Errorf("absPathFromEnv(%q) = %q, want %q", envName, got, want)
		}
	}
}

func TestDescriptorString(t *testing.T) {
	d := Descriptor{Source: SourcePongo, KongVersion: "3.9.0", Ref: "master"}
	if got := d.String(); got != "pongo@3.9.0#master" {
		t.Errorf("String = %q", got)
	}
	d2 := Descriptor{Source: SourceRegistry, KongVersion: "3.9.0"}
	if got := d2.String(); got != "registry@3.9.0" {
		t.Errorf("String = %q", got)
	}
}
