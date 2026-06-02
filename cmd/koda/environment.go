package main

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/image"
	dockerclient "github.com/docker/docker/client"
	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/log"
)

func newUpCmd() *cobra.Command {
	var uid int

	cmd := &cobra.Command{
		Use:   "up",
		Short: "Start the test environment (postgres, network, test image build/pull)",
		Long: `Start the Kong test environment.

On first run, builds the test image (Kong + busted) and caches it locally.
To force a rebuild and refresh the exported version-specific Dockerfile,
run 'koda build --force' first, then run 'koda up'.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := setup()
			if err != nil {
				return err
			}
			if uid > 0 {
				e.cfg.Runtime.UID = uid
			}
			kv, err := e.resolveVersion()
			if err != nil {
				return err
			}
			env, err := e.makeEnv(kv)
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()
			if err := env.Up(ctx, e.projectPath); err != nil {
				log.ClassifyError(err)
				return err
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&uid, "uid", 0, "Override host UID for volume ownership (auto-detected by default)")
	return cmd
}

func newDownCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "down",
		Short: "Stop and remove all containers and networks",
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := setup()
			if err != nil {
				return err
			}
			kv, err := e.resolveVersion()
			if err != nil {
				return err
			}
			env, err := e.makeEnv(kv)
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()
			return env.Down(ctx)
		},
	}
}

func newBuildCmd() *cobra.Command {
	var noCache bool
	var dockerfilePath string
	var force bool

	cmd := &cobra.Command{
		Use:   "build",
		Short: "Build (or rebuild) the Kong test image (Kong + busted)",
		Long: fmt.Sprintf(`Build the koda test image for the configured Kong version.

The test image contains Kong + busted + a Lua/Rust build toolchain. It does
NOT contain the spec tree (helpers/fixtures/bin/busted) — those are
materialized into a host cache by koda and bind-mounted into the container at
runtime (see koda.yaml assets section and 'koda cache' subcommands). The build
warns when the configured asset source cannot be prepared yet, but still
continues so you can rebuild the image independently of asset issues.

Image naming:
  koda-<buildSpec>-<edition>:<kongVersion>
	e.g. koda-%s-ee:3.9.1.0 (enterprise) or koda-%s-ce:3.9.0 (oss).

Use this command to:
  - Force a rebuild after changing the Dockerfile
  - Refresh versions/{version}/Dockerfile.test from the current template with --force
  - Use a custom Dockerfile with extra dependencies
  - Rebuild after a Kong version update

Examples:
  koda build                                  # build with embedded Dockerfile (cache hit if already built)
  koda build --force                          # rebuild image without docker cache
  koda build -f                               # short form of --force
  koda build --no-cache                       # rebuild image without docker cache
  koda build --dockerfile ./my-Dockerfile     # use custom Dockerfile
	koda build --kong-version 3.7.1             # build for a specific version`, buildinfo.BuildSpec, buildinfo.BuildSpec),
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := setup()
			if err != nil {
				return err
			}
			kv, err := e.resolveVersion()
			if err != nil {
				return err
			}
			runtimeEnv, err := e.makeEnv(kv)
			if err != nil {
				return err
			}
			effectiveNoCache := noCache || force

			baseImg := e.cfg.Gateway.Image
			if baseImg == "" {
				if !kv.HasImageForEdition(e.cfg.Gateway.Edition) {
					return fmt.Errorf("no %s image configured for Kong %s", e.cfg.Gateway.Edition, kv.Version)
				}
				baseImg = kv.ImageRef(e.cfg.Gateway.Edition)
			}

			ctx, cancel := sigctx()
			defer cancel()

			log.Step("Pulling base image %s", baseImg)
			if err := pullImageForBuild(ctx, e.cli, baseImg); err != nil {
				return fmt.Errorf("pulling base image: %w", err)
			}

			warnInvalidAssetsForBuild(ctx, runtimeEnv)

			testImg := runtimeEnv.ResolveTestImage()

			resolvedDockerfilePath := dockerfilePath
			if resolvedDockerfilePath == "" {
				resolvedDockerfilePath = runtimeEnv.ResolveDockerfile(force)
			}

			log.Info("Building test image",
				"kong", kv.Version,
				"edition", e.cfg.Gateway.Edition,
				"base", baseImg,
				"test", testImg,
				"no-cache", effectiveNoCache,
				"force", force,
			)

			if effectiveNoCache && builder.ImageExists(ctx, e.cli, testImg) {
				log.Step("Removing cached image %s (forced rebuild)", testImg)
				if _, err := e.cli.ImageRemove(ctx, testImg, image.RemoveOptions{Force: true}); err != nil {
					log.Warnf("Could not remove %s: %v", testImg, err)
				}
			}

			trustResolution, err := runtimeEnv.TrustResolution()
			if err != nil {
				return err
			}

			if err := builder.BuildTestImageWithTrust(ctx, e.cli, baseImg, testImg, resolvedDockerfilePath, trustResolution, effectiveNoCache); err != nil {
				log.ClassifyError(err)
				return err
			}

			log.Success("Test image ready", "image", testImg)
			log.Infof("Run 'koda run' to execute tests with this image")
			return nil
		},
	}

	cmd.Flags().BoolVar(&noCache, "no-cache", false, "Force rebuild without using Docker layer cache")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "Force a rebuild without Docker cache; also refreshes versions/{version}/Dockerfile.test")
	cmd.Flags().StringVar(&dockerfilePath, "dockerfile", "", "Path to a custom Dockerfile (default: embedded Dockerfile.test)")
	return cmd
}

func pullImageForBuild(ctx context.Context, cli *dockerclient.Client, ref string) error {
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
