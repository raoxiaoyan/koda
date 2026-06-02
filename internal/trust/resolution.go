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

type BuildSpec struct {
	Enabled     bool
	ContextPath string
	StagePath   string
	BuildArgs   map[string]string
	Labels      map[string]string
	Content     []byte
}

type Resolution struct {
	Enabled      bool
	ResolvedPath string
	SHA256       string
	Build        BuildSpec
	Runtime      RuntimeSpec

	resolved *cacert.Resolved
}

func ResolveOptional(path string) (*Resolution, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return &Resolution{Build: disabledBuildSpec()}, nil
	}

	resolved, err := cacert.ResolveOptional(trimmed)
	if err != nil {
		return nil, fmt.Errorf("custom CA certificate: %w", err)
	}
	if resolved == nil {
		return &Resolution{Build: disabledBuildSpec()}, nil
	}

	runtimeEnv := map[string]string{}
	cacert.ApplyRuntimeEnv(runtimeEnv)
	buildSpec := disabledBuildSpec()
	buildSpec.Enabled = true
	buildSpec.BuildArgs[cacert.BuildArgEnabled] = cacert.EnabledBuildArgValue
	buildSpec.BuildArgs[cacert.BuildArgSHA256] = resolved.SHA256
	buildSpec.Labels[cacert.ImageLabelSHA256] = resolved.SHA256
	buildSpec.Content = resolved.Content

	return &Resolution{
		Enabled:      true,
		ResolvedPath: resolved.HostPath,
		SHA256:       resolved.SHA256,
		Build:        buildSpec,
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

func disabledBuildSpec() BuildSpec {
	return BuildSpec{
		ContextPath: cacert.BuildContextPath,
		StagePath:   cacert.BuildStagePath,
		BuildArgs: map[string]string{
			cacert.BuildArgEnabled: cacert.DisabledBuildArgValue,
			cacert.BuildArgSHA256:  "",
		},
		Labels: map[string]string{
			cacert.ImageLabelSHA256: "",
		},
	}
}
