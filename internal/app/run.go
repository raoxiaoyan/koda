package app

import (
	"context"
	"fmt"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

// RunExecutionPlan contains all resolved inputs for runtime commands.
// It is the single orchestration object shared by koda up, run, shell, and tail
// — each command is a subset of the operations the plan can perform.
//
// The plan carries pre-computed decisions so callers execute a spec rather than
// re-resolving configuration.
type RunExecutionPlan struct {
	Config  ResolvedConfig
	Assets  assets.AssetsResolution
	Trust   trust.TrustResolution
	Image   builder.ImageSpec
	Runtime runtime.RuntimeSpec

	env *runtime.Environment
}

// PrepareRun resolves all runtime inputs for the given Kong version and returns
// a RunExecutionPlan. The same plan drives up, run, shell, and tail.
func (c *Context) PrepareRun(ctx context.Context, kv *versions.KongVersion) (RunExecutionPlan, error) {
	env, err := c.MakeEnvironment(ctx, kv)
	if err != nil {
		return RunExecutionPlan{}, fmt.Errorf("preparing run environment: %w", err)
	}

	baseImg := c.Config.Gateway.Image
	if baseImg == "" {
		baseImg = kv.ImageRef(c.Config.Gateway.Edition)
	}

	return RunExecutionPlan{
		Config:  c.Config,
		Assets:  env.AssetsResolution(),
		Trust:   c.Trust,
		Image:   builder.ImageSpec{BaseImage: baseImg, TestImage: env.ResolveTestImage(), Trust: c.Trust.Build},
		Runtime: c.buildRuntimeSpec(kv),
		env:     env,
	}, nil
}

// Up starts postgres, ensures the test image exists, and runs migrations.
func (p RunExecutionPlan) Up(ctx context.Context) error {
	if err := p.env.Up(ctx, p.Config.ProjectRoot); err != nil {
		log.ClassifyError(err)
		return err
	}
	return nil
}

// Down removes all containers and the network for this environment.
func (p RunExecutionPlan) Down(ctx context.Context) error {
	return p.env.Down(ctx)
}

// EnsureTestImage builds the test image if it is not already cached.
// Used by koda run when --auto-up=false to recover from a missing image.
func (p RunExecutionPlan) EnsureTestImage(ctx context.Context) (string, error) {
	img, err := p.env.EnsureTestImage(ctx)
	if err != nil {
		log.ClassifyError(err)
	}
	return img, err
}

// RunTests executes the busted test suite inside the Kong container.
func (p RunExecutionPlan) RunTests(ctx context.Context, bustedArgs []string) error {
	if err := p.env.RunTests(ctx, p.Config.ProjectRoot, bustedArgs); err != nil {
		log.ClassifyError(err)
		return err
	}
	return nil
}

// Shell opens an interactive bash shell inside the Kong container.
func (p RunExecutionPlan) Shell(ctx context.Context) error {
	return p.env.Shell(ctx, p.Config.ProjectRoot)
}

// TailFile reads or follows a file through a temporary Kong helper container.
func (p RunExecutionPlan) TailFile(ctx context.Context, filePath string, lines int, follow bool) (string, error) {
	return p.env.TailFile(ctx, p.Config.ProjectRoot, filePath, lines, follow)
}

// PrepareAssets validates and materializes the configured spec assets.
// Used by koda build to warn when assets are not yet ready.
func (p RunExecutionPlan) PrepareAssets(ctx context.Context) error {
	return p.env.PrepareAssets(ctx)
}

