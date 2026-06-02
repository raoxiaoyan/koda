package runtime

import (
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/trust"
)

type RuntimeSpec struct {
	Namespace   Namespace
	ProjectRoot string
	KongImage   string
	KongEnv     []string
	Mounts      []mount.Mount
	Trust       trust.RuntimeSpec
}

type RuntimeHelperSpec struct {
	KongImage   string
	KongEnv     []string
	Mounts      []mount.Mount
	NetworkMode container.NetworkMode
}

func (e *Environment) ResolveImageSpec(forceExport bool) (builder.ImageSpec, error) {
	trustResolution, err := e.resolveTrust()
	if err != nil {
		return builder.ImageSpec{}, err
	}
	return builder.NewImageSpec(
		e.baseImage(),
		e.kv.Version,
		e.cfg.Gateway.Edition,
		e.ResolveTestImage(),
		e.ensureDockerfile(forceExport),
		trustResolution,
	), nil
}

func (e *Environment) ResolveRuntimeSpec(projectPath string, pluginReadOnly bool, sidecarEnv map[string]string) (RuntimeSpec, error) {
	trustResolution, err := e.resolveTrust()
	if err != nil {
		return RuntimeSpec{}, err
	}
	runtimeTrust := trust.RuntimeSpec{}
	if trustResolution != nil {
		runtimeTrust = trustResolution.Runtime
	}
	return RuntimeSpec{
		Namespace:   e.ns,
		ProjectRoot: projectPath,
		KongImage:   e.kongImage(),
		KongEnv:     e.buildKongEnvWithTrust(sidecarEnv, runtimeTrust),
		Mounts:      e.kongMountsWithTrust(projectPath, pluginReadOnly, runtimeTrust),
		Trust:       runtimeTrust,
	}, nil
}

func (e *Environment) ResolveMigrationSpec() (RuntimeHelperSpec, error) {
	trustResolution, err := e.resolveTrust()
	if err != nil {
		return RuntimeHelperSpec{}, err
	}
	runtimeTrust := trust.RuntimeSpec{}
	if trustResolution != nil {
		runtimeTrust = trustResolution.Runtime
	}
	return RuntimeHelperSpec{
		KongImage: e.kongImage(),
		KongEnv:   e.buildKongEnvWithTrust(nil, runtimeTrust),
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: e.runtimeVolumeName(),
			Target: defaultKongPrefix,
		}},
		NetworkMode: container.NetworkMode(e.ns.NetworkName()),
	}, nil
}

func (e *Environment) ResolveRuntimeHelperSpec() RuntimeHelperSpec {
	return RuntimeHelperSpec{
		KongImage: e.kongImage(),
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: e.runtimeVolumeName(),
			Target: defaultKongPrefix,
		}},
	}
}
