package assets

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// writeTar produces a tar archive in memory containing each (name, content)
// pair. Directory entries are inferred and emitted as needed.
func writeTar(t *testing.T, entries map[string]string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range entries {
		hdr := &tar.Header{Name: name, Size: int64(len(content)), Mode: 0644, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("WriteHeader %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("Write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tw.Close: %v", err)
	}
	return &buf
}

func TestExtractTarAppliesSelectorAndStripsPrefix(t *testing.T) {
	dest := t.TempDir()

	src := writeTar(t, map[string]string{
		"kong-pongo-master/kong-versions/3.9.0/kong/Makefile":              "main",
		"kong-pongo-master/kong-versions/3.9.0/kong/spec/helpers.lua":      "spec-helpers",
		"kong-pongo-master/kong-versions/3.9.0/kong/spec/01-unit/foo.lua":  "should-skip",
		"kong-pongo-master/kong-versions/3.9.0/kong/spec-ee/helpers.lua":   "ee-helpers",
		"kong-pongo-master/kong-versions/3.9.0/kong/spec-ee/kong-api-tests/dropme.lua": "should-skip",
		"kong-pongo-master/kong-versions/3.9.0/kong/docs/index.md":         "unrelated",
		"kong-pongo-master/kong-versions/3.10.0/kong/Makefile":             "wrong-version",
	})

	count, err := ExtractTar(tar.NewReader(src), dest, StripPrefix("kong-pongo-master/kong-versions/3.9.0/kong/"), DefaultSelector())
	if err != nil {
		t.Fatalf("ExtractTar: %v", err)
	}
	if count != 3 {
		t.Errorf("wrote %d files, want 3", count)
	}

	mustExist := []string{"Makefile", "spec/helpers.lua", "spec-ee/helpers.lua"}
	for _, p := range mustExist {
		if _, err := os.Stat(filepath.Join(dest, p)); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
	mustMiss := []string{
		"spec/01-unit/foo.lua",
		"spec-ee/kong-api-tests/dropme.lua",
		"docs/index.md",
	}
	for _, p := range mustMiss {
		if _, err := os.Stat(filepath.Join(dest, p)); !os.IsNotExist(err) {
			t.Errorf("file %s should have been filtered, err=%v", p, err)
		}
	}
}

func TestExtractTarRejectsPathTraversal(t *testing.T) {
	dest := t.TempDir()
	src := writeTar(t, map[string]string{
		"prefix/spec/../../escape.lua": "evil",
	})
	count, err := ExtractTar(tar.NewReader(src), dest, StripPrefix("prefix/"), DefaultSelector())
	if err != nil {
		t.Fatalf("ExtractTar: %v", err)
	}
	if count != 0 {
		t.Errorf("wrote %d entries, want 0", count)
	}
}

func TestCopyTreeMirrorsAndFilters(t *testing.T) {
	src := t.TempDir()
	dest := t.TempDir()

	write := func(rel, content string) {
		full := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("Makefile", "main")
	write("spec/helpers.lua", "helpers")
	write("spec/01-unit/foo.lua", "should-skip")
	write("spec-ee/kong-api-tests/dropme.lua", "should-skip")
	write("docs/README.md", "ignored")

	count, err := CopyTree(src, dest, DefaultSelector())
	if err != nil {
		t.Fatalf("CopyTree: %v", err)
	}
	if count != 2 {
		t.Errorf("wrote %d, want 2", count)
	}
	if _, err := os.Stat(filepath.Join(dest, "Makefile")); err != nil {
		t.Error("Makefile missing")
	}
	if _, err := os.Stat(filepath.Join(dest, "spec/helpers.lua")); err != nil {
		t.Error("spec/helpers.lua missing")
	}
	if _, err := os.Stat(filepath.Join(dest, "spec/01-unit/foo.lua")); !os.IsNotExist(err) {
		t.Error("spec/01-unit/foo.lua should have been filtered")
	}
	if _, err := os.Stat(filepath.Join(dest, "docs")); !os.IsNotExist(err) {
		t.Error("docs/ should have been pruned")
	}
}

// TestExtractTarRejectsEscapingSymlinks asserts that ExtractTar drops symlink
// entries whose target would resolve outside destDir, defending against the
// classic tar-symlink-traversal pattern.
func TestExtractTarRejectsEscapingSymlinks(t *testing.T) {
	dest := t.TempDir()

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	// Absolute target: must be rejected.
	if err := tw.WriteHeader(&tar.Header{
		Name: "spec/abs", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink, Mode: 0777,
	}); err != nil {
		t.Fatal(err)
	}
	// Relative target escaping destDir: must be rejected.
	if err := tw.WriteHeader(&tar.Header{
		Name: "spec/escape", Linkname: "../../../etc/passwd", Typeflag: tar.TypeSymlink, Mode: 0777,
	}); err != nil {
		t.Fatal(err)
	}
	// Benign sibling link inside destDir: must be kept.
	if err := tw.WriteHeader(&tar.Header{
		Name: "spec/ok", Linkname: "helpers.lua", Typeflag: tar.TypeSymlink, Mode: 0777,
	}); err != nil {
		t.Fatal(err)
	}
	// A real file the benign link points at, so a follow-through write is
	// possible if our defense ever regresses.
	hdr := &tar.Header{Name: "spec/helpers.lua", Size: 1, Mode: 0644, Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	tw.Close()

	if _, err := ExtractTar(tar.NewReader(&buf), dest, StripPrefix(""), DefaultSelector()); err != nil {
		t.Fatalf("ExtractTar: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "spec/abs")); !os.IsNotExist(err) {
		t.Error("absolute symlink should have been dropped")
	}
	if _, err := os.Lstat(filepath.Join(dest, "spec/escape")); !os.IsNotExist(err) {
		t.Error("escaping relative symlink should have been dropped")
	}
	if _, err := os.Lstat(filepath.Join(dest, "spec/ok")); err != nil {
		t.Errorf("safe sibling symlink should be kept: %v", err)
	}
}
