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
	"runtime"
	"sort"
	"strings"

	dockertypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/sidecar"
)

// pluginServerDescriptorLabel records a hash of the Go plugin sources + target
// arch that the plugin-server volume was last built from. When it matches the
// current descriptor we skip the rebuild entirely.
const pluginServerDescriptorLabel = "koda.pluginserver-descriptor"

// goBuildCacheVolume is a koda-global volume (shared across namespaces) that
// caches the Go module download + build cache so plugin rebuilds stay fast.
const goBuildCacheVolume = "koda-go-build-cache"

func (e *Environment) pluginServerVolumeName() string {
	return e.ns.VolumeName("pluginservers")
}

func (e *Environment) pluginLogVolumeName() string {
	return e.ns.VolumeName("pluginlogs")
}

// goPlugins returns the declared Go plugins (the only external type Koda can
// build today).
func (e *Environment) goPlugins() []config.PluginConfig {
	if e.cfg == nil {
		return nil
	}
	var out []config.PluginConfig
	for _, p := range e.cfg.ExternalPlugins() {
		if p.Type == "go" {
			out = append(out, p)
		}
	}
	return out
}

// pluginSourceDir resolves a plugin's source directory: absolute paths are used
// as-is, relative paths are joined with the project root, and an empty path
// defaults to the project root.
func (e *Environment) pluginSourceDir(p config.PluginConfig) string {
	path := p.Path
	if path == "" {
		path = "."
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(e.project, path))
}

// targetGoArch picks the GOARCH the plugin binary must be built for, matching
// the architecture the Kong container runs as.
func (e *Environment) targetGoArch() string {
	if a := strings.TrimSpace(e.cfg.Gateway.TargetArch); a != "" {
		return a
	}
	if runtime.GOARCH == "arm64" {
		return "arm64"
	}
	return "amd64"
}

// pluginServerMounts returns the volume mount that exposes the built Go plugin
// binaries inside a Kong container (read-only). Empty when there are no Go
// plugins.
func (e *Environment) pluginServerMounts() []mount.Mount {
	if len(e.goPlugins()) == 0 {
		return nil
	}
	return []mount.Mount{{
		Type:     mount.TypeVolume,
		Source:   e.pluginServerVolumeName(),
		Target:   sidecar.GoBinDir,
		ReadOnly: true,
	}}
}

func (e *Environment) pluginLogMounts() []mount.Mount {
	if len(e.goPlugins()) == 0 {
		return nil
	}
	return []mount.Mount{{
		Type:   mount.TypeVolume,
		Source: e.pluginLogVolumeName(),
		Target: sidecar.GoLogDir,
	}}
}

// ensurePluginServers builds each declared Go plugin into a Docker volume that
// Kong containers mount read-only. It is idempotent: a descriptor label lets
// repeat invocations skip the rebuild when the sources are unchanged.
func (e *Environment) ensurePluginServers(ctx context.Context) error {
	external := e.cfg.ExternalPlugins()
	if len(external) == 0 {
		return nil
	}
	// Reject python/js etc. with a clear message before doing any work.
	if err := sidecar.ValidateExternal(external); err != nil {
		return err
	}

	plugins := e.goPlugins()
	if len(plugins) == 0 {
		return nil
	}
	if err := e.preparePluginLogVolume(ctx); err != nil {
		return fmt.Errorf("preparing plugin log volume: %w", err)
	}

	descriptor, err := e.pluginServerDescriptor(plugins)
	if err != nil {
		return err
	}
	if existing, ok, err := e.inspectPluginServerVolume(ctx); err == nil && ok &&
		existing.Labels[pluginServerDescriptorLabel] == descriptor {
		log.Debugf("plugin-server volume %s already in sync (descriptor=%s)", e.pluginServerVolumeName(), descriptor)
		return nil
	}

	log.Step("Building %d Go plugin server(s)", len(plugins))
	return seedPluginServerVolume(ctx, descriptor,
		e.removePluginServerVolume,
		e.createPluginServerVolume,
		func(ctx context.Context) error { return e.buildGoPlugins(ctx, plugins) },
	)
}

