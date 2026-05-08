package runtime

import (
	"context"
	"crypto/md5"
	"fmt"
	"path/filepath"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
)

// Namespace provides deterministic, collision-free names for all Docker resources.
type Namespace struct {
	Base string
}

func (ns Namespace) NetworkName() string                 { return ns.Base }
func (ns Namespace) ContainerName(svc string) string     { return ns.Base + "-" + svc }
func (ns Namespace) VolumeName(svc string) string        { return ns.Base + "-" + svc + "-data" }

// NewNamespace creates a namespace from project path + Kong version.
// The MD5 hash ensures different plugin projects never share containers.
func NewNamespace(projectPath, kongVersion string) Namespace {
	abs, _ := filepath.Abs(projectPath)
	hash := fmt.Sprintf("%x", md5.Sum([]byte(abs)))[:8]
	return Namespace{Base: fmt.Sprintf("koda-%s-%s", hash, kongVersion)}
}

// EnsureNetwork creates the isolated bridge network if it doesn't exist.
func EnsureNetwork(ctx context.Context, cli *client.Client, ns Namespace) (string, error) {
	nets, err := cli.NetworkList(ctx, types.NetworkListOptions{
		Filters: filters.NewArgs(),
	})
	if err != nil {
		return "", fmt.Errorf("listing networks: %w", err)
	}
	for _, n := range nets {
		if n.Name == ns.NetworkName() {
			return n.ID, nil
		}
	}

	resp, err := cli.NetworkCreate(ctx, ns.NetworkName(), types.NetworkCreate{
		Driver: "bridge",
		Labels: map[string]string{"koda": "true", "ns": ns.Base},
	})
	if err != nil {
		return "", fmt.Errorf("creating network %q: %w", ns.NetworkName(), err)
	}
	return resp.ID, nil
}

// RemoveNetwork deletes the network, ignoring not-found errors.
func RemoveNetwork(ctx context.Context, cli *client.Client, ns Namespace) error {
	err := cli.NetworkRemove(ctx, ns.NetworkName())
	if err != nil && !client.IsErrNotFound(err) {
		return fmt.Errorf("removing network %q: %w", ns.NetworkName(), err)
	}
	return nil
}
