package runtime

import (
	"context"
	"strings"

	"github.com/docker/docker/client"

	runtimenetwork "github.com/kong/koda/internal/runtime/network"
)

type Namespace = runtimenetwork.Namespace

func NewNamespace(projectPath, edition, kongVersion string) Namespace {
	return runtimenetwork.NewNamespace(projectPath, edition, kongVersion)
}

func NamespacePrefix() string {
	return runtimenetwork.NamespacePrefix()
}

func LegacyNamespacePrefix() string {
	return runtimenetwork.LegacyNamespacePrefix()
}

func sanitizeNamespaceSegment(value string) string {
	if value == "" {
		return "unknown"
	}
	out := make([]byte, 0, len(value))
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z',
			c >= 'A' && c <= 'Z',
			c >= '0' && c <= '9',
			c == '.', c == '-', c == '_':
			out = append(out, c)
		default:
			out = append(out, '-')
		}
	}
	return strings.Trim(string(out), "-")
}

func EnsureNetwork(ctx context.Context, cli *client.Client, ns Namespace) (string, error) {
	return runtimenetwork.EnsureNetwork(ctx, cli, ns)
}

func RemoveNetwork(ctx context.Context, cli *client.Client, ns Namespace) error {
	return runtimenetwork.RemoveNetwork(ctx, cli, ns)
}

func (x *NetworkExecutor) Ensure(ctx context.Context) (string, error) {
	return EnsureNetwork(ctx, x.cli, x.ns)
}
func (x *NetworkExecutor) Remove(ctx context.Context) error {
	return RemoveNetwork(ctx, x.cli, x.ns)
}
