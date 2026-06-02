package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

type BuildPlanner interface {
	ResolveImageSpec(forceExport bool) (builder.ImageSpec, error)
	TrustResolution() (*trust.Resolution, error)
}

type RuntimePlanner interface {
	BuildPlanner
	ResolveAssets(ctx context.Context) (assets.Resolution, error)
	ResolveRuntimeSpec(projectPath string, pluginReadOnly bool, sidecarEnv map[string]string) (runtime.RuntimeSpec, error)
}

type BuildExecutionPlan struct {
	Config  *ResolvedConfig
	Version *versions.KongVersion
	Image   builder.ImageSpec
	Trust   *trust.Resolution
	Force   bool
	NoCache bool
}

type RunExecutionPlan struct {
	Config     *ResolvedConfig
	Version    *versions.KongVersion
	Assets     assets.Resolution
	Trust      *trust.Resolution
	Image      builder.ImageSpec
	Runtime    runtime.RuntimeSpec
	AutoUp     bool
	BustedArgs []string
}

type DoctorExecutionPlan struct {
	Config  *ResolvedConfig
	Version *versions.KongVersion
	Assets  assets.Resolution
	Trust   *trust.Resolution
	Image   builder.ImageSpec
	Runtime runtime.RuntimeSpec
}

type BuildPrepareInput struct {
	Config         *ResolvedConfig
	Version        *versions.KongVersion
	Planner        BuildPlanner
	Force          bool
	NoCache        bool
	DockerfilePath string
}

type RunPrepareInput struct {
	Config      *ResolvedConfig
	Version     *versions.KongVersion
	Planner     RuntimePlanner
	ProjectPath string
	AutoUp      bool
	BustedArgs  []string
}

type DoctorPrepareInput struct {
	Config      *ResolvedConfig
	Version     *versions.KongVersion
	Planner     RuntimePlanner
	ProjectPath string
}

func PrepareBuild(in BuildPrepareInput) (*BuildExecutionPlan, error) {
	imageSpec, err := in.Planner.ResolveImageSpec(in.Force)
	if err != nil {
		return nil, err
	}
	if override := strings.TrimSpace(in.DockerfilePath); override != "" {
		imageSpec.DockerfilePath = override
	}
	if err := validateImageSpec(imageSpec, in.Version); err != nil {
		return nil, err
	}
	trustResolution, err := in.Planner.TrustResolution()
	if err != nil {
		return nil, err
	}
	return &BuildExecutionPlan{
		Config:  in.Config,
		Version: in.Version,
		Image:   imageSpec,
		Trust:   trustResolution,
		Force:   in.Force,
		NoCache: in.NoCache || in.Force,
	}, nil
}

func PrepareRun(ctx context.Context, in RunPrepareInput) (*RunExecutionPlan, error) {
	trustResolution, err := in.Planner.TrustResolution()
	if err != nil {
		return nil, err
	}
	imageSpec, err := in.Planner.ResolveImageSpec(false)
	if err != nil {
		return nil, err
	}
	if err := validateImageSpec(imageSpec, in.Version); err != nil {
		return nil, err
	}
	runtimeSpec, err := in.Planner.ResolveRuntimeSpec(in.ProjectPath, true, nil)
	if err != nil {
		return nil, err
	}
	assetsResolution, err := in.Planner.ResolveAssets(ctx)
	if err != nil {
		return nil, err
	}
	return &RunExecutionPlan{
		Config:     in.Config,
		Version:    in.Version,
		Assets:     assetsResolution,
		Trust:      trustResolution,
		Image:      imageSpec,
		Runtime:    runtimeSpec,
		AutoUp:     in.AutoUp,
		BustedArgs: append([]string(nil), in.BustedArgs...),
	}, nil
}

func PrepareDoctor(ctx context.Context, in DoctorPrepareInput) (*DoctorExecutionPlan, error) {
	plan := &DoctorExecutionPlan{Config: in.Config, Version: in.Version}

	trustResolution, err := in.Planner.TrustResolution()
	if err != nil {
		return plan, err
	}
	plan.Trust = trustResolution

	imageSpec, err := in.Planner.ResolveImageSpec(false)
	if err != nil {
		return plan, err
	}
	if err := validateImageSpec(imageSpec, in.Version); err != nil {
		return plan, err
	}
	plan.Image = imageSpec

	runtimeSpec, err := in.Planner.ResolveRuntimeSpec(in.ProjectPath, true, nil)
	if err != nil {
		return plan, err
	}
	plan.Runtime = runtimeSpec

	assetsResolution, err := in.Planner.ResolveAssets(ctx)
	if err != nil {
		return plan, err
	}
	plan.Assets = assetsResolution
	return plan, nil
}

func validateImageSpec(imageSpec builder.ImageSpec, version *versions.KongVersion) error {
	if strings.TrimSpace(imageSpec.BaseImage) == "" || imageSpec.BaseImage == ":" {
		resolvedVersion := ""
		if version != nil {
			resolvedVersion = version.Version
		}
		return fmt.Errorf("no %s image configured for Kong %s", imageSpec.Edition, resolvedVersion)
	}
	return nil
}