// seedPluginServerVolume creates the volume already stamped with the descriptor
// and builds into it. Docker volume labels are immutable, so the label is
// written up front; any build failure removes the volume so an incomplete,
// mislabelled volume cannot be trusted on the next run.
func seedPluginServerVolume(
	ctx context.Context,
	descriptor string,
	removeFn func(context.Context) error,
	createFn func(context.Context, string) error,
	buildFn func(context.Context) error,
) error {
	if err := removeFn(ctx); err != nil {
		return fmt.Errorf("resetting plugin-server volume: %w", err)
	}
	if err := createFn(ctx, descriptor); err != nil {
		return fmt.Errorf("creating plugin-server volume: %w", err)
	}
	if err := buildFn(ctx); err != nil {
		_ = removeFn(ctx) // do not leave a labelled but incomplete volume behind
		return err
	}
	return nil
}

func (e *Environment) inspectPluginServerVolume(ctx context.Context) (dockervolume.Volume, bool, error) {
	v, err := e.cli.VolumeInspect(ctx, e.pluginServerVolumeName())
	if err != nil {
		if dockerclient.IsErrNotFound(err) {
			return dockervolume.Volume{}, false, nil
		}
		return dockervolume.Volume{}, false, err
	}
	return v, true, nil
}

func (e *Environment) createPluginServerVolume(ctx context.Context, descriptor string) error {
	labels := map[string]string{
		"koda": "true",
		"ns":   e.ns.Base,
	}
	if descriptor != "" {
		labels[pluginServerDescriptorLabel] = descriptor
	}
	_, err := e.cli.VolumeCreate(ctx, dockervolume.CreateOptions{
		Name:   e.pluginServerVolumeName(),
		Labels: labels,
	})
	return err
}

func (e *Environment) removePluginServerVolume(ctx context.Context) error {
	err := e.cli.VolumeRemove(ctx, e.pluginServerVolumeName(), true)
	if dockerclient.IsErrNotFound(err) {
		return nil
	}
	return err
}

func (e *Environment) ensurePluginLogVolume(ctx context.Context) error {
	_, err := e.cli.VolumeCreate(ctx, dockervolume.CreateOptions{
		Name: e.pluginLogVolumeName(),
		Labels: map[string]string{
			"koda": "true",
			"ns":   e.ns.Base,
		},
	})
	return err
}

func (e *Environment) preparePluginLogVolume(ctx context.Context) error {
	if err := e.ensurePluginLogVolume(ctx); err != nil {
		return err
	}
	return e.runPluginLogHelper(ctx, "pluginlog-init", []string{
		"bash",
		"-c",
		fmt.Sprintf(`mkdir -p %s && find %s -mindepth 1 -maxdepth 1 -exec rm -rf {} + 2>/dev/null || true && chown -R kong:kong %s`, sidecar.GoLogDir, sidecar.GoLogDir, sidecar.GoLogDir),
	})
}

func (e *Environment) runPluginLogHelper(ctx context.Context, name string, cmd []string) error {
	containerName := e.ns.ContainerName(name)
	e.removeContainer(ctx, containerName) //nolint:errcheck
	kongImage := e.kongImage()
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		User:  "root",
		Cmd:   cmd,
	}, &container.HostConfig{
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: e.pluginLogVolumeName(),
			Target: sidecar.GoLogDir,
		}},
	}, nil, nil, containerName)
	if err != nil {
		return err
	}
	defer e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return err
	}

	statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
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

// pluginServerDescriptor hashes the Go plugin sources plus the target arch so
// the volume can be recognised as up to date. Includes each plugin's name,
// build command, the chosen golang image, and a fingerprint of every source
// file (relative path + size + modtime).
func (e *Environment) pluginServerDescriptor(plugins []config.PluginConfig) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "arch=%s\n", e.targetGoArch())
	for _, p := range plugins {
		src := e.pluginSourceDir(p)
		image := sidecar.GoImageFromGoMod(filepath.Join(src, "go.mod"))
		fmt.Fprintf(h, "plugin=%s image=%s build=%s\n", p.Name, image, p.BuildCmd)
		if err := fingerprintTree(h, src); err != nil {
			return "", fmt.Errorf("fingerprinting plugin %q sources: %w", p.Name, err)
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}

// fingerprintTree writes a stable fingerprint of every regular file under root
// (sorted by relative path) into h.
func fingerprintTree(h io.Writer, root string) error {
	type entry struct {
		rel  string
		size int64
		mod  int64
	}
	var entries []entry
	err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entries = append(entries, entry{filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano()})
		return nil
	})
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	for _, e := range entries {
		fmt.Fprintf(h, "%s:%d:%d\n", e.rel, e.size, e.mod)
	}
	return nil
}

