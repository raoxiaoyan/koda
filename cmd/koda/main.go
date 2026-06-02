package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	dockerclient "github.com/docker/docker/client"
	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/app"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/versions"
)

// ── Global flags ─────────────────────────────────────────────────────────────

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

// ── Shared setup ──────────────────────────────────────────────────────────────

type env struct {
	cli         *dockerclient.Client
	cfg         *config.ProjectConfig
	resolved    *app.ResolvedConfig
	configMeta  config.LoadMetadata
	registry    *versions.Registry
	projectPath string
	versionsDir string
}

func setup() (*env, error) {
	cwd, cwdErr := os.Getwd()

	resolved, err := app.ResolveConfig(app.ResolveInput{
		FlagProject:       flagProject,
		FlagKongVersion:   flagKongVersion,
		FlagEdition:       flagEdition,
		FlagKongImage:     flagKongImage,
		FlagAssets:        flagAssets,
		FlagAssetsPath:    flagAssetsPath,
		FlagCustomCACert:  flagCustomCACert,
		EnvProject:        os.Getenv("KODA_PROJECT"),
		EnvKongImage:      os.Getenv("KONG_IMAGE"),
		EnvCustomCACert:   os.Getenv(cacert.EnvVar),
		EnvVersionsDir:    os.Getenv("KODA_VERSIONS_DIR"),
		Cwd:               cwd,
		CwdErr:            cwdErr,
		VersionsDirFinder: findVersionsDir,
	})
	if err != nil {
		return nil, err
	}

	cfg := resolved.Config
	loadMeta := resolved.ConfigMeta
	projectPath := resolved.ProjectPath
	versionsDir := resolved.VersionsDir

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
	if versionsDir == "" {
		log.Debugf("Embedded versions materialized at %s", runtimeVersionsDir)
	}

	cli, err := runtime.NewDockerClient()
	if err != nil {
		return nil, err
	}

	if err := normalizeGatewayConfig(cfg, loadMeta, registry, cli); err != nil {
		return nil, err
	}

	return &env{cli: cli, cfg: cfg, resolved: resolved, configMeta: loadMeta, registry: registry, projectPath: projectPath, versionsDir: runtimeVersionsDir}, nil
}

func loadConfigWithFallback(projectPath, cwd string, allowCurrentDirFallback bool) (*config.ProjectConfig, config.LoadMetadata, error) {
	return app.LoadConfigWithFallback(projectPath, cwd, allowCurrentDirFallback)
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

// ── Shared helpers ────────────────────────────────────────────────────────────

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
