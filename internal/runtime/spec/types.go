package spec

import (
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"

	runtimenetwork "github.com/kong/koda/internal/runtime/network"
	"github.com/kong/koda/internal/trust"
)

const defaultKongPrefix = "/kong/servroot"

type RuntimeSpec struct {
	Namespace     runtimenetwork.Namespace
	ProjectRoot   string
	KongImage     string
	KongEnv       []string
	Mounts        []mount.Mount
	Trust         trust.RuntimeSpec
	RuntimeVolume string
}

type RuntimeHelperSpec struct {
	KongImage   string
	KongEnv     []string
	Mounts      []mount.Mount
	NetworkMode container.NetworkMode
}

func ResolveMigrationHelperSpec(runtimeSpec RuntimeSpec) RuntimeHelperSpec {
	return RuntimeHelperSpec{
		KongImage: runtimeSpec.KongImage,
		KongEnv:   append([]string(nil), runtimeSpec.KongEnv...),
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: runtimeSpec.RuntimeVolume,
			Target: defaultKongPrefix,
		}},
		NetworkMode: container.NetworkMode(runtimeSpec.Namespace.NetworkName()),
	}
}

func ResolveRuntimeHelperSpec(runtimeSpec RuntimeSpec) RuntimeHelperSpec {
	return RuntimeHelperSpec{
		KongImage: runtimeSpec.KongImage,
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: runtimeSpec.RuntimeVolume,
			Target: defaultKongPrefix,
		}},
	}
}