// buildGoPlugins compiles each plugin into the (already created) plugin-server
// volume by running a golang build container per plugin.
func (e *Environment) buildGoPlugins(ctx context.Context, plugins []config.PluginConfig) error {
	arch := e.targetGoArch()
	for _, p := range plugins {
		src := e.pluginSourceDir(p)
		if _, err := os.Stat(src); err != nil {
			return fmt.Errorf("plugin %q: source directory %s: %w", p.Name, src, err)
		}
		image := sidecar.GoImageFromGoMod(filepath.Join(src, "go.mod"))
		log.Step("Building Go plugin %q (%s, linux/%s)", p.Name, image, arch)
		if err := e.pullImage(ctx, image); err != nil {
			return fmt.Errorf("pulling build image %s: %w", image, err)
		}
		if err := e.runGoBuild(ctx, p, src, image, arch); err != nil {
			return fmt.Errorf("building plugin %q: %w", p.Name, err)
		}
		log.Success(fmt.Sprintf("Built Go plugin %q", p.Name))
	}
	return nil
}

// runGoBuild runs one golang build container: it streams the plugin source in
// via CopyToContainer, builds a static linux binary into the plugin-server
// volume mounted at /out, and shares a koda-global cache volume at /go.
func (e *Environment) runGoBuild(ctx context.Context, p config.PluginConfig, src, image, arch string) error {
	outPath := "/out/" + p.Name
	cmd := sidecar.BuildArgs(p, arch, outPath)

	containerName := e.ns.ContainerName("go-build-" + p.Name)
	e.removeContainer(ctx, containerName) //nolint:errcheck
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image:      image,
		Cmd:        cmd,
		WorkingDir: "/src",
		Env:        []string{"GOCACHE=/go/.cache", "GOFLAGS=-buildvcs=false"},
	}, &container.HostConfig{
		Mounts: []mount.Mount{
			{Type: mount.TypeVolume, Source: e.pluginServerVolumeName(), Target: "/out"},
			{Type: mount.TypeVolume, Source: goBuildCacheVolume, Target: "/go"},
		},
	}, nil, nil, containerName)
	if err != nil {
		return err
	}
	defer e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	// Stream the source tree (under a "src/" prefix) into the container before
	// it starts. Copying to "/" works because that path always exists, unlike
	// the WorkingDir which Docker only materializes at start time.
	archive, err := tarSourceTree(src)
	if err != nil {
		return err
	}
	defer archive.Close()
	if err := e.cli.CopyToContainer(ctx, resp.ID, "/", archive, dockertypes.CopyToContainerOptions{}); err != nil {
		return fmt.Errorf("copying source into build container: %w", err)
	}

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return err
	}

	statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		if err != nil {
			return err
		}
	case status := <-statusCh:
		if status.StatusCode != 0 {
			return fmt.Errorf("go build failed (exit %d):\n%s", status.StatusCode, e.containerLogs(ctx, resp.ID))
		}
	}
	return nil
}

// containerLogs returns the combined stdout+stderr of a container as plain
// text, used to surface build failures.
func (e *Environment) containerLogs(ctx context.Context, id string) string {
	rc, err := e.cli.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return fmt.Sprintf("(could not read build logs: %v)", err)
	}
	defer rc.Close()
	data, _ := io.ReadAll(rc)
	// Docker multiplexes logs with an 8-byte stream header per frame; strip the
	// non-printable bytes for a readable message.
	return sanitizeDockerLog(data)
}

func sanitizeDockerLog(data []byte) string {
	var b strings.Builder
	for _, line := range strings.Split(string(data), "\n") {
		cleaned := strings.Map(func(r rune) rune {
			if r == '\t' || r >= 0x20 {
				return r
			}
			return -1
		}, line)
		if strings.TrimSpace(cleaned) == "" {
			continue
		}
		b.WriteString(cleaned)
		b.WriteByte('\n')
	}
	return b.String()
}

// tarSourceTree streams the directory at root into a tar archive whose entries
// are prefixed with "src/", so extracting at "/" places them under /src.
func tarSourceTree(root string) (io.ReadCloser, error) {
	if _, err := os.Stat(root); err != nil {
		return nil, err
	}

	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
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

			linkTarget := ""
			if info.Mode()&os.ModeSymlink != 0 {
				if linkTarget, err = os.Readlink(path); err != nil {
					return err
				}
			}
			hdr, err := tar.FileInfoHeader(info, linkTarget)
			if err != nil {
				return err
			}
			name := "src/" + filepath.ToSlash(rel)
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
		if err := tw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()

	return pr, nil
}
