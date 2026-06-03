package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/docker/docker/api/types/image"
	dockerclient "github.com/docker/docker/client"
	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/app"
	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/versions"
)

// ── Global flags ────────────────────────────────────────────────────────────

var (
	flagKongVersion  string
	flagKongImage    string
	flagEdition      string
	flagProject      string
	flagVerbose      bool
	flagNoColor      bool
	flagAssets       string // shortcut: <source>[@<ref>]
	flagAssetsPath   string
	flagCustomCACert string
)

func main() {
	root := &cobra.Command{
		Use:   "koda",
		Short: buildinfo.Description,
		Long: `Koda is a modern replacement for kong-pongo.

It fixes all known pongo issues and adds multi-language plugin support,
concurrent matrix testing, and a first-class developer experience.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			log.Init(flagVerbose, flagNoColor)
		},
	}

	root.PersistentFlags().StringVar(&flagKongVersion, "kong-version", "", "Kong version (3.7.1 / 3.7.x / latest / dev / dev-ee)")
	root.PersistentFlags().StringVar(&flagKongImage, "kong-image", "", "Custom Kong base image (equivalent to Pongo's KONG_IMAGE)")
	root.PersistentFlags().StringVar(&flagEdition, "edition", "", "Kong edition: oss or enterprise")
	root.PersistentFlags().StringVarP(&flagProject, "project", "C", "", "Plugin project directory (default: $KODA_PROJECT or CWD)")
	root.PersistentFlags().BoolVarP(&flagVerbose, "verbose", "v", false, "Verbose output (charmbracelet/log debug level)")
	root.PersistentFlags().BoolVar(&flagNoColor, "no-color", false, "Disable ANSI colour output")
	root.PersistentFlags().StringVar(&flagAssets, "assets", "", "Where to materialize /kong spec assets, in shortcut form: <source>[@<ref>] (e.g. pongo, pongo@master, local@release/3.9.1.x).")
	root.PersistentFlags().StringVar(&flagAssetsPath, "assets-path", "", "Local Kong checkout path for the local source")
	root.PersistentFlags().StringVar(&flagCustomCACert, "custom-ca-cert", "", fmt.Sprintf("Path to custom CA certificate in PEM format (default: $%s)", cacert.EnvVar))

	root.AddCommand(
		newUpCmd(),
		newRunCmd(),
		newDownCmd(),
		newShellCmd(),
		newTailCmd(),
		newMatrixCmd(),
		newDoctorCmd(),
		newBuildCmd(),
		newCacheCmd(),
		newInitCmd(),
		newVersionCmd(),
	)

	if err := root.Execute(); err != nil {
		log.Errorf("%v", err)
		os.Exit(1)
	}
}

// currentFlags builds an app.Flags from the current global CLI flags.
func currentFlags() app.Flags {
	return app.Flags{
		KongVersion:  flagKongVersion,
		KongImage:    flagKongImage,
		Edition:      flagEdition,
		Project:      flagProject,
		Assets:       flagAssets,
		AssetsPath:   flagAssetsPath,
		CustomCACert: flagCustomCACert,
	}
}

type buildAssetsValidator interface {
	PrepareAssets(ctx context.Context) error
}

func validateAssetsForBuild(ctx context.Context, env buildAssetsValidator) error {
	log.Step("Validating configured test assets")
	if err := env.PrepareAssets(ctx); err != nil {
		return fmt.Errorf("validating test assets: %w", err)
	}
	return nil
}

func warnInvalidAssetsForBuild(ctx context.Context, env buildAssetsValidator) {
	if err := validateAssetsForBuild(ctx, env); err != nil {
		log.Warnf("Configured test assets are not ready: %v", err)
		log.Warnf("koda build will continue, but koda up / koda run may fail until assets are fixed")
	}
}

func sigctx() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		<-c
		cancel()
	}()
	return ctx, cancel
}

// ── koda up ─────────────────────────────────────────────────────────────────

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
			f := currentFlags()
			f.UID = uid
			appCtx, err := app.Setup(f)
			if err != nil {
				return err
			}
			kv, err := appCtx.ResolveVersion()
			if err != nil {
				return err
			}
			env, err := appCtx.MakeEnvironment(kv)
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()
			if err := env.Up(ctx, appCtx.Config.ProjectRoot); err != nil {
				log.ClassifyError(err)
				return err
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&uid, "uid", 0, "Override host UID for volume ownership (auto-detected by default)")
	return cmd
}

// ── koda run ─────────────────────────────────────────────────────────────────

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
			appCtx, err := app.Setup(currentFlags())
			if err != nil {
				return err
			}
			kv, err := appCtx.ResolveVersion()
			if err != nil {
				return err
			}
			env, err := appCtx.MakeEnvironment(kv)
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()

			if autoUp {
				if err := env.Up(ctx, appCtx.Config.ProjectRoot); err != nil {
					log.ClassifyError(err)
					return err
				}
			} else {
				// --auto-up=false skips postgres/migrations but we still need the
				// test image to exist — otherwise RunTests fails opaquely. Build
				// it on the fly when absent so 'koda run' on a cold cache works.
				if _, err := env.EnsureTestImage(ctx); err != nil {
					log.ClassifyError(err)
					return err
				}
			}

			bustedArgs := args
			if cmd.ArgsLenAtDash() >= 0 {
				bustedArgs = args[cmd.ArgsLenAtDash():]
			}

			if err := env.RunTests(ctx, appCtx.Config.ProjectRoot, bustedArgs); err != nil {
				log.ClassifyError(err)
				return err
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&autoUp, "auto-up", true, "Automatically start environment if not running")
	return cmd
}

// ── koda down ────────────────────────────────────────────────────────────────

func newDownCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "down",
		Short: "Stop and remove all containers and networks",
		RunE: func(cmd *cobra.Command, _ []string) error {
			appCtx, err := app.Setup(currentFlags())
			if err != nil {
				return err
			}
			kv, err := appCtx.ResolveVersion()
			if err != nil {
				return err
			}
			env, err := appCtx.MakeEnvironment(kv)
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()
			return env.Down(ctx)
		},
	}
}

// ── koda shell / exec ────────────────────────────────────────────────────────

func newShellCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "exec",
		Aliases: []string{"shell"},
		Short:   "Open an interactive bash shell inside the Kong container",
		RunE: func(cmd *cobra.Command, _ []string) error {
			appCtx, err := app.Setup(currentFlags())
			if err != nil {
				return err
			}
			kv, err := appCtx.ResolveVersion()
			if err != nil {
				return err
			}
			env, err := appCtx.MakeEnvironment(kv)
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()
			return env.Shell(ctx, appCtx.Config.ProjectRoot)
		},
	}
}

// ── koda tail ────────────────────────────────────────────────────────────────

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
			appCtx, err := app.Setup(currentFlags())
			if err != nil {
				return err
			}
			kv, err := appCtx.ResolveVersion()
			if err != nil {
				return err
			}
			env, err := appCtx.MakeEnvironment(kv)
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()

			if !cmd.Flags().Changed("lines") && appCtx.Config.Output.ErrorLogTail > 0 {
				lines = appCtx.Config.Output.ErrorLogTail
			}

			if service != "" {
				log.Warnf("--service is ignored; koda tail always uses a temporary Kong helper container")
			}

			if len(args) == 1 {
				if cmd.Flags().Changed("file") {
					return fmt.Errorf("specify the tail file either as a positional argument or with --file, not both")
				}
				filePath = args[0]
			}

			content, err := env.TailFile(ctx, appCtx.Config.ProjectRoot, filePath, lines, follow)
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

// ── koda test --matrix ───────────────────────────────────────────────────────

func newMatrixCmd() *cobra.Command {
	matrix := &cobra.Command{
		Use:   "test",
		Short: "Run tests (use --matrix for concurrent multi-version testing)",
	}

	var matrixMode bool
	var mode string

	run := &cobra.Command{
		Use:   "run [-- busted-args...]",
		Short: "Run tests; add --matrix for concurrent multi-version matrix",
		RunE: func(cmd *cobra.Command, args []string) error {
			appCtx, err := app.Setup(currentFlags())
			if err != nil {
				return err
			}

			bustedArgs := args
			if cmd.ArgsLenAtDash() >= 0 {
				bustedArgs = args[cmd.ArgsLenAtDash():]
			}

			if !matrixMode {
				// Single version run
				kv, err := appCtx.ResolveVersion()
				if err != nil {
					return err
				}
				env, err := appCtx.MakeEnvironment(kv)
				if err != nil {
					return err
				}
				ctx, cancel := sigctx()
				defer cancel()
				if err := env.Up(ctx, appCtx.Config.ProjectRoot); err != nil {
					log.ClassifyError(err)
					return err
				}
				defer env.Down(context.Background()) //nolint:errcheck
				return env.RunTests(ctx, appCtx.Config.ProjectRoot, bustedArgs)
			}

			// Matrix run
			var kvs []*versions.KongVersion
			if len(appCtx.Config.Matrix.GatewayVersions) > 0 {
				for _, v := range appCtx.Config.Matrix.GatewayVersions {
					kv, err := appCtx.Registry().Resolve(v)
					if err != nil {
						return err
					}
					kvs = append(kvs, kv)
				}
			} else {
				kvs = appCtx.Registry().InRange(appCtx.Config.Compatibility.MinVersion, appCtx.Config.Compatibility.MaxVersion)
				if len(kvs) == 0 {
					kvs = appCtx.Registry().All()
				}
			}

			concurrency := appCtx.Config.Matrix.Concurrency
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

			sem := make(chan struct{}, concurrency)
			results := make([]log.MatrixResult, len(kvs))
			var wg sync.WaitGroup

			for i, kv := range kvs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()

					start := time.Now()
					res := log.MatrixResult{Version: kv.Version, DB: "postgres"}

					env, err := appCtx.MakeEnvironment(kv)
					if err != nil {
						res.Err = err
						results[i] = res
						return
					}
					if err := env.Up(ctx, appCtx.Config.ProjectRoot); err != nil {
						res.Err = err
						results[i] = res
						return
					}
					defer env.Down(context.Background()) //nolint:errcheck

					if err := env.RunTests(ctx, appCtx.Config.ProjectRoot, bustedArgs); err != nil {
						res.Err = err
						res.Failed = 1
					} else {
						res.Passed = 1
					}
					res.Elapsed = time.Since(start)
					results[i] = res
				}()
			}

			wg.Wait()
			log.PrintMatrixSummary(results)

			for _, r := range results {
				if r.Err != nil || r.Failed > 0 {
					os.Exit(1)
				}
			}
			return nil
		},
	}
	run.Flags().BoolVar(&matrixMode, "matrix", false, "Run concurrently across all compatible Kong versions")
	run.Flags().StringVar(&mode, "mode", "parallel", "parallel or serial")
	matrix.AddCommand(run)
	return matrix
}

// ── koda doctor ──────────────────────────────────────────────────────────────

func newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check that your environment is correctly set up for Koda",
		RunE: func(cmd *cobra.Command, _ []string) error {
			log.Init(flagVerbose, flagNoColor)
			log.Info("Running environment checks")
			log.Divider()

			allOK := true
			appCtx, setupErr := app.Setup(currentFlags())
			var resolvedKV *versions.KongVersion
			var licenseStatus app.LicenseStatus
			var licenseErr error

			// 1. Docker
			if setupErr == nil {
				info, err := appCtx.DockerClient().Info(context.Background())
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

			// 2. UID
			if setupErr == nil {
				uid := runtime.ResolveUID(&config.RuntimeConfig{
					UID: appCtx.Config.Runtime.UID,
					GID: appCtx.Config.Runtime.GID,
				})
				log.Success("Host UID/GID detected", "uid", uid)
			}

			// 3. Version registry
			if setupErr == nil {
				all := appCtx.Registry().All()
				vers := make([]string, len(all))
				for i, kv := range all {
					vers[i] = kv.Version
				}
				log.Success("Version registry loaded", "count", len(all), "versions", strings.Join(vers, ", "))
			}

			// 4. Kong license
			if setupErr == nil {
				licenseStatus, licenseErr = app.InspectLicense(appCtx.Config)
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

			// 5. Config file
			if setupErr == nil {
				if appCtx.ConfigMeta.ConfigFileFound {
					log.Success("Config file found", "path", appCtx.ConfigMeta.ConfigFilePath)
				} else {
					log.Warn("No koda.yaml found — using defaults", "path", config.ConfigPath(appCtx.Config.ProjectRoot))
					log.Infof("Run 'koda init' to create one")
				}
				log.Info("Active config",
					"version", appCtx.Config.Gateway.Version,
					"edition", appCtx.Config.Gateway.Edition,
					"image", appCtx.Config.Gateway.Image,
				)
			}

			// 6. Custom CA certificate
			if setupErr == nil {
				if strings.TrimSpace(appCtx.Config.Trust.CustomCACertPath) == "" {
					log.Info("Custom CA certificate not configured")
				} else if resolvedCACert, err := cacert.ResolveOptional(appCtx.Config.Trust.CustomCACertPath); err != nil {
					log.Error("Custom CA certificate invalid", "err", err)
					allOK = false
				} else {
					fingerprint := resolvedCACert.SHA256
					if len(fingerprint) > 12 {
						fingerprint = fingerprint[:12]
					}
					log.Success("Custom CA certificate valid", "path", resolvedCACert.HostPath, "sha256", fingerprint)
				}
			}

			// 7. Assets
			if setupErr == nil {
				resolved, resolvedErr := appCtx.ResolveVersion()
				resolvedKV = resolved
				if resolvedErr != nil {
					log.Error("Could not resolve Kong version", "err", resolvedErr)
					allOK = false
				} else {
					edition := assets.EditionOSS
					if strings.EqualFold(appCtx.Config.Gateway.Edition, "enterprise") {
						edition = assets.EditionEnterprise
					}
					det := assets.DetectSource(assets.DetectInput{
						Source:      strings.ToLower(strings.TrimSpace(appCtx.Config.Assets.Source)),
						Ref:         strings.TrimSpace(appCtx.Config.Assets.Ref),
						Path:        strings.TrimSpace(appCtx.Config.Assets.Path),
						IsDevEE:     resolvedKV.Version == versions.DevelopmentEEVersionAlias,
						IsDevAlias:  resolvedKV.IsDevelopmentAlias(),
						Edition:     edition,
						ProjectPath: appCtx.Config.ProjectRoot,
					})
					sourceSuffix := ""
					if det.Source == assets.SourceLocal {
						sourceSuffix = ":" + det.Mode.String()
					}
					log.Info("Assets source", "source", string(det.Source)+sourceSuffix, "reason", det.Reason)

					runtimeEnv, envErr := appCtx.MakeEnvironment(resolvedKV)
					if envErr != nil {
						log.Error("Could not prepare runtime environment", "err", envErr)
						allOK = false
					} else if err := validateAssetsForBuild(context.Background(), runtimeEnv); err != nil {
						log.Error("Configured test assets invalid", "err", err)
						allOK = false
					} else {
						log.Success("Configured test assets validated")
					}
				}
			}

			// 8. EE checks
			if setupErr == nil && appCtx.Config.Gateway.Edition == "enterprise" {
				var resolvedErr error
				if resolvedKV == nil {
					resolvedKV, resolvedErr = appCtx.ResolveVersion()
				}
				if resolvedErr == nil && resolvedKV != nil {
					eeImg := appCtx.Config.Gateway.Image
					if eeImg == "" {
						eeImg = resolvedKV.ImageRef("enterprise")
					}
					if eeImg != ":" {
						log.Success("EE image configured", "image", eeImg)
					} else {
						log.Error("EE image not configured", "version", resolvedKV.Version)
						allOK = false
					}
				} else {
					log.Error("Could not resolve Kong version from configured image", "err", resolvedErr)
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

// ── koda build ───────────────────────────────────────────────────────────────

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
			appCtx, err := app.Setup(currentFlags())
			if err != nil {
				return err
			}
			kv, err := appCtx.ResolveVersion()
			if err != nil {
				return err
			}
			runtimeEnv, err := appCtx.MakeEnvironment(kv)
			if err != nil {
				return err
			}
			effectiveNoCache := noCache || force

			baseImg := appCtx.Config.Gateway.Image
			if baseImg == "" {
				if !kv.HasImageForEdition(appCtx.Config.Gateway.Edition) {
					return fmt.Errorf("no %s image configured for Kong %s", appCtx.Config.Gateway.Edition, kv.Version)
				}
				baseImg = kv.ImageRef(appCtx.Config.Gateway.Edition)
			}

			ctx, cancel := sigctx()
			defer cancel()

			log.Step("Pulling base image %s", baseImg)
			if err := pullImageForBuild(ctx, appCtx.DockerClient(), baseImg); err != nil {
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
				"edition", appCtx.Config.Gateway.Edition,
				"base", baseImg,
				"test", testImg,
				"no-cache", effectiveNoCache,
				"force", force,
			)

			if effectiveNoCache && builder.ImageExists(ctx, appCtx.DockerClient(), testImg) {
				log.Step("Removing cached image %s (forced rebuild)", testImg)
				if _, err := appCtx.DockerClient().ImageRemove(ctx, testImg, image.RemoveOptions{Force: true}); err != nil {
					log.Warnf("Could not remove %s: %v", testImg, err)
				}
			}

			if err := builder.BuildTestImage(ctx, appCtx.DockerClient(), baseImg, testImg, resolvedDockerfilePath, appCtx.Config.Trust.CustomCACertPath, effectiveNoCache); err != nil {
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

			// Add .koda/vendor to .gitignore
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

			// Create spec/ directory if missing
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

// ── koda version ─────────────────────────────────────────────────────────────

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print koda version",
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Printf("koda %s\n", buildinfo.Version)
			if buildinfo.Commit != "" {
				fmt.Printf("commit %s\n", buildinfo.Commit)
			}
			if buildinfo.BuildDate != "" {
				fmt.Printf("built %s\n", buildinfo.BuildDate)
			}
			fmt.Println(buildinfo.Description)
			fmt.Println(buildinfo.RepositoryURL())
		},
	}
}
