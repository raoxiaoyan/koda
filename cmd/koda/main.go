package main

import (
	"context"
	"encoding/json"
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

// resolveAssetsFlagInputs parses the --assets shortcut and returns the source
// and ref values that should be merged into cfg.Assets. assets.path remains a
// separate flag because filesystem paths contain characters (@, :, spaces)
// that would make a packed locator fragile.
func resolveAssetsFlagInputs(shortcut string) (string, string, error) {
	if strings.TrimSpace(shortcut) == "" {
		return "", "", nil
	}
	source, ref, err := config.ParseAssetsShortcut(shortcut)
	if err != nil {
		return "", "", err
	}
	return source, ref, nil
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

// ── Shared setup ────────────────────────────────────────────────────────────

type env struct {
	cli         *dockerclient.Client
	cfg         *config.ProjectConfig
	configMeta  config.LoadMetadata
	registry    *versions.Registry
	projectPath string
	versionsDir string
}

func setup() (*env, error) {
	cwd, cwdErr := os.Getwd()

	// Resolve project path: CLI -C > env KODA_PROJECT > CWD
	// (koda.yaml koda_project applied after config load)
	var err error
	projectPath := flagProject
	if projectPath == "" {
		projectPath = os.Getenv("KODA_PROJECT")
	}
	if projectPath == "" {
		if cwdErr != nil {
			return nil, cwdErr
		}
		projectPath = cwd
	}
	projectPath, err = filepath.Abs(projectPath)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(projectPath); err != nil {
		return nil, fmt.Errorf("project directory %q not found: %w", projectPath, err)
	}

	// Load config
	allowCurrentDirConfigFallback := flagProject == "" && os.Getenv("KODA_PROJECT") != "" && cwdErr == nil
	cfg, loadMeta, err := loadConfigWithFallback(projectPath, cwd, allowCurrentDirConfigFallback)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}

	// koda.yaml koda_project: lowest priority, only if no flag or env
	if flagProject == "" && os.Getenv("KODA_PROJECT") == "" && cfg.KodaProject != "" {
		if p, err := filepath.Abs(cfg.KodaProject); err == nil {
			if _, err := os.Stat(p); err == nil {
				projectPath = p
			} else {
				log.Warnf("koda.yaml koda_project %q not found, using %s", cfg.KodaProject, projectPath)
			}
		}
	}
	log.Debugf("Project: %s", projectPath)

	if envImage := strings.TrimSpace(os.Getenv("KONG_IMAGE")); envImage != "" && flagKongImage == "" {
		cfg.Gateway.Image = envImage
	}

	// Handle custom CA cert: flag > env > koda.yaml
	customCACert := flagCustomCACert
	if customCACert == "" {
		customCACert = os.Getenv(cacert.EnvVar)
	}

	config.ApplyFlags(cfg, flagKongVersion, flagEdition, flagKongImage, customCACert, 0)
	if _, _, err := resolveAssetsFlagInputs(flagAssets); err != nil {
		return nil, err
	}
	if err := config.ApplyAssetsFlags(cfg, flagAssets, flagAssetsPath); err != nil {
		return nil, err
	}
	if err := config.ValidateAssetsSource(cfg.Assets.Source); err != nil {
		return nil, err
	}

	// Resolve versions dir: env KODA_VERSIONS_DIR > koda.yaml koda_versions_dir > auto-detect > embedded
	versionsDir := os.Getenv("KODA_VERSIONS_DIR")
	explicitVersionsDir := versionsDir != ""
	if versionsDir == "" && cfg.KodaVersionsDir != "" {
		versionsDir = cfg.KodaVersionsDir
		explicitVersionsDir = true
		log.Debugf("Versions dir from koda.yaml: %s", versionsDir)
	}
	if versionsDir == "" {
		versionsDir, err = findVersionsDir(projectPath)
		if err != nil {
			log.Debug("Versions dir not found on disk, using embedded versions registry")
			versionsDir = ""
		}
	}

	registry, err := versions.LoadRegistry(versionsDir)
	if err != nil {
		source := versionsDir
		if source == "" {
			source = "embedded registry"
		}
		return nil, fmt.Errorf("loading version registry from %s: %w", source, err)
	}

	runtimeVersionsDir, err := versions.EnsureDir(versionsDir)
	if err != nil {
		return nil, fmt.Errorf("preparing versions directory: %w", err)
	}
	if versionsDir == "" && !explicitVersionsDir {
		log.Debugf("Embedded versions materialized at %s", runtimeVersionsDir)
	}

	cli, err := runtime.NewDockerClient()
	if err != nil {
		return nil, err
	}

	if err := normalizeGatewayConfig(cfg, loadMeta, registry, cli); err != nil {
		return nil, err
	}

	return &env{cli: cli, cfg: cfg, configMeta: loadMeta, registry: registry, projectPath: projectPath, versionsDir: runtimeVersionsDir}, nil
}

func loadConfigWithFallback(projectPath, cwd string, allowCurrentDirFallback bool) (*config.ProjectConfig, config.LoadMetadata, error) {
	cfg, meta, err := config.Load(projectPath)
	if err != nil {
		return nil, meta, err
	}

	if !allowCurrentDirFallback || meta.ConfigFileFound || cwd == "" || cwd == projectPath {
		return cfg, meta, nil
	}

	fallbackCfg, fallbackMeta, err := config.Load(cwd)
	if err != nil {
		return nil, fallbackMeta, err
	}
	if fallbackMeta.ConfigFileFound {
		log.Debugf("No koda.yaml found under project path %s; using config from current directory %s", projectPath, cwd)
		return fallbackCfg, fallbackMeta, nil
	}

	return cfg, meta, nil
}

func normalizeGatewayConfig(cfg *config.ProjectConfig, meta config.LoadMetadata, registry *versions.Registry, cli *dockerclient.Client) error {
	versionExplicit := flagKongVersion != "" || meta.GatewayVersionSet
	editionExplicit := flagEdition != "" || meta.GatewayEditionSet
	imageExplicit := flagKongImage != "" || strings.TrimSpace(os.Getenv("KONG_IMAGE")) != "" || meta.GatewayImageSet

	if !versionExplicit {
		switch {
		case imageExplicit:
			cfg.Gateway.Version = ""
		case editionExplicit && cfg.Gateway.Edition == "enterprise":
			kv, err := registry.LatestForEdition("enterprise")
			if err != nil {
				return err
			}
			cfg.Gateway.Version = kv.Version
		default:
			kv, err := registry.LatestForEdition("oss")
			if err != nil {
				return err
			}
			cfg.Gateway.Version = kv.Version
		}
	}

	if !editionExplicit {
		edition, err := inferGatewayEdition(cfg, registry, cli)
		if err != nil {
			return err
		}
		cfg.Gateway.Edition = edition
	}

	if cfg.Gateway.Edition == "" {
		cfg.Gateway.Edition = "oss"
	}

	return nil
}

func inferGatewayEdition(cfg *config.ProjectConfig, registry *versions.Registry, cli *dockerclient.Client) (string, error) {
	if cfg.Gateway.Image != "" && cfg.Gateway.Version != versions.DevelopmentVersionAlias && cfg.Gateway.Version != versions.DevelopmentEEVersionAlias {
		imageVersion, err := builder.ResolveImageVersion(context.Background(), cli, cfg.Gateway.Image, resolveGatewayLicense(cfg))
		if err != nil {
			return "", fmt.Errorf("reading Kong version from gateway image %s: %w", cfg.Gateway.Image, err)
		}
		if kv, err := registry.Resolve(imageVersion); err == nil {
			if kv.HasImageForEdition("oss") && !kv.HasImageForEdition("enterprise") {
				return "oss", nil
			}
			if kv.HasImageForEdition("enterprise") && !kv.HasImageForEdition("oss") {
				return "enterprise", nil
			}
		}
		return inferEditionFromVersionSpec(imageVersion), nil
	}

	if cfg.Gateway.Version == "" || cfg.Gateway.Version == "latest" {
		return "oss", nil
	}

	if strings.HasSuffix(cfg.Gateway.Version, ".x") {
		return inferEditionFromVersionSpec(cfg.Gateway.Version), nil
	}

	if cfg.Gateway.Version == versions.DevelopmentVersionAlias || cfg.Gateway.Version == versions.DevelopmentEEVersionAlias {
		return inferEditionFromVersionSpec(cfg.Gateway.Version), nil
	}

	if kv, err := registry.Resolve(cfg.Gateway.Version); err == nil {
		if kv.HasImageForEdition("oss") && !kv.HasImageForEdition("enterprise") {
			return "oss", nil
		}
		if kv.HasImageForEdition("enterprise") && !kv.HasImageForEdition("oss") {
			return "enterprise", nil
		}
	}

	return inferEditionFromVersionSpec(cfg.Gateway.Version), nil
}

func inferEditionFromVersionSpec(spec string) string {
	switch spec {
	case "", "latest", versions.DevelopmentVersionAlias:
		return "oss"
	case versions.DevelopmentEEVersionAlias:
		return "enterprise"
	}

	if strings.HasSuffix(spec, ".x") {
		if strings.Count(spec, ".") >= 3 {
			return "enterprise"
		}
		return "oss"
	}

	if strings.Count(spec, ".") >= 3 {
		return "enterprise"
	}
	return "oss"
}

func (e *env) resolveVersion() (*versions.KongVersion, error) {
	if e.cfg.Gateway.Image != "" {
		if e.cfg.Gateway.Version == versions.DevelopmentVersionAlias || e.cfg.Gateway.Version == versions.DevelopmentEEVersionAlias {
			return e.registry.ResolveForEdition(e.cfg.Gateway.Version, e.cfg.Gateway.Edition)
		}

		imageVersion, err := builder.ResolveImageVersion(context.Background(), e.cli, e.cfg.Gateway.Image, resolveGatewayLicense(e.cfg))
		if err != nil {
			return nil, fmt.Errorf("reading Kong version from gateway image %s: %w", e.cfg.Gateway.Image, err)
		}
		kv, err := e.registry.ResolveForEdition(imageVersion, e.cfg.Gateway.Edition)
		if err != nil {
			return nil, fmt.Errorf("gateway image %s reports unsupported Kong version %q: %w", e.cfg.Gateway.Image, imageVersion, err)
		}
		log.Infof("Custom Kong image %s reports Kong %s", e.cfg.Gateway.Image, imageVersion)
		return kv, nil
	}
	return e.registry.ResolveForEdition(e.cfg.Gateway.Version, e.cfg.Gateway.Edition)
}

func resolveGatewayLicense(cfg *config.ProjectConfig) string {
	license := strings.TrimSpace(os.Getenv("KONG_LICENSE_DATA"))
	if license != "" {
		return license
	}

	license = strings.TrimSpace(cfg.Gateway.LicenseData)
	if license != "" {
		return license
	}

	if cfg.Gateway.LicensePath == "" {
		return ""
	}

	data, err := os.ReadFile(cfg.Gateway.LicensePath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

type gatewayLicenseStatus struct {
	Source string
	Bytes  int
}

func inspectGatewayLicense(cfg *config.ProjectConfig) (gatewayLicenseStatus, error) {
	if license := strings.TrimSpace(os.Getenv("KONG_LICENSE_DATA")); license != "" {
		if err := validateGatewayLicenseContent(license); err != nil {
			return gatewayLicenseStatus{Source: "env KONG_LICENSE_DATA", Bytes: len(license)}, fmt.Errorf("env KONG_LICENSE_DATA: %w", err)
		}
		return gatewayLicenseStatus{Source: "env KONG_LICENSE_DATA", Bytes: len(license)}, nil
	}

	if license := strings.TrimSpace(cfg.Gateway.LicenseData); license != "" {
		if err := validateGatewayLicenseContent(license); err != nil {
			return gatewayLicenseStatus{Source: "koda.yaml gateway.license_data", Bytes: len(license)}, fmt.Errorf("koda.yaml gateway.license_data: %w", err)
		}
		return gatewayLicenseStatus{Source: "koda.yaml gateway.license_data", Bytes: len(license)}, nil
	}

	if path := strings.TrimSpace(cfg.Gateway.LicensePath); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return gatewayLicenseStatus{Source: "koda.yaml gateway.license_path"}, fmt.Errorf("reading gateway.license_path %q: %w", path, err)
		}
		license := strings.TrimSpace(string(data))
		if err := validateGatewayLicenseContent(license); err != nil {
			return gatewayLicenseStatus{Source: fmt.Sprintf("koda.yaml gateway.license_path (%s)", path), Bytes: len(license)}, fmt.Errorf("gateway.license_path %q: %w", path, err)
		}
		return gatewayLicenseStatus{Source: fmt.Sprintf("koda.yaml gateway.license_path (%s)", path), Bytes: len(license)}, nil
	}

	return gatewayLicenseStatus{}, nil
}

func validateGatewayLicenseContent(license string) error {
	trimmed := strings.TrimSpace(license)
	if trimmed == "" {
		return fmt.Errorf("empty license data")
	}

	var decoded any
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}

	root, ok := decoded.(map[string]any)
	if !ok {
		return fmt.Errorf("license data must be a JSON object")
	}
	if _, ok := root["license"]; !ok {
		return fmt.Errorf("missing top-level \"license\" field")
	}
	return nil
}

