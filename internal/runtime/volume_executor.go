package runtime

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/log"
)

// VolumeExecutor manages the servroot runtime-volume lifecycle for one namespace.
// It is self-contained: it holds only the Docker client, namespace, and the
// test-image reference needed for helper containers.
type VolumeExecutor struct {
	cli          *dockerclient.Client
	ns           Namespace
	kongImageRef string // test image tag used for runtime-init / runtime-cleanup helpers
}

// NewVolumeExecutor creates a VolumeExecutor for the given namespace.
// kongImageRef must be the fully-qualified test image tag (e.g. "koda-b1-ce:3.9.0").
func NewVolumeExecutor(cli *dockerclient.Client, ns Namespace, kongImageRef string) VolumeExecutor {
	return VolumeExecutor{cli: cli, ns: ns, kongImageRef: kongImageRef}
}

// VolumeName returns the Docker volume name for this namespace's servroot volume.
func (v *VolumeExecutor) VolumeName() string {
	return v.ns.VolumeName("servroot")
}

// Prepare creates the volume (if absent) and initialises the servroot directory tree.
func (v *VolumeExecutor) Prepare(ctx context.Context) error {
	if err := v.ensureVolume(ctx); err != nil {
		return err
	}
	return v.runHelper(ctx, "runtime-init", []string{
		"bash", "-c",
		`mkdir -p /kong/servroot/logs /kong/servroot/pids /kong/servroot/sockets && chown -R kong:kong /kong/servroot`,
	})
}

// Clear wipes the servroot contents and re-initialises the directory tree.
// If the volume cannot be removed it is cleared in-place instead.
func (v *VolumeExecutor) Clear(ctx context.Context) error {
	if err := v.Remove(ctx); err == nil {
		return v.Prepare(ctx)
	} else {
		log.Debugf("Could not remove runtime volume %s, clearing contents instead: %v", v.VolumeName(), err)
	}
	if err := v.ensureVolume(ctx); err != nil {
		return err
	}
	if err := v.runHelper(ctx, "runtime-cleanup", []string{
		"bash", "-c",
		`find /kong/servroot -mindepth 1 -maxdepth 1 -exec rm -rf {} + 2>/dev/null || true`,
	}); err != nil {
		return err
	}
	return v.Prepare(ctx)
}

// Remove deletes the servroot volume, ignoring not-found errors.
func (v *VolumeExecutor) Remove(ctx context.Context) error {
	err := v.cli.VolumeRemove(ctx, v.VolumeName(), true)
	if dockerclient.IsErrNotFound(err) {
		return nil
	}
	return err
}

func (v *VolumeExecutor) ensureVolume(ctx context.Context) error {
	_, err := v.cli.VolumeCreate(ctx, dockervolume.CreateOptions{
		Name:   v.VolumeName(),
		Labels: map[string]string{"koda": "true", "ns": v.ns.Base},
	})
	return err
}

func (v *VolumeExecutor) runHelper(ctx context.Context, name string, cmd []string) error {
	containerName := v.ns.ContainerName(name)
	removeContainer(ctx, v.cli, containerName) //nolint:errcheck

	resp, err := v.cli.ContainerCreate(ctx, &container.Config{
		Image: v.kongImageRef,
		User:  "root",
		Cmd:   cmd,
	}, &container.HostConfig{
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: v.VolumeName(),
			Target: defaultKongPrefix,
		}},
	}, nil, nil, containerName)
	if err != nil {
		return err
	}
	defer v.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	if err := v.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return err
	}
	statusCh, errCh := v.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		if err != nil {
			return err
		}
	case status := <-statusCh:
		if status.StatusCode != 0 {
			return fmt.Errorf("%s exited with code %d", name, status.StatusCode)
		}
	}
	return nil
}
