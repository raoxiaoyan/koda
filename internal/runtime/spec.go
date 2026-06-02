package runtime

import (
	"context"
	"fmt"
	"strings"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/log"
	runtimespec "github.com/kong/koda/internal/runtime/spec"
	"github.com/kong/koda/internal/trust"
)

type RuntimeSpec = runtimespec.RuntimeSpec

type RuntimeHelperSpec = runtimespec.RuntimeHelperSpec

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

func (x *ImageExecutor) PrepareTestImage(ctx context.Context, imageSpec builder.ImageSpec) error {
	baseImg := strings.TrimSpace(imageSpec.BaseImage)
	if baseImg == "" || baseImg == ":" {
		return fmt.Errorf("no %s image configured for Kong %s", imageSpec.Edition, imageSpec.ResolvedVersion)
	}
	log.Step("Pulling base Kong image %s", baseImg)
	if err := x.pullImage(ctx, baseImg); err != nil {
		return fmt.Errorf("pulling %s: %w", baseImg, err)
	}
	if err := builder.EnsureImageSpec(ctx, x.cli, imageSpec); err != nil {
		return err
	}
	return nil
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
		Namespace:     e.ns,
		ProjectRoot:   projectPath,
		KongImage:     e.kongImage(),
		KongEnv:       e.buildKongEnvWithTrust(sidecarEnv, runtimeTrust),
		Mounts:        e.kongMountsWithTrust(projectPath, pluginReadOnly, runtimeTrust),
		Trust:         runtimeTrust,
		RuntimeVolume: e.Volumes().runtimeVolumeName(),
	}, nil
}

func ResolveMigrationHelperSpec(runtimeSpec RuntimeSpec) RuntimeHelperSpec {
	return runtimespec.ResolveMigrationHelperSpec(runtimeSpec)
}

func ResolveRuntimeHelperSpec(runtimeSpec RuntimeSpec) RuntimeHelperSpec {
	return runtimespec.ResolveRuntimeHelperSpec(runtimeSpec)
}