func (e *env) makeNS(kv *versions.KongVersion) runtime.Namespace {
	return runtime.NewNamespace(e.projectPath, e.cfg.Gateway.Edition, kv.Version)
}

func (e *env) makeEnv(kv *versions.KongVersion) (*runtime.Environment, error) {
	return runtime.NewEnvironment(e.cli, e.makeNS(kv), kv, e.cfg, e.versionsDir, e.projectPath)
}

func findVersionsDir(start string) (string, error) {
	if dir := os.Getenv("KODA_VERSIONS_DIR"); dir != "" {
		return dir, nil
	}
	dir := start
	for {
		candidate := filepath.Join(dir, "versions")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	exe, err := os.Executable()
	if err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "versions")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("cannot find versions/ directory. Set KODA_VERSIONS_DIR or run from koda source root")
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

			if autoUp {
				if err := env.Up(ctx, e.projectPath); err != nil {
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

			if err := env.RunTests(ctx, e.projectPath, bustedArgs); err != nil {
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

// ── koda shell / exec ────────────────────────────────────────────────────────

func newShellCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "exec",
		Aliases: []string{"shell"},
		Short:   "Open an interactive bash shell inside the Kong container",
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
			return env.Shell(ctx, e.projectPath)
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

			if !cmd.Flags().Changed("lines") && e.cfg.Output.ErrorLogTail > 0 {
				lines = e.cfg.Output.ErrorLogTail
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

			content, err := env.TailFile(ctx, e.projectPath, filePath, lines, follow)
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
			e, err := setup()
			if err != nil {
				return err
			}

			bustedArgs := args
			if cmd.ArgsLenAtDash() >= 0 {
				bustedArgs = args[cmd.ArgsLenAtDash():]
			}

			if !matrixMode {
				// Single version run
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
				defer env.Down(context.Background()) //nolint:errcheck
				return env.RunTests(ctx, e.projectPath, bustedArgs)
			}

			// Matrix run
			var kvs []*versions.KongVersion
			if len(e.cfg.Matrix.GatewayVersions) > 0 {
				for _, v := range e.cfg.Matrix.GatewayVersions {
					kv, err := e.registry.Resolve(v)
					if err != nil {
						return err
					}
					kvs = append(kvs, kv)
				}
			} else {
				kvs = e.registry.InRange(e.cfg.Compatibility.MinVersion, e.cfg.Compatibility.MaxVersion)
				if len(kvs) == 0 {
					kvs = e.registry.All()
				}
			}

			concurrency := e.cfg.Matrix.Concurrency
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
				i, kv := i, kv
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()

					start := time.Now()
					res := log.MatrixResult{Version: kv.Version, DB: "postgres"}

					env, err := e.makeEnv(kv)
					if err != nil {
						res.Err = err
						results[i] = res
						return
					}
					if err := env.Up(ctx, e.projectPath); err != nil {
						res.Err = err
						results[i] = res
						return
					}
					defer env.Down(context.Background()) //nolint:errcheck

					if err := env.RunTests(ctx, e.projectPath, bustedArgs); err != nil {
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
			e, setupErr := setup()
			var resolvedKV *versions.KongVersion
			var licenseStatus gatewayLicenseStatus
			var licenseErr error

			// 1. Docker
			if setupErr == nil {
				info, err := e.cli.Info(context.Background())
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
				uid := runtime.ResolveUID(&e.cfg.Runtime)
				log.Success("Host UID/GID detected", "uid", uid)
			}

			// 3. Version registry
			if setupErr == nil {
				all := e.registry.All()
				vers := make([]string, len(all))
				for i, kv := range all {
					vers[i] = kv.Version
				}
				log.Success("Version registry loaded", "count", len(all), "versions", strings.Join(vers, ", "))
			}

			// 4. Kong license
			if setupErr == nil {
				licenseStatus, licenseErr = inspectGatewayLicense(e.cfg)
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
				if e.configMeta.ConfigFileFound {
					log.Success("Config file found", "path", e.configMeta.ConfigFilePath)
				} else {
					log.Warn("No koda.yaml found — using defaults", "path", config.ConfigPath(e.projectPath))
					log.Infof("Run 'koda init' to create one")
				}
				log.Info("Active config", "version", e.cfg.Gateway.Version, "edition", e.cfg.Gateway.Edition, "image", e.cfg.Gateway.Image)
			}

			// 6. Custom CA certificate
			if setupErr == nil {
				if strings.TrimSpace(e.cfg.Runtime.CustomCACert) == "" {
					log.Info("Custom CA certificate not configured")
				} else if resolvedCACert, err := cacert.ResolveOptional(e.cfg.Runtime.CustomCACert); err != nil {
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
				resolved, resolvedErr := e.resolveVersion()
				resolvedKV = resolved
				if resolvedErr != nil {
					log.Error("Could not resolve Kong version", "err", resolvedErr)
					allOK = false
				} else {
					edition := assets.EditionOSS
					if strings.EqualFold(strings.TrimSpace(e.cfg.Gateway.Edition), "enterprise") {
						edition = assets.EditionEnterprise
					}
					det := assets.DetectSource(assets.DetectInput{
						Source:      strings.ToLower(strings.TrimSpace(e.cfg.Assets.Source)),
						Ref:         strings.TrimSpace(e.cfg.Assets.Ref),
						Path:        strings.TrimSpace(e.cfg.Assets.Path),
						IsDevEE:     resolvedKV.Version == versions.DevelopmentEEVersionAlias,
						IsDevAlias:  resolvedKV.IsDevelopmentAlias(),
						Edition:     edition,
						ProjectPath: e.projectPath,
					})
					sourceSuffix := ""
					if det.Source == assets.SourceLocal {
						sourceSuffix = ":" + det.Mode.String()
					}
					log.Info("Assets source", "source", string(det.Source)+sourceSuffix, "reason", det.Reason)

					runtimeEnv, envErr := e.makeEnv(resolvedKV)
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
			if setupErr == nil && e.cfg.Gateway.Edition == "enterprise" {
				var resolvedErr error
				if resolvedKV == nil {
					resolvedKV, resolvedErr = e.resolveVersion()
				}
				if resolvedErr == nil && resolvedKV != nil {
					eeImg := e.cfg.Gateway.Image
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

			if err := builder.BuildTestImage(ctx, e.cli, baseImg, testImg, resolvedDockerfilePath, e.cfg.Runtime.CustomCACert, effectiveNoCache); err != nil {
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
