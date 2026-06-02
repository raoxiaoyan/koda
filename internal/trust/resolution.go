package trust

import (
	"fmt"
	"strings"

	"github.com/kong/koda/internal/cacert"
)

type RuntimeSpec struct {
	Source string
	Target string
	Env    map[string]string
}

type Resolution struct {
	Enabled      bool
	ResolvedPath string
	SHA256       string
	Runtime      RuntimeSpec

	resolved *cacert.Resolved
}

func ResolveOptional(path string) (*Resolution, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return &Resolution{}, nil
	}

	resolved, err := cacert.ResolveOptional(trimmed)
	if err != nil {
		return nil, fmt.Errorf("custom CA certificate: %w", err)
	}
	if resolved == nil {
		return &Resolution{}, nil
	}

	runtimeEnv := map[string]string{}
	cacert.ApplyRuntimeEnv(runtimeEnv)

	return &Resolution{
		Enabled:      true,
		ResolvedPath: resolved.HostPath,
		SHA256:       resolved.SHA256,
		Runtime: RuntimeSpec{
			Source: resolved.HostPath,
			Target: cacert.RuntimeMountPath,
			Env:    runtimeEnv,
		},
		resolved: resolved,
	}, nil
}

func (r *Resolution) ResolvedCACert() *cacert.Resolved {
	if r == nil {
		return nil
	}
	return r.resolved
}
