package runtime

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/docker/docker/api/types/mount"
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
		ns:        Namespace{Base: "koda-b1-6888bb17-ee-3.14.0.0"},
		assetsDir: "/tmp/koda-assets",
	}

	mounts := env.kongMounts("/tmp/plugin", true)
	if len(mounts) != 3 {
		t.Fatalf("expected 3 mounts, got %d", len(mounts))
	}

	assetsMount := mounts[2]
	if assetsMount.Type != mount.TypeVolume {
		t.Fatalf("expected assets mount type %q, got %q", mount.TypeVolume, assetsMount.Type)
	}
	if assetsMount.Source != env.assetsVolumeName() {
		t.Fatalf("expected assets volume %q, got %q", env.assetsVolumeName(), assetsMount.Source)
	}
	if assetsMount.Target != "/kong" {
		t.Fatalf("expected assets target /kong, got %q", assetsMount.Target)
	}
	if !assetsMount.ReadOnly {
		t.Fatalf("expected assets volume to be mounted read-only")
	}
	if mounts[0].Type != mount.TypeBind || mounts[0].Source != "/tmp/plugin" {
		t.Fatalf("expected plugin bind mount to remain first, got %#v", mounts[0])
	}
	if mounts[1].Type != mount.TypeVolume || mounts[1].Source != env.runtimeVolumeName() {
		t.Fatalf("expected runtime volume mount to remain second, got %#v", mounts[1])
	}
}
