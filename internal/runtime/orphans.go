package runtime

import (
	"context"
	"fmt"
	"strings"

	dockertypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/log"
)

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
