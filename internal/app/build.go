package app

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/image"
	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

// BuildOptions carries the caller-supplied options for koda build.
type BuildOptions struct {
	// NoCache disables Docker layer caching. Implies Force when true.
	NoCache bool
	// Force forces a rebuild without Docker cache and refreshes the
	// version-specific Dockerfile from the current template.
	Force bool
	// DockerfilePath is an explicit path to a custom Dockerfile; "" means
	// use the version-specific or embedded Dockerfile.
	DockerfilePath string
}

// BuildExecutionPlan contains all resolved inputs for a koda build invocation.
// It is produced once by PrepareBuild and consumed by Execute. The plan is
// intentionally inspectable so doctor can report the same effective inputs.
type BuildExecutionPlan struct {
	Config  ResolvedConfig
	Image   builder.ImageSpec
	Trust   trust.TrustResolution
	NoCache bool

	cli *dockerclient.Client
	env *runtime.Environment // for asset validation
}

// PrepareBuild resolves all build inputs for the given Kong version and options,
// returning a BuildExecutionPlan. The plan can be inspected or executed directly.
func (c *Context) PrepareBuild(ctx context.Context, kv *versions.KongVersion, opts BuildOptions) (BuildExecutionPlan, error) {
	env, err := c.MakeEnvironment(ctx, kv)
	if err != nil {
		return BuildExecutionPlan{}, fmt.Errorf("preparing build environment: %w", err)
	}

	baseImg := c.Config.Gateway.Image
	if baseImg == "" {
		if !kv.HasImageForEdition(c.Config.Gateway.Edition) {
			return BuildExecutionPlan{}, fmt.Errorf("no %s image configured for Kong %s",
				c.Config.Gateway.Edition, kv.Version)
		}
		baseImg = kv.ImageRef(c.Config.Gateway.Edition)
	}

	testImg := env.ResolveTestImage()

	dockerfilePath := opts.DockerfilePath
	if dockerfilePath == "" {
		dockerfilePath = env.ResolveDockerfile(opts.Force)
	}

	noCache := opts.NoCache || opts.Force

	return BuildExecutionPlan{
		Config: c.Config,
		Image: builder.ImageSpec{
			BaseImage:      baseImg,
			TestImage:      testImg,
			DockerfilePath: dockerfilePath,
			Trust:          c.Trust.Build,
		},
		Trust:   c.Trust,
		NoCache: noCache,
		cli:     c.cli,
		env:     env,
	}, nil
}

// Execute carries out the build described by the plan: pulls the base image,
// optionally removes a stale cached test image, and builds the test image.
func (p BuildExecutionPlan) Execute(ctx context.Context) error {
	log.Step("Pulling base image %s", p.Image.BaseImage)
	if err := pullBaseImage(ctx, p.cli, p.Image.BaseImage); err != nil {
		return fmt.Errorf("pulling base image: %w", err)
	}

	if err := p.env.PrepareAssets(ctx); err != nil {
		log.Warnf("Configured test assets are not ready: %v", err)
		log.Warnf("koda build will continue, but koda up / koda run may fail until assets are fixed")
	}

	log.Info("Building test image",
		"kong", p.Config.Gateway.Version,
		"edition", p.Config.Gateway.Edition,
		"base", p.Image.BaseImage,
		"test", p.Image.TestImage,
		"no-cache", p.NoCache,
	)

	if p.NoCache && builder.ImageExists(ctx, p.cli, p.Image.TestImage) {
		log.Step("Removing cached image %s (forced rebuild)", p.Image.TestImage)
		if _, err := p.cli.ImageRemove(ctx, p.Image.TestImage, image.RemoveOptions{Force: true}); err != nil {
			log.Warnf("Could not remove %s: %v", p.Image.TestImage, err)
		}
	}

	if err := builder.BuildTestImage(ctx, p.cli, p.Image, p.NoCache); err != nil {
		log.ClassifyError(err)
		return err
	}

	log.Success("Test image ready", "image", p.Image.TestImage)
	log.Infof("Run 'koda run' to execute tests with this image")
	return nil
}

// pullBaseImage pulls ref if it is not already present in the local daemon.
func pullBaseImage(ctx context.Context, cli *dockerclient.Client, ref string) error {
	_, _, err := cli.ImageInspectWithRaw(ctx, ref)
	if err == nil {
		log.Debugf("Image %s found in local cache", ref)
		return nil
	}
	reader, err := cli.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		return err
	}
	defer reader.Close()
	return log.StreamPullOutput(reader, ref)
}
