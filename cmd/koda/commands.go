package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/docker/docker/api/types/image"
	dockerclient "github.com/docker/docker/client"
	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/app"
	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/matrix"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/versions"
)

type matrixRunner struct {
	ctx  *app.CommandContext
	args []string
}

func (r matrixRunner) RunVersion(ctx context.Context, kv *versions.KongVersion) matrix.Result {
	start := time.Now()
	result := matrix.Result{Version: kv.Version, DB: "postgres"}

	env, err := r.ctx.RuntimeEnvironment(kv)
	if err != nil {
		result.Err = err
		return result
	}
	if err := env.Up(ctx, r.ctx.ProjectPath); err != nil {
		result.Err = err
		return result
	}
	defer env.Down(context.Background()) //nolint:errcheck

	runtimeSpec, err := env.ResolveRuntimeSpec(r.ctx.ProjectPath, true, nil)
	if err != nil {
		result.Err = err
		return result
	}
	if err := env.Operations().RunTests(ctx, runtimeSpec, r.args); err != nil {
		result.Err = err
		result.Failed = 1
	} else {
		result.Passed = 1
	}
	result.Elapsed = time.Since(start)
	return result
}

func toLogMatrixResults(results []matrix.Result) []log.MatrixResult {
	converted := make([]log.MatrixResult, len(results))
	for i, result := range results {
		converted[i] = log.MatrixResult{
			Version: result.Version,
			DB:      result.DB,
			Passed:  result.Passed,
			Failed:  result.Failed,
			Elapsed: result.Elapsed,
			Err:     result.Err,
		}
	}
	return converted
}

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
			commandCtx, err := app.SetupCommandContext(resolveInputFromFlags())
			if err != nil {
				return err
			}
			if uid > 0 {
				commandCtx.Config.Runtime.UID = uid
			}
			_, env, err := commandCtx.ResolveRuntimeEnvironment()
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()
			if err := env.Up(ctx, commandCtx.ProjectPath); err != nil {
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
			commandCtx, err := app.SetupCommandContext(resolveInputFromFlags())
			if err != nil {
				return err
			}
			_, env, err := commandCtx.ResolveRuntimeEnvironment()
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
			commandCtx, err := app.SetupCommandContext(resolveInputFromFlags())
			if err != nil {
				return err
			}
			kv, runtimeEnv, err := commandCtx.ResolveRuntimeEnvironment()
			if err != nil {
				return err
			}
			plan, err := app.PrepareBuild(app.BuildPrepareInput{
				Config:         commandCtx.Resolved,
				Version:        kv,
				Planner:        runtimeEnv,
				Force:          force,
				NoCache:        noCache,
				DockerfilePath: dockerfilePath,
			})
			if err != nil {
				return err
			}

			ctx, cancel := sigctx()
			defer cancel()

			log.Step("Pulling base image %s", plan.Image.BaseImage)
			if err := pullImageForBuild(ctx, commandCtx.Docker, plan.Image.BaseImage); err != nil {
				return fmt.Errorf("pulling base image: %w", err)
			}

			warnInvalidAssetsForBuild(ctx, runtimeEnv.Volumes())

			log.Info("Building test image",
				"kong", plan.Version.Version,
				"edition", plan.Image.Edition,
				"base", plan.Image.BaseImage,
				"test", plan.Image.TestImage,
				"no-cache", plan.NoCache,
				"force", plan.Force,
			)

			if plan.NoCache && builder.ImageExists(ctx, commandCtx.Docker, plan.Image.TestImage) {
				log.Step("Removing cached image %s (forced rebuild)", plan.Image.TestImage)
				if _, err := commandCtx.Docker.ImageRemove(ctx, plan.Image.TestImage, image.RemoveOptions{Force: true}); err != nil {
					log.Warnf("Could not remove %s: %v", plan.Image.TestImage, err)
				}
			}

			if err := builder.BuildImageSpec(ctx, commandCtx.Docker, plan.Image, plan.NoCache); err != nil {
				log.ClassifyError(err)
				return err
			}

			log.Success("Test image ready", "image", plan.Image.TestImage)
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

func newRunCmd() *cobra.Command {
	var autoUp bool
	cmd := &cobra.Command{
		Use:   "run [-- busted-args...]",
		Short: "Run plugin tests (busted via resty) inside the Kong container",
		Long: `Run plugin tests inside the koda test image.

The test image (koda-<buildSpec>-<edition>:<kongVersion>) is built once by
'koda build'. 'koda run' reuses that image directly. If the image is missing
(e.g. you skipped 'koda build'), koda transparently builds it once before
running tests so the happy path always works.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			commandCtx, err := app.SetupCommandContext(resolveInputFromFlags())
			if err != nil {
				return err
			}
			kv, env, err := commandCtx.ResolveRuntimeEnvironment()
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()

			bustedArgs := args
			if cmd.ArgsLenAtDash() >= 0 {
				bustedArgs = args[cmd.ArgsLenAtDash():]
			}

			plan, err := app.PrepareRun(ctx, app.RunPrepareInput{
				Config:      commandCtx.Resolved,
				Version:     kv,
				Planner:     env,
				ProjectPath: commandCtx.ProjectPath,
				AutoUp:      autoUp,
				BustedArgs:  bustedArgs,
			})
			if err != nil {
				return err
			}

			if plan.AutoUp {
				if err := env.Up(ctx, commandCtx.ProjectPath); err != nil {
					log.ClassifyError(err)
					return err
				}
			} else {
				if _, err := env.Images().EnsureTestImage(ctx, plan.Image); err != nil {
					log.ClassifyError(err)
					return err
				}
			}

			if err := env.Operations().RunTests(ctx, plan.Runtime, plan.BustedArgs); err != nil {
				log.ClassifyError(err)
				return err
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&autoUp, "auto-up", true, "Automatically start environment if not running")
	return cmd
}

func newMatrixCmd() *cobra.Command {
	matrixCmd := &cobra.Command{
		Use:   "test",
		Short: "Run tests (use --matrix for concurrent multi-version testing)",
	}

	var matrixMode bool
	var mode string

	run := &cobra.Command{
		Use:   "run [-- busted-args...]",
		Short: "Run tests; add --matrix for concurrent multi-version matrix",
		RunE: func(cmd *cobra.Command, args []string) error {
			commandCtx, err := app.SetupCommandContext(resolveInputFromFlags())
			if err != nil {
				return err
			}

			bustedArgs := args
			if cmd.ArgsLenAtDash() >= 0 {
				bustedArgs = args[cmd.ArgsLenAtDash():]
			}

			if !matrixMode {
				_, env, err := commandCtx.ResolveRuntimeEnvironment()
				if err != nil {
					return err
				}
				ctx, cancel := sigctx()
				defer cancel()
				if err := env.Up(ctx, commandCtx.ProjectPath); err != nil {
					log.ClassifyError(err)
					return err
				}
				defer env.Down(context.Background()) //nolint:errcheck
				runtimeSpec, err := env.ResolveRuntimeSpec(commandCtx.ProjectPath, true, nil)
				if err != nil {
					return err
				}
				return env.Operations().RunTests(ctx, runtimeSpec, bustedArgs)
			}

			kvs, err := matrix.ResolveVersions(commandCtx.Config, commandCtx.Registry)
			if err != nil {
				return err
			}

			concurrency := commandCtx.Config.Matrix.Concurrency
			if concurrency <= 0 {
				concurrency = 4
			}

			versionNames := make([]string, len(kvs))
			for i, kv := range kvs {
				versionNames[i] = kv.Version
			}
			log.Info("Matrix test",
				"versions", strings.Join(versionNames, ", "),
				"concurrency", concurrency,
				"mode", mode)

			ctx, cancel := sigctx()
			defer cancel()

			coordinator := matrix.Coordinator{Concurrency: concurrency, Runner: matrixRunner{ctx: commandCtx, args: bustedArgs}}
			results := coordinator.Run(ctx, kvs)
			log.PrintMatrixSummary(toLogMatrixResults(results))

			if matrix.HasFailures(results) {
				os.Exit(1)
			}
			return nil
		},
	}
	run.Flags().BoolVar(&matrixMode, "matrix", false, "Run concurrently across all compatible Kong versions")
	run.Flags().StringVar(&mode, "mode", "parallel", "parallel or serial")
	matrixCmd.AddCommand(run)
	return matrixCmd
}

func newShellCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "exec",
		Aliases: []string{"shell"},
		Short:   "Open an interactive bash shell inside the Kong container",
		RunE: func(cmd *cobra.Command, _ []string) error {
			commandCtx, err := app.SetupCommandContext(resolveInputFromFlags())
			if err != nil {
				return err
			}
			_, env, err := commandCtx.ResolveRuntimeEnvironment()
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()
			runtimeSpec, err := env.ResolveRuntimeSpec(commandCtx.ProjectPath, false, nil)
			if err != nil {
				return err
			}
			return env.Operations().Shell(ctx, runtimeSpec)
		},
	}
}

const defaultTailFile = "/kong/servroot/logs/error.log"

func newTailCmd() *cobra.Command {
	var lines int
	var follow bool
	var service string
	var filePath string

	cmd := &cobra.Command{
		Use:   "tail [file-or-dir-or-glob]",
		Short: "Show Kong error.log or another file, directory, or glob through a temporary Kong helper container",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && cmd.Flags().Changed("file") {
				return fmt.Errorf("specify the tail file either as a positional argument or with --file, not both")
			}

			commandCtx, err := app.SetupCommandContext(resolveInputFromFlags())
			if err != nil {
				return err
			}
			_, env, err := commandCtx.ResolveRuntimeEnvironment()
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()

			if !cmd.Flags().Changed("lines") && commandCtx.Config.Output.ErrorLogTail > 0 {
				lines = commandCtx.Config.Output.ErrorLogTail
			}

			if service != "" {
				log.Warnf("--service is ignored; koda tail always uses a temporary Kong helper container")
			}

			if len(args) == 1 {
				filePath = args[0]
			}

			runtimeSpec, err := env.ResolveRuntimeSpec(commandCtx.ProjectPath, true, nil)
			if err != nil {
				return err
			}
			content, err := env.Operations().TailFile(ctx, runtimeSpec, filePath, lines, follow)
			if err != nil {
				log.Warnf("Tail failed: %v", err)
				log.Infof("Run 'koda run' first, or use 'koda tail -f' while tests are starting")
				return nil
			}

			if !follow {
				fmt.Print(content)
			}
			return nil
		},
	}
	cmd.Flags().IntVarP(&lines, "lines", "n", 50, "Number of log lines to show (0 = all)")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Follow file output in real time")
	cmd.Flags().StringVarP(&service, "service", "s", "", "Deprecated: ignored; tail always reads through a temporary Kong helper container")
	cmd.Flags().StringVar(&filePath, "file", defaultTailFile, "Absolute file path, directory, or quoted glob pattern inside the container")
	return cmd
}

func newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check that your environment is correctly set up for Koda",
		RunE: func(cmd *cobra.Command, _ []string) error {
			log.Init(flagVerbose, flagNoColor)
			log.Info("Running environment checks")
			log.Divider()

			allOK := true
			commandCtx, setupErr := app.SetupCommandContext(resolveInputFromFlags())
			var doctorPlan *app.DoctorExecutionPlan
			var runtimeEnv *runtime.Environment
			var licenseStatus app.GatewayLicenseStatus
			var licenseErr error

			if setupErr == nil {
				resolvedKV, resolvedErr := commandCtx.ResolveVersion()
				if resolvedErr != nil {
					log.Error("Could not resolve Kong version", "err", resolvedErr)
					allOK = false
				} else {
					runtimeEnv, setupErr = commandCtx.RuntimeEnvironment(resolvedKV)
					if setupErr != nil {
						log.Error("Could not prepare runtime environment", "err", setupErr)
						allOK = false
					} else {
						var planErr error
						doctorPlan, planErr = app.PrepareDoctor(context.Background(), app.DoctorPrepareInput{
							Config:      commandCtx.Resolved,
							Version:     resolvedKV,
							Planner:     runtimeEnv,
							ProjectPath: commandCtx.ProjectPath,
						})
						if planErr != nil {
							log.Error("Could not prepare doctor execution plan", "err", planErr)
							allOK = false
						}
					}
				}
			}
			if setupErr == nil {
				info, err := commandCtx.Docker.Info(context.Background())
				if err != nil {
					log.Error("Docker daemon not reachable", "err", err)
					allOK = false
				} else {
					host := os.Getenv("DOCKER_HOST")
					if host == "" {
						host = "/var/run/docker.sock"
					}
					log.Success("Docker daemon running", "server", info.ServerVersion, "socket", host)
				}
			} else {
				log.Error("Docker daemon: could not connect", "err", setupErr)
				allOK = false
			}

			if setupErr == nil {
				uid := runtime.ResolveUID(&commandCtx.Config.Runtime)
				log.Success("Host UID/GID detected", "uid", uid)
			}

			if setupErr == nil {
				all := commandCtx.Registry.All()
				vers := make([]string, len(all))
				for i, kv := range all {
					vers[i] = kv.Version
				}
				log.Success("Version registry loaded", "count", len(all), "versions", strings.Join(vers, ", "))
			}

			if setupErr == nil {
				licenseStatus, licenseErr = app.InspectGatewayLicense(commandCtx.Config)
				switch {
				case licenseErr != nil:
					log.Error("Gateway license invalid", "err", licenseErr)
					allOK = false
				case licenseStatus.Source != "":
					log.Success("Gateway license resolved", "source", licenseStatus.Source, "bytes", licenseStatus.Bytes)
				default:
					log.Warn("Gateway license not configured (OSS mode only)")
				}
			}

			if setupErr == nil {
				if commandCtx.ConfigMeta.ConfigFileFound {
					log.Success("Config file found", "path", commandCtx.ConfigMeta.ConfigFilePath)
				} else {
					log.Warn("No koda.yaml found — using defaults", "path", config.ConfigPath(commandCtx.ProjectPath))
					log.Infof("Run 'koda init' to create one")
				}
				log.Info("Active config", "version", commandCtx.Config.Gateway.Version, "edition", commandCtx.Config.Gateway.Edition, "image", commandCtx.Config.Gateway.Image)
			}

			if setupErr == nil {
				if strings.TrimSpace(commandCtx.Config.Runtime.CustomCACert) == "" {
					log.Info("Custom CA certificate not configured")
				} else if doctorPlan != nil && doctorPlan.Trust != nil && doctorPlan.Trust.Enabled {
					fingerprint := doctorPlan.Trust.SHA256
					if len(fingerprint) > 12 {
						fingerprint = fingerprint[:12]
					}
					log.Success("Custom CA certificate valid", "path", doctorPlan.Trust.ResolvedPath, "sha256", fingerprint)
				} else {
					log.Error("Custom CA certificate invalid", "err", fmt.Errorf("could not resolve trust plan"))
					allOK = false
				}
			}

			if setupErr == nil {
				if doctorPlan != nil {
					assetsResolution := doctorPlan.Assets
					if assetsResolution.Source != "" {
						sourceSuffix := ""
						if assetsResolution.Source == assets.SourceLocal {
							sourceSuffix = ":" + assetsResolution.Mode.String()
						}
						log.Info("Assets source", "source", string(assetsResolution.Source)+sourceSuffix, "reason", assetsResolution.Reason)
					}
				}
				if runtimeEnv != nil {
					if err := validateAssetsForBuild(context.Background(), runtimeEnv.Volumes()); err != nil {
						log.Error("Configured test assets invalid", "err", err)
						allOK = false
					} else {
						log.Success("Configured test assets validated")
					}
				}
			}

			if setupErr == nil && commandCtx.Config.Gateway.Edition == "enterprise" {
				if doctorPlan != nil && doctorPlan.Version != nil {
					eeImg := doctorPlan.Image.BaseImage
					if eeImg != ":" {
						log.Success("EE image configured", "image", eeImg)
					} else {
						log.Error("EE image not configured", "version", doctorPlan.Version.Version)
						allOK = false
					}
				} else {
					log.Error("Could not resolve Kong version from configured image", "err", fmt.Errorf("doctor execution plan unavailable"))
					allOK = false
				}
				if licenseStatus.Source == "" {
					log.Error("Enterprise edition selected but no gateway license is configured")
					allOK = false
				}
				if licenseErr != nil {
					log.Error("Enterprise edition selected but the configured gateway license is invalid")
					allOK = false
				}
			}

			log.Divider()
			if allOK {
				log.Success("All checks passed — you're ready to run koda!")
			} else {
				log.Error("Some checks failed — see above for details")
				return fmt.Errorf("doctor found issues")
			}
			return nil
		},
	}
}

func newInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Generate koda.yaml and test scaffolding in the current directory",
		RunE: func(cmd *cobra.Command, _ []string) error {
			projectPath, _ := os.Getwd()
			if flagProject != "" {
				projectPath = flagProject
			}
			configPath := filepath.Join(projectPath, "koda.yaml")
			if _, err := os.Stat(configPath); err == nil {
				log.Warnf("koda.yaml already exists at %s — skipping", configPath)
				return nil
			}
			content := `version: "2.0"
project: "my-kong-plugin"

gateway:
  version: "3.9.0"
  # edition is optional; 3-part versions infer oss, 4-part versions infer enterprise.
  # edition: "oss"
  # image: "kong-ee:local"
  # license_path: "./license.json"

# Where to materialize the /kong test-asset tree. Leave unset to let koda
# pick the best source automatically (pongo for released versions, local for
# dev / dev-ee aliases). See README "Spec assets and cache" for the full
# priority list, and docs/design/assets-simplification.md for the local
# behaviour matrix.
# assets: "pongo@master"   # registry | pongo[@ref] | local[@ref]
# assets_path: "../kong"   # local Kong checkout path (local source only)

services:
  postgres: true

plugins:
  - name: "my-plugin"
    type: "lua"
    path: "."

test:
  spec_dir: "spec"

output:
  junit_path: "test-results/junit.xml"
`
			if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
				return fmt.Errorf("writing koda.yaml: %w", err)
			}
			log.Success("Created koda.yaml", "path", configPath)

			gitignorePath := filepath.Join(projectPath, ".gitignore")
			if data, err := os.ReadFile(gitignorePath); err == nil {
				if !strings.Contains(string(data), ".koda/vendor") {
					f, err := os.OpenFile(gitignorePath, os.O_APPEND|os.O_WRONLY, 0644)
					if err == nil {
						fmt.Fprintln(f, "\n# koda vendor directory (busted + test deps)")
						fmt.Fprintln(f, ".koda/vendor/")
						f.Close()
						log.Success("Added .koda/vendor/ to .gitignore")
					}
				}
			}

			specDir := filepath.Join(projectPath, "spec")
			if _, err := os.Stat(specDir); os.IsNotExist(err) {
				os.MkdirAll(specDir, 0755) //nolint:errcheck
				log.Success("Created spec/")
			}
			log.Infof("Run 'koda doctor' to verify your environment")
			return nil
		},
	}
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print koda version",
		Run: func(cmd *cobra.Command, _ []string) {
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "koda %s\n", buildinfo.Version)
			if buildinfo.Commit != "" {
				fmt.Fprintf(out, "commit %s\n", buildinfo.Commit)
			}
			if buildinfo.BuildDate != "" {
				fmt.Fprintf(out, "built %s\n", buildinfo.BuildDate)
			}
			fmt.Fprintln(out, buildinfo.Description)
			fmt.Fprintln(out, buildinfo.RepositoryURL())
		},
	}
}
