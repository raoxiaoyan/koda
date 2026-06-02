package runtime

// cleanup.go handles all Docker resource removal: per-namespace containers and
// volumes, legacy orphan detection/pruning, and the global environment listing.

import (
	"context"
	"fmt"
	"strings"
	"time"

	dockertypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/kong/koda/internal/log"
)

// ── Namespace-scoped removal ──────────────────────────────────────────────────

func (e *Environment) removeContainer(ctx context.Context, name string) error {
	return removeContainer(ctx, e.cli, name)
}

func removeContainer(ctx context.Context, cli *dockerclient.Client, name string) error {
	timeout := 5
	cli.ContainerStop(ctx, name, container.StopOptions{Timeout: &timeout}) //nolint:errcheck
	return cli.ContainerRemove(ctx, name, container.RemoveOptions{Force: true})
}

func (e *Environment) removeNamespaceContainers(ctx context.Context) ([]string, error) {
	containers, err := e.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}

	prefix := e.ns.Base + "-"
	var removed []string
	var removeErrs []string
	seen := make(map[string]struct{})

	composeProject := composeProjectName(e.ns)
	for _, ctr := range containers {
		name, target, ok := composeManagedContainer(ctr, prefix, composeProject)
		if !ok {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}

		if err := e.removeContainer(ctx, target); err != nil {
			if !dockerclient.IsErrNotFound(err) {
				removeErrs = append(removeErrs, fmt.Sprintf("%s: %v", name, err))
			}
			continue
		}
		removed = append(removed, name)
	}

	if len(removeErrs) > 0 {
		return removed, fmt.Errorf(strings.Join(removeErrs, "; "))
	}
	return removed, nil
}

func (x *VolumeExecutor) RemoveNamespaceVolumes(ctx context.Context) ([]string, error) {
	volumes, err := x.cli.VolumeList(ctx, dockervolume.ListOptions{})
	if err != nil {
		return nil, err
	}

	prefix := x.ns.Base + "-"
	var removed []string
	var removeErrs []string
	seen := make(map[string]struct{})

	for _, vol := range volumes.Volumes {
		if vol == nil || !strings.HasPrefix(vol.Name, prefix) {
			continue
		}
		if _, exists := seen[vol.Name]; exists {
			continue
		}
		seen[vol.Name] = struct{}{}

		if err := x.cli.VolumeRemove(ctx, vol.Name, true); err != nil {
			if !dockerclient.IsErrNotFound(err) {
				removeErrs = append(removeErrs, fmt.Sprintf("%s: %v", vol.Name, err))
			}
			continue
		}
		removed = append(removed, vol.Name)
	}

	if len(removeErrs) > 0 {
		return removed, fmt.Errorf(strings.Join(removeErrs, "; "))
	}
	return removed, nil
}

func composeManagedContainer(ctr dockertypes.Container, prefix, composeProject string) (displayName, target string, ok bool) {
	if name, matched := matchingNamespaceContainerName(ctr.Names, prefix); matched {
		return name, name, true
	}
	if ctr.Labels["com.docker.compose.project"] != composeProject {
		return "", "", false
	}
	if len(ctr.Names) > 0 {
		name := strings.TrimPrefix(ctr.Names[0], "/")
		if name != "" {
			return name, ctr.ID, true
		}
	}
	if ctr.ID == "" {
		return "", "", false
	}
	shortID := ctr.ID
	if len(shortID) > 12 {
		shortID = shortID[:12]
	}
	return shortID, ctr.ID, true
}

func matchingNamespaceContainerName(names []string, prefix string) (string, bool) {
	for _, name := range names {
		trimmed := strings.TrimPrefix(name, "/")
		if strings.HasPrefix(trimmed, prefix) {
			return trimmed, true
		}
	}
	return "", false
}

func (e *Environment) fetchContainerLogs(containerID string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reader, err := e.cli.ContainerLogs(ctx, containerID, container.LogsOptions{
		ShowStdout: true, ShowStderr: true, Tail: "100",
	})
	if err != nil {
		return fmt.Sprintf("(could not fetch logs: %v)", err)
	}
	defer reader.Close()
	var buf strings.Builder
	stdcopy.StdCopy(&buf, &buf, reader) //nolint:errcheck
	out := strings.TrimSpace(buf.String())
	if out == "" {
		return "(container produced no output)"
	}
	return out
}

