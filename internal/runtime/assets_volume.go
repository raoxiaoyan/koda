package runtime

import (
	"archive/tar"
	"bytes"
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

// assetsSyncImage is the throwaway image used to seed the assets docker volume
// from the host cache. Anything with a working /bin/true works — we only need
// docker cp to copy files into the volume. busybox is ~2 MB vs the kong test
// image (~600 MB) and avoids pulling Kong when the user only ran 'koda cache'
// commands.
const assetsSyncImage = "busybox:latest"

// assetsDescriptorLabel records which host cache directory was last copied
// into a koda assets volume. When it matches the current descriptor we skip
// the destroy+resync cycle entirely.
const assetsDescriptorLabel = "koda.assets-descriptor"

func (e *Environment) assetsVolumeName() string {
	return e.ns.VolumeName("assets")
}

func (e *Environment) ensureAssetsVolume(ctx context.Context) error {
	if err := e.ensureAssets(ctx); err != nil {
		return err
	}
	if e.assetsDir == "" {
		return fmt.Errorf("test assets directory not materialized")
	}

	descriptor := assetsDescriptorHash(e.assetsDir)
	if existing, ok, err := e.inspectAssetsVolume(ctx); err == nil && ok && existing.Labels[assetsDescriptorLabel] == descriptor {
		log.Debugf("assets volume %s already in sync (descriptor=%s)", e.assetsVolumeName(), descriptor)
		return nil
	}

	if err := e.removeAssetsVolume(ctx); err != nil {
		return fmt.Errorf("resetting test assets volume: %w", err)
	}
	if err := e.createAssetsVolume(ctx, descriptor); err != nil {
		return fmt.Errorf("creating test assets volume: %w", err)
	}
	if err := e.copyAssetsToVolume(ctx); err != nil {
		return fmt.Errorf("syncing test assets volume: %w", err)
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

func (e *Environment) inspectAssetsVolume(ctx context.Context) (dockervolume.Volume, bool, error) {
	v, err := e.cli.VolumeInspect(ctx, e.assetsVolumeName())
	if err != nil {
		if dockerclient.IsErrNotFound(err) {
			return dockervolume.Volume{}, false, nil
		}
		return dockervolume.Volume{}, false, err
	}
	return v, true, nil
}

func (e *Environment) createAssetsVolume(ctx context.Context, descriptor string) error {
	_, err := e.cli.VolumeCreate(ctx, dockervolume.CreateOptions{
		Name: e.assetsVolumeName(),
		Labels: map[string]string{
			"koda":                 "true",
			"ns":                   e.ns.Base,
			assetsDescriptorLabel:  descriptor,
		},
	})
	return err
}

func (e *Environment) removeAssetsVolume(ctx context.Context) error {
	err := e.cli.VolumeRemove(ctx, e.assetsVolumeName(), true)
	if dockerclient.IsErrNotFound(err) {
		return nil
	}
	return err
}

func (e *Environment) copyAssetsToVolume(ctx context.Context) error {
	archive, err := tarDirectory(e.assetsDir)
	if err != nil {
		return err
	}
	defer archive.Close()

	if err := e.pullImage(ctx, assetsSyncImage); err != nil {
		return fmt.Errorf("pulling sync image %s: %w", assetsSyncImage, err)
	}

	containerName := e.ns.ContainerName("assets-sync")
	e.removeContainer(ctx, containerName) //nolint:errcheck
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: assetsSyncImage,
		User:  "root",
		Cmd:   []string{"true"},
	}, &container.HostConfig{
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: e.assetsVolumeName(),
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
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	hasServroot := false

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
		defer file.Close()

		if _, err := io.Copy(tw, file); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		tw.Close()
		return nil, err
	}
	if !hasServroot {
		if err := tw.WriteHeader(&tar.Header{
			Name:     "servroot/",
			Typeflag: tar.TypeDir,
			Mode:     0755,
		}); err != nil {
			tw.Close()
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}

	return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}
