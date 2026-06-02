package app

import (
	"context"
	"errors"
	"testing"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

type fakeRuntimePlanner struct {
	imageSpec        builder.ImageSpec
	runtimeSpec      runtime.RuntimeSpec
	assetsResolution assets.Resolution
	trustResolution  *trust.Resolution
	assetsErr        error
	imageErr         error
	runtimeErr       error
	trustErr         error
	pluginReadOnly   bool
	projectPath      string
}

func (f *fakeRuntimePlanner) ResolveImageSpec(bool) (builder.ImageSpec, error) {
	return f.imageSpec, f.imageErr
}

func (f *fakeRuntimePlanner) TrustResolution() (*trust.Resolution, error) {
	return f.trustResolution, f.trustErr
}

func (f *fakeRuntimePlanner) ResolveAssets(context.Context) (assets.Resolution, error) {
	return f.assetsResolution, f.assetsErr
}

func (f *fakeRuntimePlanner) ResolveRuntimeSpec(projectPath string, pluginReadOnly bool, sidecarEnv map[string]string) (runtime.RuntimeSpec, error) {
	f.projectPath = projectPath
	f.pluginReadOnly = pluginReadOnly
	if len(sidecarEnv) != 0 {
		return runtime.RuntimeSpec{}, errors.New("unexpected sidecar env")
	}
	return f.runtimeSpec, f.runtimeErr
}

func TestPrepareBuildAppliesDockerfileOverrideAndEffectiveNoCache(t *testing.T) {
	planner := &fakeRuntimePlanner{imageSpec: builder.ImageSpec{BaseImage: "kong:3.9", Edition: "oss", DockerfilePath: "from-spec"}}
	plan, err := PrepareBuild(BuildPrepareInput{
		Version:        &versions.KongVersion{Version: "3.9.0"},
		Planner:        planner,
		Force:          true,
		DockerfilePath: "override.Dockerfile",
	})
	if err != nil {
		t.Fatalf("PrepareBuild: %v", err)
	}
	if !plan.NoCache {
		t.Fatal("expected force build to imply no-cache")
	}
	if plan.Image.DockerfilePath != "override.Dockerfile" {
		t.Fatalf("DockerfilePath = %q, want override.Dockerfile", plan.Image.DockerfilePath)
	}
}

func TestPrepareRunBuildsRuntimePlanWithReadonlyPluginMount(t *testing.T) {
	planner := &fakeRuntimePlanner{
		imageSpec:        builder.ImageSpec{BaseImage: "kong:3.9", Edition: "oss", TestImage: "koda:test"},
		runtimeSpec:      runtime.RuntimeSpec{ProjectRoot: "/tmp/project", KongImage: "koda:test"},
		assetsResolution: assets.Resolution{Source: assets.SourceRegistry, Reason: "default"},
	}
	plan, err := PrepareRun(context.Background(), RunPrepareInput{
		Version:     &versions.KongVersion{Version: "3.9.0"},
		Planner:     planner,
		ProjectPath: "/tmp/project",
		AutoUp:      true,
		BustedArgs:  []string{"spec/foo_spec.lua"},
	})
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if !planner.pluginReadOnly {
		t.Fatal("expected run plan to request read-only plugin mount")
	}
	if planner.projectPath != "/tmp/project" {
		t.Fatalf("projectPath = %q, want /tmp/project", planner.projectPath)
	}
	if len(plan.BustedArgs) != 1 || plan.BustedArgs[0] != "spec/foo_spec.lua" {
		t.Fatalf("unexpected busted args: %#v", plan.BustedArgs)
	}
	if plan.Assets.Source != assets.SourceRegistry {
		t.Fatalf("Assets.Source = %q, want registry", plan.Assets.Source)
	}
}

func TestPrepareDoctorReturnsPartialPlanOnAssetsFailure(t *testing.T) {
	planner := &fakeRuntimePlanner{
		imageSpec:   builder.ImageSpec{BaseImage: "kong:3.9", Edition: "oss", TestImage: "koda:test"},
		runtimeSpec: runtime.RuntimeSpec{KongImage: "koda:test"},
		trustResolution: &trust.Resolution{
			Enabled:      true,
			ResolvedPath: "/tmp/ca.pem",
		},
		assetsErr: errors.New("bad assets"),
	}
	plan, err := PrepareDoctor(context.Background(), DoctorPrepareInput{
		Version:     &versions.KongVersion{Version: "3.9.0"},
		Planner:     planner,
		ProjectPath: "/tmp/project",
	})
	if err == nil {
		t.Fatal("expected PrepareDoctor to fail")
	}
	if plan == nil || plan.Trust == nil || plan.Trust.ResolvedPath != "/tmp/ca.pem" {
		t.Fatal("expected partial doctor plan to retain resolved trust")
	}
	if plan.Image.TestImage != "koda:test" {
		t.Fatalf("Image.TestImage = %q, want koda:test", plan.Image.TestImage)
	}
}
