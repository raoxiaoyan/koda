package runtime

import (
	"context"
	"fmt"
	"strings"
	"time"

	dockertypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"


)

// removeContainer is a package-level helper so narrow executors can stop and
// remove a container without holding a full *Environment.
func removeContainer(ctx context.Context, cli *dockerclient.Client, name string) error {
	timeout := 5
	cli.ContainerStop(ctx, name, container.StopOptions{Timeout: &timeout}) //nolint:errcheck
	return cli.ContainerRemove(ctx, name, container.RemoveOptions{Force: true})
}

func (e *Environment) removeContainer(ctx context.Context, name string) error {
	return removeContainer(ctx, e.cli, name)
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

	for _, ctr := range containers {
		name, target, ok := composeManagedContainer(ctr, prefix, e.composeProjectName())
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

func (e *Environment) removeNamespaceVolumes(ctx context.Context) ([]string, error) {
	volumes, err := e.cli.VolumeList(ctx, dockervolume.ListOptions{})
	if err != nil {
		return nil, err
	}

	prefix := e.ns.Base + "-"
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

		if err := e.cli.VolumeRemove(ctx, vol.Name, true); err != nil {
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

func matchingNamespaceContainerName(names []string, prefix string) (string, bool) {
	for _, name := range names {
		trimmed := strings.TrimPrefix(name, "/")
		if strings.HasPrefix(trimmed, prefix) {
			return trimmed, true
		}
	}
	return "", false
}

// fetchContainerLogs is a package-level helper for narrow executors.
func fetchContainerLogs(cli *dockerclient.Client, containerID string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reader, err := cli.ContainerLogs(ctx, containerID, container.LogsOptions{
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

func (e *Environment) fetchContainerLogs(containerID string) string {
	return fetchContainerLogs(e.cli, containerID)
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
