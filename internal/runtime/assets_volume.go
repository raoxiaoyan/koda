package runtime

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	dockertypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/log"
)

// assetsDescriptorLabel records which host cache directory was last copied
// into a koda assets volume. When it matches the current descriptor we skip
// the destroy+resync cycle entirely.
const assetsDescriptorLabel = "koda.assets-descriptor"

func (x *VolumeExecutor) assetsVolumeName() string {
	e := x.env
	return e.ns.VolumeName("assets")
}

func (x *VolumeExecutor) PrepareAssets(ctx context.Context) error {
	e := x.env
	return e.ensureAssets(ctx)
}

func (x *VolumeExecutor) ensureAssetsVolume(ctx context.Context) error {
	e := x.env
	if err := x.PrepareAssets(ctx); err != nil {
		return err
	}
	if e.assetsDir == "" {
		return fmt.Errorf("test assets directory not materialized")
	}

	descriptor := assetsDescriptorHash(e.assetsDir)
	if existing, ok, err := x.inspectAssetsVolume(ctx); err == nil && ok && existing.Labels[assetsDescriptorLabel] == descriptor {
		log.Debugf("assets volume %s already in sync (descriptor=%s)", x.assetsVolumeName(), descriptor)
		return nil
	}

	return seedAssetsVolume(ctx, descriptor,
		x.removeAssetsVolume,
		x.createAssetsVolume,
		x.copyAssetsToVolume,
	)
}

// seedAssetsVolume orchestrates the two-phase seed-then-stamp cycle:
//
//  1. Seed phase: create the volume with no descriptor label, copy files in.
//     The empty label prevents the early-return check from treating a
//     partially-filled volume as complete.
//  2. Stamp phase: recreate the volume with the descriptor label and copy
//     again.  The descriptor is written only after a verified complete copy,
//     so the label is a reliable "fully seeded" signal.
//
// Any copy failure triggers an immediate removeAssetsVolume so the broken
// volume cannot poison the next run's early-return check.  Docker volumes
// do not support label updates, which is why two create+copy passes are
// needed to atomically associate the descriptor with a verified copy.
func seedAssetsVolume(
	ctx context.Context,
	descriptor string,
	removeFn func(context.Context) error,
	createFn func(context.Context, string) error,
	copyFn func(context.Context) error,
) error {
	// ── Seed phase ──────────────────────────────────────────────────────────
	if err := removeFn(ctx); err != nil {
		return fmt.Errorf("resetting test assets volume: %w", err)
	}
	if err := createFn(ctx, ""); err != nil {
		return fmt.Errorf("creating test assets volume: %w", err)
	}
	if err := copyFn(ctx); err != nil {
		_ = removeFn(ctx) // remove so no descriptor-less stub lingers
		return fmt.Errorf("syncing test assets volume: %w", err)
	}

	// ── Stamp phase ─────────────────────────────────────────────────────────
	if err := removeFn(ctx); err != nil {
		return fmt.Errorf("stamping assets volume descriptor (remove): %w", err)
	}
	if err := createFn(ctx, descriptor); err != nil {
		return fmt.Errorf("stamping assets volume descriptor (create): %w", err)
	}
	if err := copyFn(ctx); err != nil {
		_ = removeFn(ctx) // remove so the descriptor label isn't left on an incomplete volume
		return fmt.Errorf("stamping assets volume descriptor (copy): %w", err)
	}
	return nil
}

// assetsDescriptorHash derives a stable label value from the host cache
// directory so we can recognise when the volume already mirrors it. The
// cache directory layout is `<root>/<kongVersion>/<source>/<ref>/kong`, so
// hashing the absolute path is enough to distinguish entries.
func assetsDescriptorHash(dir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return hex.EncodeToString(sum[:8])
}

func (x *VolumeExecutor) inspectAssetsVolume(ctx context.Context) (dockervolume.Volume, bool, error) {
	e := x.env
	v, err := e.cli.VolumeInspect(ctx, x.assetsVolumeName())
	if err != nil {
		if dockerclient.IsErrNotFound(err) {
			return dockervolume.Volume{}, false, nil
		}
		return dockervolume.Volume{}, false, err
	}
	return v, true, nil
}

func (x *VolumeExecutor) createAssetsVolume(ctx context.Context, descriptor string) error {
	e := x.env
	labels := map[string]string{
		"koda": "true",
		"ns":   e.ns.Base,
	}
	if descriptor != "" {
		labels[assetsDescriptorLabel] = descriptor
	}
	_, err := e.cli.VolumeCreate(ctx, dockervolume.CreateOptions{
		Name:   x.assetsVolumeName(),
		Labels: labels,
	})
	return err
}

func (x *VolumeExecutor) removeAssetsVolume(ctx context.Context) error {
	e := x.env
	err := e.cli.VolumeRemove(ctx, x.assetsVolumeName(), true)
	if dockerclient.IsErrNotFound(err) {
		return nil
	}
	return err
}

// assetsSyncImage returns the image used for the throwaway container that
// holds the volume mount during CopyToContainer. We reuse the Kong test image
// rather than pulling a separate busybox image: by the time copyAssetsToVolume
// is reached (via RunTests / Shell / tail), the test image is always present
// locally, so no Docker Hub access is required.
func (e *Environment) assetsSyncImage() string {
	return e.kongImage()
}

func (x *VolumeExecutor) copyAssetsToVolume(ctx context.Context) error {
	e := x.env
	archive, err := tarDirectory(e.assetsDir)
	if err != nil {
		return err
	}
	defer archive.Close()

	syncImage := e.assetsSyncImage()
	containerName := e.ns.ContainerName("assets-sync")
	e.removeContainer(ctx, containerName) //nolint:errcheck
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: syncImage,
		User:  "root",
		Cmd:   []string{"true"},
	}, &container.HostConfig{
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: x.assetsVolumeName(),
			Target: "/volume",
		}},
	}, nil, nil, containerName)
	if err != nil {
		return err
	}
	defer e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	return e.cli.CopyToContainer(ctx, resp.ID, "/volume", archive, dockertypes.CopyToContainerOptions{})
}

func tarDirectory(root string) (io.ReadCloser, error) {
	if _, err := os.Stat(root); err != nil {
		return nil, err
	}

	pr, pw := io.Pipe()

	go func() {
		tw := tar.NewWriter(pw)
		hasServroot := false

		closeWithError := func(err error) {
			_ = tw.Close()
			_ = pw.CloseWithError(err)
		}

		err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}

			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if rel == "." {
				return nil
			}
			if rel == "servroot" {
				hasServroot = true
			}

			name := filepath.ToSlash(rel)
			linkTarget := ""
			if info.Mode()&os.ModeSymlink != 0 {
				linkTarget, err = os.Readlink(path)
				if err != nil {
					return err
				}
			}

			hdr, err := tar.FileInfoHeader(info, linkTarget)
			if err != nil {
				return err
			}
			if info.IsDir() && !strings.HasSuffix(name, "/") {
				name += "/"
			}
			hdr.Name = name

			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return nil
			}

			file, err := os.Open(path)
			if err != nil {
				return err
			}

			_, copyErr := io.Copy(tw, file)
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		})
		if err != nil {
			closeWithError(err)
			return
		}

		if !hasServroot {
			if err := tw.WriteHeader(&tar.Header{
				Name:     "servroot/",
				Typeflag: tar.TypeDir,
				Mode:     0755,
			}); err != nil {
				closeWithError(err)
				return
			}
		}
		if err := tw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()

	return pr, nil
}
