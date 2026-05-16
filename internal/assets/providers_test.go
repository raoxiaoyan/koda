package assets

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gzipTar(t *testing.T, entries map[string]string) io.ReadCloser {
	t.Helper()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	for name, content := range entries {
		hdr := &tar.Header{Name: name, Size: int64(len(content)), Mode: 0644, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	if _, err := gw.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return io.NopCloser(bytes.NewReader(gz.Bytes()))
}

func rawTar(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range entries {
		hdr := &tar.Header{Name: name, Size: int64(len(content)), Mode: 0644, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// ───────────────────────────── PongoProvider ─────────────────────────────

func TestPongoProviderMaterialize(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	p := NewPongoProvider(cache, "3.9.0", "master")
	p.fetcher = func(_ context.Context, ref string) (io.ReadCloser, error) {
		if ref != "master" {
			t.Errorf("fetcher called with ref=%q", ref)
		}
		return gzipTar(t, map[string]string{
			"kong-pongo-master/kong-versions/3.9.0/kong/Makefile":             "main",
			"kong-pongo-master/kong-versions/3.9.0/kong/spec/helpers.lua":     "spec",
			"kong-pongo-master/kong-versions/3.9.0/kong/spec/01-unit/foo.lua": "skip",
			"kong-pongo-master/kong-versions/3.10.0/kong/Makefile":            "wrong",
			"kong-pongo-master/README.md":                                     "ignore",
		}), nil
	}

	dir, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Makefile")); err != nil {
		t.Errorf("Makefile missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "spec/helpers.lua")); err != nil {
		t.Errorf("spec/helpers.lua missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "spec/01-unit/foo.lua")); !os.IsNotExist(err) {
		t.Errorf("spec/01-unit/foo.lua should be filtered")
	}
	if !cache.Has(p.Describe()) {
		t.Error("cache.Has = false after Materialize")
	}
}

func TestPongoProviderCacheHitNoFetch(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	p := NewPongoProvider(cache, "3.9.0", "master")

	kongDir, err := cache.Prepare(p.Describe())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kongDir, "Makefile"), []byte("hi"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := cache.WriteMeta(p.Describe()); err != nil {
		t.Fatal(err)
	}

	calls := 0
	p.fetcher = func(_ context.Context, _ string) (io.ReadCloser, error) {
		calls++
		return nil, nil
	}

	dir, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if calls != 0 {
		t.Errorf("fetcher called %d times on cache hit", calls)
	}
	if dir != cache.KongDir(p.Describe()) {
		t.Errorf("dir = %q", dir)
	}
}

func TestPongoProviderRejectsEmptyArchive(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	p := NewPongoProvider(cache, "9.9.9", "master")
	p.fetcher = func(_ context.Context, _ string) (io.ReadCloser, error) {
		return gzipTar(t, map[string]string{
			"kong-pongo-master/README.md": "no kong-versions entry",
		}), nil
	}
	if _, err := p.Materialize(context.Background()); err == nil {
		t.Error("expected error for missing kong-versions entry")
	}
}

// ─────────────────────────── LocalProvider: snapshot ───────────────────────

func TestLocalProviderSnapshotUsesGitArchive(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	p := NewLocalProvider(cache, "dev", EditionOSS, ModeSnapshot, "abc123", "/fake/kong")

	raw := rawTar(t, map[string]string{
		"Makefile":             "main",
		"bin/busted":           "wrapper",
		"spec/helpers.lua":     "spec",
		"spec/01-unit/foo.lua": "skip",
		"docs/index.md":        "skip",
	})

	p.gitArchive = func(_ context.Context, dir, ref string) (io.ReadCloser, error) {
		if dir != "/fake/kong" || ref != "abc123" {
			t.Errorf("gitArchive called with (%q, %q)", dir, ref)
		}
		return io.NopCloser(bytes.NewReader(raw)), nil
	}

	dir, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	for _, name := range []string{"Makefile", "bin/busted", "spec/helpers.lua"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "spec/01-unit/foo.lua")); !os.IsNotExist(err) {
		t.Error("01-unit should be filtered")
	}
	if _, err := os.Stat(filepath.Join(dir, "docs")); !os.IsNotExist(err) {
		t.Error("docs/ should be filtered")
	}
	if !cache.Has(p.Describe()) {
		t.Error("snapshot did not persist cache meta")
	}
}

func TestLocalProviderSnapshotRequiresPathAndRef(t *testing.T) {
	cache := NewCacheAt(t.TempDir())

	tests := []struct {
		name string
		ref  string
		path string
	}{
		{"missing ref", "", "/fake/kong"},
		{"missing path", "abc", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := NewLocalProvider(cache, "dev", EditionOSS, ModeSnapshot, tc.ref, tc.path)
			if _, err := p.Materialize(context.Background()); err == nil {
				t.Errorf("expected error when %s", tc.name)
			}
		})
	}
}

// ───────────────────────────── LocalProvider: remote ─────────────────────────

func TestLocalProviderRemoteOSSPullsCodeload(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	p := NewLocalProvider(cache, "dev", EditionOSS, ModeRemote, "abc", "")
	p.archiveFetcher = func(_ context.Context, repo, ref string) (io.ReadCloser, error) {
		if repo != "kong" || ref != "abc" {
			t.Errorf("archiveFetcher called with (%q, %q)", repo, ref)
		}
		return gzipTar(t, map[string]string{
			"kong-abc/Makefile":         "main",
			"kong-abc/spec/helpers.lua": "spec",
		}), nil
	}

	dir, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Makefile")); err != nil {
		t.Error("Makefile missing")
	}
}

func TestLocalProviderRemoteEnterpriseErrorsFast(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	p := NewLocalProvider(cache, "dev-ee", EditionEnterprise, ModeRemote, "abc", "")
	_, err := p.Materialize(context.Background())
	if err == nil {
		t.Fatal("expected kong-ee remote to error")
	}
	if !strings.Contains(err.Error(), "local checkout") {
		t.Errorf("expected actionable error message, got: %v", err)
	}
}

func TestLocalProviderRemoteRequiresRef(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	p := NewLocalProvider(cache, "dev", EditionOSS, ModeRemote, "", "")
	if _, err := p.Materialize(context.Background()); err == nil {
		t.Error("expected error when ref is empty")
	}
}

// ────────────────────────────── LocalProvider: live ──────────────────────────

// seedWorktree builds a minimal Kong-shaped tree the live provider will accept.
func seedWorktree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"Makefile":           "all:\n",
		"bin/busted":         "#!/bin/sh\nexit 0\n",
		"spec/helpers.lua":   "return {}\n",
		"spec/01-unit/x.lua": "should be filtered\n",
		"docs/index.md":      "should be filtered\n",
		".git/HEAD":          "ref: refs/heads/main\n",
	}
	for rel, contents := range files {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestLocalProviderLiveCopiesFilteredTree(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	worktree := seedWorktree(t)

	p := NewLocalProvider(cache, "3.9.1.0", EditionEnterprise, ModeLive, "", worktree)
	dir, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	for _, name := range []string{"Makefile", "bin/busted", "spec/helpers.lua"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	for _, name := range []string{"docs", "spec/01-unit", ".git"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s should have been filtered", name)
		}
	}
}

func TestLocalProviderLiveCacheHitOnUnchangedWorktree(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	worktree := seedWorktree(t)

	p := NewLocalProvider(cache, "3.9.1.0", EditionEnterprise, ModeLive, "", worktree)
	first, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Errorf("expected cache hit to reuse the same slot, got %q vs %q", first, second)
	}
}

func TestLocalProviderLiveDifferentWorktreesUseDifferentSlots(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	worktreeA := seedWorktree(t)
	worktreeB := seedWorktree(t)

	pA := NewLocalProvider(cache, "3.9.1.0", EditionEnterprise, ModeLive, "", worktreeA)
	first, err := pA.Materialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	pB := NewLocalProvider(cache, "3.9.1.0", EditionEnterprise, ModeLive, "", worktreeB)
	second, err := pB.Materialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if first == second {
		t.Fatalf("different worktrees should not share the same live cache slot: %q", first)
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("first live slot should remain after materializing second worktree: %v", err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Fatalf("second live slot missing: %v", err)
	}
}

func TestLocalProviderLiveContentEditAllocatesNewSlot(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	worktree := seedWorktree(t)

	p := NewLocalProvider(cache, "3.9.1.0", EditionEnterprise, ModeLive, "", worktree)
	first, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	// Edit a kept file. Sleep briefly so the mtime resolution actually advances.
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(worktree, "spec/helpers.lua"), []byte("return {updated=true}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Touch the mtime explicitly to guarantee a delta even on coarse-grained filesystems.
	future := time.Now().Add(time.Second)
	if err := os.Chtimes(filepath.Join(worktree, "spec/helpers.lua"), future, future); err != nil {
		t.Fatal(err)
	}

	second, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Errorf("expected live to land in a new cache slot after edit; both calls returned %q", first)
	}

	// Prior slot should be pruned by the new Materialize call (live cache cleans up after itself).
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Errorf("expected prior live slot %q to be removed, got err=%v", first, err)
	}
}

func TestLocalProviderLiveEditPrunesOnlySameWorktree(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	worktreeA := seedWorktree(t)
	worktreeB := seedWorktree(t)

	pA := NewLocalProvider(cache, "3.9.1.0", EditionEnterprise, ModeLive, "", worktreeA)
	firstA, err := pA.Materialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	pB := NewLocalProvider(cache, "3.9.1.0", EditionEnterprise, ModeLive, "", worktreeB)
	firstB, err := pB.Materialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(worktreeA, "spec/helpers.lua"), []byte("return {updated=true}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Second)
	if err := os.Chtimes(filepath.Join(worktreeA, "spec/helpers.lua"), future, future); err != nil {
		t.Fatal(err)
	}

	secondA, err := pA.Materialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if secondA == firstA {
		t.Fatalf("expected edited worktree to get a new live slot, got %q", secondA)
	}
	if _, err := os.Stat(firstA); !os.IsNotExist(err) {
		t.Fatalf("old slot for edited worktree should be pruned, got err=%v", err)
	}
	if _, err := os.Stat(firstB); err != nil {
		t.Fatalf("other worktree's live slot should remain, got err=%v", err)
	}
}

func TestLocalProviderLiveRejectsMissingSpec(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	dir := t.TempDir() // no spec/
	p := NewLocalProvider(cache, "3.9.0", EditionOSS, ModeLive, "", dir)
	if _, err := p.Materialize(context.Background()); err == nil {
		t.Error("expected error for path that is not Kong-shaped")
	}
}

func TestLocalProviderLiveRequiresPath(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	p := NewLocalProvider(cache, "3.9.0", EditionOSS, ModeLive, "", "")
	if _, err := p.Materialize(context.Background()); err == nil {
		t.Error("expected error when path is empty")
	}
}

// ───────────────────────────── git archive guards ─────────────────────────

func TestRunGitArchiveRejectsRefAsOption(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	repo := initTempGitRepo(t)

	rc, err := runGitArchive(context.Background(), repo, "--exec=touch /tmp/koda-pwned")
	if err == nil {
		_, _ = io.Copy(io.Discard, rc)
		err = rc.Close()
	}
	if err == nil {
		t.Fatal("expected runGitArchive to reject option-like ref, got nil error")
	}
	if !strings.Contains(err.Error(), "bad revision") && !strings.Contains(err.Error(), "fatal") {
		t.Fatalf("expected a git revision error, got %v", err)
	}
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=koda", "GIT_AUTHOR_EMAIL=koda@example.com",
			"GIT_COMMITTER_NAME=koda", "GIT_COMMITTER_EMAIL=koda@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("git", "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte("all:\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("git", "add", "Makefile")
	run("git", "commit", "-q", "-m", "init")
	return dir
}

// ───────────────────────────── RegistryProvider ───────────────────────────

func TestRegistryProviderUsesInjectedExtractor(t *testing.T) {
	cache := NewCacheAt(t.TempDir())
	p := &RegistryProvider{
		cache:       cache,
		kongVersion: "3.9.0",
		imageRef:    "kong/kong-test-assets:3.9.0",
		selector:    DefaultSelector(),
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	entries := map[string]string{
		"kong/Makefile":         "main",
		"kong/spec/helpers.lua": "spec",
		"kong/docs/index.md":    "skip",
	}
	for name, content := range entries {
		hdr := &tar.Header{Name: name, Size: int64(len(content)), Mode: 0644, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	raw := buf.Bytes()

	p.extractor = func(_ context.Context, _ string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	}

	dir, err := p.Materialize(context.Background())
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Makefile")); err != nil {
		t.Error("Makefile missing")
	}
	if _, err := os.Stat(filepath.Join(dir, "docs")); !os.IsNotExist(err) {
		t.Error("docs should be filtered")
	}
}
