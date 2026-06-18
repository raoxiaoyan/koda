package runtime

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/docker/docker/api/types/mount"
	"github.com/kong/koda/internal/buildinfo"
)

func TestTarDirectoryIncludesServrootMountpoint(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Makefile"), []byte("test"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "busted"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}

	archive, err := tarDirectory(root)
	if err != nil {
		t.Fatalf("tarDirectory: %v", err)
	}
	defer archive.Close()
	if _, ok := archive.(*io.PipeReader); !ok {
		t.Fatalf("tarDirectory should stream via *io.PipeReader, got %T", archive)
	}

	entries := map[string]byte{}
	tr := tar.NewReader(archive)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("reading archive: %v", err)
		}
		entries[hdr.Name] = hdr.Typeflag
	}

	if entries["Makefile"] != tar.TypeReg {
		t.Fatalf("expected Makefile in archive, got entries %#v", entries)
	}
	if entries["bin/busted"] != tar.TypeReg {
		t.Fatalf("expected bin/busted in archive, got entries %#v", entries)
	}
	if entries["servroot/"] != tar.TypeDir {
		t.Fatalf("expected synthetic servroot/ mountpoint in archive, got entries %#v", entries)
	}
	if _, exists := entries["servroot"]; exists {
		t.Fatalf("expected servroot directory entry to keep trailing slash, got entries %#v", entries)
	}
}

func TestTarDirectoryMissingRootFailsSynchronously(t *testing.T) {
	archive, err := tarDirectory(filepath.Join(t.TempDir(), "missing"))
	if err == nil {
		if archive != nil {
			archive.Close()
		}
		t.Fatal("expected missing root error, got nil")
	}
}

func TestAssetsDescriptorHashIsStableAndPathSensitive(t *testing.T) {
	a := assetsDescriptorHash("/var/cache/koda/assets/3.9.0/pongo/master/kong")
	again := assetsDescriptorHash("/var/cache/koda/assets/3.9.0/pongo/master/kong")
	if a != again {
		t.Errorf("descriptor hash unstable for identical input: %q vs %q", a, again)
	}
	b := assetsDescriptorHash("/var/cache/koda/assets/3.9.0/pongo/master/kong/")
	if a != b {
		t.Errorf("descriptor hash should be path-cleaned: %q vs %q", a, b)
	}
	other := assetsDescriptorHash("/var/cache/koda/assets/3.9.0/registry/default/kong")
	if a == other {
		t.Errorf("descriptor hash should differ across cache entries; got %q for both", a)
	}
	if got := len(a); got != 16 {
		t.Errorf("descriptor hash should be 16 hex chars (8 bytes); got %d", got)
	}
}

func TestKongMountsUseAssetsVolume(t *testing.T) {
	env := &Environment{
		ns:        Namespace{Base: "koda-" + buildinfo.BuildSpec + "-6888bb17-ee-3.14.0.0"},
		assetsDir: "/tmp/koda-assets",
	}

	mounts := env.kongMounts("/tmp/plugin", true)
	if len(mounts) != 4 {
		t.Fatalf("expected 4 mounts, got %d", len(mounts))
	}

	// mounts[0]: /custom-plugin bind mount
	if mounts[0].Type != mount.TypeBind || mounts[0].Source != "/tmp/plugin" || mounts[0].Target != "/custom-plugin" {
		t.Fatalf("expected /custom-plugin bind mount first, got %#v", mounts[0])
	}
	// mounts[1]: /kong-plugin bind mount (pongo compat)
	if mounts[1].Type != mount.TypeBind || mounts[1].Source != "/tmp/plugin" || mounts[1].Target != "/kong-plugin" {
		t.Fatalf("expected /kong-plugin bind mount second, got %#v", mounts[1])
	}
	// mounts[2]: servroot runtime volume
	if mounts[2].Type != mount.TypeVolume || mounts[2].Source != env.runtimeVolumeName() {
		t.Fatalf("expected runtime volume mount third, got %#v", mounts[2])
	}
	// mounts[3]: assets volume (read-write so tests can create servroot-cp etc.)
	assetsMount := mounts[3]
	if assetsMount.Type != mount.TypeVolume {
		t.Fatalf("expected assets mount type %q, got %q", mount.TypeVolume, assetsMount.Type)
	}
	if assetsMount.Source != env.assetsVolumeName() {
		t.Fatalf("expected assets volume %q, got %q", env.assetsVolumeName(), assetsMount.Source)
	}
	if assetsMount.Target != "/kong" {
		t.Fatalf("expected assets target /kong, got %q", assetsMount.Target)
	}
	if assetsMount.ReadOnly {
		t.Fatalf("expected assets volume to be mounted read-write so tests can create /kong/servroot-cp, /kong/servroot_mock, etc.")
	}
}

// ─── assetsSyncImage: no Docker Hub dependency ───────────────────────────────