// ListRunningEnvironments lists all koda-managed containers.
func ListRunningEnvironments(ctx context.Context, cli *dockerclient.Client) ([]string, error) {
	ctrs, err := cli.ContainerList(ctx, container.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", "koda=true")),
	})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(ctrs))
	for _, c := range ctrs {
		if len(c.Names) > 0 {
			names = append(names, strings.TrimPrefix(c.Names[0], "/"))
		}
	}
	return names, nil
}

// ── Legacy orphan management ──────────────────────────────────────────────────

// LegacyOrphan describes a docker resource left behind by an older koda
// release (pre BuildSpec naming). It is reported by FindLegacyOrphans so
// `koda cache orphans` can offer to clean them up.
type LegacyOrphan struct {
	Kind string // "image" | "container" | "volume" | "network"
	Name string
	ID   string
}

// FindLegacyOrphans enumerates docker resources whose names match the
// pre-BuildSpec koda naming scheme but no longer follow the current one. It
// is intentionally conservative: only resources clearly named `koda-...` and
// not matching the current `koda-<buildSpec>-` prefix are reported. Resources
// belonging to the current BuildSpec are never returned even if cold.
func FindLegacyOrphans(ctx context.Context, cli *dockerclient.Client) ([]LegacyOrphan, error) {
	current := NamespacePrefix()
	legacy := LegacyNamespacePrefix()
	var out []LegacyOrphan

	images, err := cli.ImageList(ctx, image.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("listing images: %w", err)
	}
	for _, img := range images {
		for _, tag := range img.RepoTags {
			if isLegacyKodaImageTag(tag, current) {
				out = append(out, LegacyOrphan{Kind: "image", Name: tag, ID: img.ID})
			}
		}
	}

	ctrs, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	for _, ctr := range ctrs {
		for _, n := range ctr.Names {
			name := strings.TrimPrefix(n, "/")
			if strings.HasPrefix(name, legacy) && !strings.HasPrefix(name, current) {
				out = append(out, LegacyOrphan{Kind: "container", Name: name, ID: ctr.ID})
				break
			}
		}
	}

	vols, err := cli.VolumeList(ctx, dockervolume.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing volumes: %w", err)
	}
	for _, v := range vols.Volumes {
		if v == nil {
			continue
		}
		if strings.HasPrefix(v.Name, legacy) && !strings.HasPrefix(v.Name, current) {
			out = append(out, LegacyOrphan{Kind: "volume", Name: v.Name})
		}
	}

	nets, err := cli.NetworkList(ctx, dockertypes.NetworkListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing networks: %w", err)
	}
	for _, nw := range nets {
		if strings.HasPrefix(nw.Name, legacy) && !strings.HasPrefix(nw.Name, current) {
			out = append(out, LegacyOrphan{Kind: "network", Name: nw.Name, ID: nw.ID})
		}
	}

	return out, nil
}

// PruneLegacyOrphans removes every orphan returned by FindLegacyOrphans.
// Errors are logged at warn level and the function continues so a single
// missing resource does not block the rest of the cleanup. Returns the slice
// of orphans that were successfully removed.
func PruneLegacyOrphans(ctx context.Context, cli *dockerclient.Client, orphans []LegacyOrphan) []LegacyOrphan {
	var removed []LegacyOrphan
	for _, o := range orphans {
		var err error
		switch o.Kind {
		case "container":
			err = cli.ContainerRemove(ctx, o.ID, container.RemoveOptions{Force: true})
		case "image":
			_, err = cli.ImageRemove(ctx, o.ID, image.RemoveOptions{Force: true, PruneChildren: true})
		case "volume":
			err = cli.VolumeRemove(ctx, o.Name, true)
		case "network":
			err = cli.NetworkRemove(ctx, o.Name)
		}
		if err != nil {
			if dockerclient.IsErrNotFound(err) {
				continue
			}
			log.Warnf("Could not remove legacy %s %q: %v", o.Kind, o.Name, err)
			continue
		}
		removed = append(removed, o)
	}
	return removed
}

// isLegacyKodaImageTag returns true for image tags produced by older koda
// releases (pre BuildSpec naming): `koda/kong*` or `koda/<repo>:<tag>-test`.
// Tags belonging to the current BuildSpec (`koda-<spec>-...`) are excluded.
func isLegacyKodaImageTag(tag, currentPrefix string) bool {
	if strings.HasPrefix(tag, currentPrefix) {
		return false
	}
	if strings.HasPrefix(tag, "koda/") && strings.HasSuffix(tag, "-test") {
		return true
	}
	if strings.HasPrefix(tag, "koda-") && !strings.HasPrefix(tag, currentPrefix) {
		return true
	}
	return false
}