// TestAssetsSyncImageIsKongTestImage verifies that the throwaway container used
// during volume seeding reuses the locally-built Kong test image rather than
// pulling a separate image from Docker Hub. This is the regression test for the
// busybox:latest dependency that was introduced with the assets-volume path.
func TestAssetsSyncImageIsKongTestImage(t *testing.T) {
	env := newDetectionEnv(t, "oss", "", "", "/tmp/proj", "3.9.0")
	want := env.kongImage()
	got := env.assetsSyncImage()
	if got != want {
		t.Errorf("assetsSyncImage() = %q, want kongImage() = %q", got, want)
	}
	if got == "busybox:latest" {
		t.Errorf("assetsSyncImage must not be busybox:latest: " +
			"that adds an implicit Docker Hub dependency to every first sync")
	}
}

func TestAssetsSyncImageEnterpriseIsKongTestImage(t *testing.T) {
	env := newDetectionEnv(t, "enterprise", "", "", "/tmp/proj", "3.9.1.0")
	want := env.kongImage()
	got := env.assetsSyncImage()
	if got != want {
		t.Errorf("assetsSyncImage() = %q, want kongImage() = %q (enterprise)", got, want)
	}
}

// ─── seedAssetsVolume: descriptor-after-copy and cleanup-on-failure ──────────

// makeSeedOps returns instrumented remove/create/copy stubs. copyErr controls
// which copy call (1-indexed) returns an error; 0 means all succeed.
func makeSeedOps(t *testing.T, copyErrOn int) (
	removes *int,
	creates *[]string,
	copies *int,
	removeFn func(context.Context) error,
	createFn func(context.Context, string) error,
	copyFn func(context.Context) error,
) {
	t.Helper()
	removeCount := 0
	createArgs := []string{}
	copyCount := 0
	return &removeCount, &createArgs, &copyCount,
		func(_ context.Context) error { removeCount++; return nil },
		func(_ context.Context, d string) error { createArgs = append(createArgs, d); return nil },
		func(_ context.Context) error {
			copyCount++
			if copyErrOn > 0 && copyCount == copyErrOn {
				return fmt.Errorf("injected copy error")
			}
			return nil
		}
}

// TestSeedAssetsVolumeFirstCopyFailureRemovesVolume is the regression test for
// the bug: if the first copy fails the volume must be removed so the next run
// doesn't see a volume with a matching descriptor label and skip the resync.
func TestSeedAssetsVolumeFirstCopyFailureRemovesVolume(t *testing.T) {
	removes, creates, copies, removeFn, createFn, copyFn := makeSeedOps(t, 1)

	err := seedAssetsVolume(context.Background(), "abc123", removeFn, createFn, copyFn)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	// initial remove + cleanup remove after first-copy failure = 2
	if *removes != 2 {
		t.Errorf("removes: got %d, want 2 (initial + cleanup)", *removes)
	}
	// only one create, with empty descriptor (phase 1)
	if len(*creates) != 1 || (*creates)[0] != "" {
		t.Errorf("creates: got %v, want [\"\"]", *creates)
	}
	if *copies != 1 {
		t.Errorf("copies: got %d, want 1", *copies)
	}
}

// TestSeedAssetsVolumeSecondCopyFailureRemovesLabelledVolume verifies that if
// the stamp-phase copy fails the labelled volume is removed, preventing a
// descriptor label from persisting on an incompletely-seeded volume.
func TestSeedAssetsVolumeSecondCopyFailureRemovesLabelledVolume(t *testing.T) {
	const descriptor = "abc123"
	removes, creates, copies, removeFn, createFn, copyFn := makeSeedOps(t, 2)

	err := seedAssetsVolume(context.Background(), descriptor, removeFn, createFn, copyFn)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	// initial remove + stamp remove + cleanup remove = 3
	if *removes != 3 {
		t.Errorf("removes: got %d, want 3 (initial + stamp + cleanup)", *removes)
	}
	// two creates: phase-1 empty, phase-2 with descriptor
	if len(*creates) != 2 || (*creates)[0] != "" || (*creates)[1] != descriptor {
		t.Errorf("creates: got %v, want [\"\", %q]", *creates, descriptor)
	}
	if *copies != 2 {
		t.Errorf("copies: got %d, want 2", *copies)
	}
}

// TestSeedAssetsVolumeSuccessStampsDescriptorAfterCopy verifies the happy path:
// the descriptor label is set only on the second create (after a verified copy),
// never on the first create.
func TestSeedAssetsVolumeSuccessStampsDescriptorAfterCopy(t *testing.T) {
	const descriptor = "abc123"
	removes, creates, copies, removeFn, createFn, copyFn := makeSeedOps(t, 0)

	if err := seedAssetsVolume(context.Background(), descriptor, removeFn, createFn, copyFn); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// initial remove + stamp remove = 2
	if *removes != 2 {
		t.Errorf("removes: got %d, want 2 (initial + stamp)", *removes)
	}
	// phase-1 create has empty descriptor; phase-2 create carries the real one
	if len(*creates) != 2 || (*creates)[0] != "" || (*creates)[1] != descriptor {
		t.Errorf("creates: got %v, want [\"\", %q]", *creates, descriptor)
	}
	if *copies != 2 {
		t.Errorf("copies: got %d, want 2", *copies)
	}
}
