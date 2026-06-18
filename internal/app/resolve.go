package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
)

// Flags holds all CLI flag values that influence configuration.
// cmd/koda populates this before calling Setup or Resolve.
type Flags struct {
	KongVersion  string
	KongImage    string
	Edition      string
	Project      string
	Assets       string // <source>[@<ref>] shortcut
	AssetsPath   string
	CustomCACert string
	UID          int // 0 = auto-detect
}

// resolveMetadata captures which gateway fields were set explicitly (by flag or
// koda.yaml) so that NormalizeGateway can fill in implied defaults correctly.
type resolveMetadata struct {
	configMeta      config.LoadMetadata
	versionExplicit bool
	editionExplicit bool
	imageExplicit   bool
}

// Resolve merges CLI flags, environment variables, and koda.yaml into an
// immutable ResolvedConfig. It is the single entry-point for all configuration
// decisions. No field in the returned config may be re-interpreted by downstream
// packages.
//
// Priority (highest → lowest): CLI flags > env vars > koda.yaml > built-in defaults.
//
// Resolve is a pure function: it performs only read-only filesystem access
// (stat, read). It does not create Docker clients, load registries, or mutate
// any existing data structures.
func Resolve(flags Flags) (ResolvedConfig, resolveMetadata, error) {
	// ── 1. Project root ──────────────────────────────────────────────────────
	projectRoot, err := resolveProjectRoot(flags.Project)
	if err != nil {
		return ResolvedConfig{}, resolveMetadata{}, err
	}

	// ── 2. Load koda.yaml (with CWD fallback) ────────────────────────────────
	cwd, _ := os.Getwd()
	allowFallback := flags.Project == "" && os.Getenv("KODA_PROJECT") != "" && cwd != ""
	cfg, meta, err := loadConfigWithFallback(projectRoot, cwd, allowFallback)
	if err != nil {
		return ResolvedConfig{}, resolveMetadata{configMeta: meta}, fmt.Errorf("loading config: %w", err)
	}

	// koda.yaml koda_project is the lowest-priority project override.
	if flags.Project == "" && os.Getenv("KODA_PROJECT") == "" && cfg.KodaProject != "" {
		if p, err := filepath.Abs(cfg.KodaProject); err == nil {
			if _, err := os.Stat(p); err == nil {
				projectRoot = p
			} else {
				log.Warnf("koda.yaml koda_project %q not found, using %s", cfg.KodaProject, projectRoot)
			}
		}
	}
	log.Debugf("Project: %s", projectRoot)

	// ── 3. Gateway: merge flag > env > koda.yaml ─────────────────────────────
	kongVersion := firstNonEmpty(flags.KongVersion, cfg.Gateway.Version)
	edition := firstNonEmpty(flags.Edition, cfg.Gateway.Edition)

	// KONG_IMAGE env mirrors --kong-image flag.
	kongImage := flags.KongImage
	if kongImage == "" {
		kongImage = strings.TrimSpace(os.Getenv("KONG_IMAGE"))
	}
	if kongImage == "" {
		kongImage = cfg.Gateway.Image
	}

	imageExplicit := flags.KongImage != "" ||
		strings.TrimSpace(os.Getenv("KONG_IMAGE")) != "" ||
		meta.GatewayImageSet

	// ── 4. Trust: custom CA cert — flag > env > koda.yaml ────────────────────
	rawCACert := firstNonEmpty(flags.CustomCACert, os.Getenv(cacert.EnvVar), cfg.Runtime.CustomCACert)
	resolvedCACertPath, err := resolveAbsPath(rawCACert)
	if err != nil {
		return ResolvedConfig{}, resolveMetadata{configMeta: meta}, fmt.Errorf("custom CA cert path: %w", err)
	}

	// ── 5. Assets: flag > koda.yaml ──────────────────────────────────────────
	assetsSrc, assetsRef, err := parseAssetsShortcut(flags.Assets)
	if err != nil {
		return ResolvedConfig{}, resolveMetadata{configMeta: meta}, err
	}
	if assetsSrc == "" {
		assetsSrc = cfg.Assets.Source
		assetsRef = cfg.Assets.Ref
	}
	assetsPath, err := resolveAbsPath(firstNonEmpty(flags.AssetsPath, cfg.Assets.Path))
	if err != nil {
		return ResolvedConfig{}, resolveMetadata{configMeta: meta}, fmt.Errorf("assets path: %w", err)
	}
	if err := config.ValidateAssetsSource(assetsSrc); err != nil {
		return ResolvedConfig{}, resolveMetadata{configMeta: meta}, err
	}

	// ── 6. Runtime UID ───────────────────────────────────────────────────────
	uid := flags.UID
	if uid == 0 {
		uid = cfg.Runtime.UID
	}

	// ── 7. License path → absolute ───────────────────────────────────────────
	licensePath, err := resolveAbsPath(cfg.Gateway.LicensePath)
	if err != nil {
		return ResolvedConfig{}, resolveMetadata{configMeta: meta}, fmt.Errorf("gateway.license_path: %w", err)
	}

	// ── 8. Versions dir ──────────────────────────────────────────────────────
	versionsDir := resolveVersionsDir(cfg, projectRoot, meta.ConfigFilePath)

	// ── 9. Docker host ───────────────────────────────────────────────────────
	dockerHost := os.Getenv("DOCKER_HOST")
	if dockerHost == "" {
		dockerHost = "/var/run/docker.sock"
	}

	rc := ResolvedConfig{
		ProjectRoot: projectRoot,
		ConfigFile:  meta.ConfigFilePath,
		Gateway: GatewayInput{
			Version:     kongVersion,
			Edition:     edition,
			Image:       kongImage,
			LicensePath: licensePath,
			LicenseData: cfg.Gateway.LicenseData,
			TargetArch:  cfg.Gateway.TargetArch,
		},
		Assets: AssetsInput{
			Source: assetsSrc,
			Ref:    assetsRef,
			Path:   assetsPath,
		},
		Trust: TrustInput{
			CustomCACertPath: resolvedCACertPath,
			Insecure:         cfg.Runtime.Insecure,
		},
		Runtime: RuntimeInput{
			UID:           uid,
			GID:           cfg.Runtime.GID,
			HealthTimeout: cfg.Runtime.HealthTimeout,
		},
		Test: TestInput{
			SpecDir:    cfg.Test.SpecDir,
			BustedArgs: cfg.Test.BustedArgs,
			Timeout:    cfg.Test.Timeout,
		},
		Compatibility: CompatibilityInput{
			MinVersion: cfg.Compatibility.MinVersion,
			MaxVersion: cfg.Compatibility.MaxVersion,
		},
		Matrix: MatrixInput{
			GatewayVersions:   cfg.Matrix.GatewayVersions,
			DBStrategies:      cfg.Matrix.DBStrategies,
			Concurrency:       cfg.Matrix.Concurrency,
			ContinueOnFailure: cfg.Matrix.ContinueOnFailure,
		},
		Plugins: cfg.Plugins,
		Services: ServicesInput{
			Postgres:      cfg.Services.Postgres,
			Redis:         cfg.Services.Redis,
			Cassandra:     cfg.Services.Cassandra,
			Grpcbin:       cfg.Services.Grpcbin,
			CustomCompose: cfg.Services.CustomCompose,
			ComposeFiles:  cfg.Services.ComposeFiles,
		},
		KongEnv: KongEnvInput{
			Env:           cfg.KongConfig.Env,
			ConfFile:      cfg.KongConfig.ConfFile,
			NginxTemplate: cfg.KongConfig.NginxTemplate,
		},
		Output: OutputInput{
			Format:       cfg.Output.Format,
			JUnitPath:    cfg.Output.JUnitPath,
			ShowErrorLog: cfg.Output.ShowErrorLog,
			ErrorLogTail: cfg.Output.ErrorLogTail,
		},
		VersionsDir: versionsDir,
		DockerHost:  dockerHost,
	}

	rm := resolveMetadata{
		configMeta:      meta,
		versionExplicit: flags.KongVersion != "" || meta.GatewayVersionSet,
		editionExplicit: flags.Edition != "" || meta.GatewayEditionSet,
		imageExplicit:   imageExplicit,
	}
	return rc, rm, nil
}

// ── helpers ──────────────────────────────────────────────────────────────────

func resolveProjectRoot(flagProject string) (string, error) {
	p := flagProject
	if p == "" {
		p = os.Getenv("KODA_PROJECT")
	}
	if p == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		p = cwd
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("project directory %q not found: %w", abs, err)
	}
	return abs, nil
}

// loadConfigWithFallback loads koda.yaml from projectPath. When allowFallback
// is true and no config is found there, it tries the current working directory.
func loadConfigWithFallback(projectPath, cwd string, allowFallback bool) (*config.ProjectConfig, config.LoadMetadata, error) {
	cfg, meta, err := config.Load(projectPath)
	if err != nil {
		return nil, meta, err
	}
	if !allowFallback || meta.ConfigFileFound || cwd == "" || cwd == projectPath {
		return cfg, meta, nil
	}
	fallback, fallbackMeta, err := config.Load(cwd)
	if err != nil {
		return nil, fallbackMeta, err
	}
	if fallbackMeta.ConfigFileFound {
		log.Debugf("No koda.yaml under %s; using config from %s", projectPath, cwd)
		return fallback, fallbackMeta, nil
	}
	return cfg, meta, nil
}

func resolveVersionsDir(cfg *config.ProjectConfig, projectRoot, configFilePath string) string {
	if dir := os.Getenv("KODA_VERSIONS_DIR"); dir != "" {
		log.Debugf("Versions dir from KODA_VERSIONS_DIR: %s", dir)
		return dir
	}
	if cfg.KodaVersionsDir != "" {
		log.Debugf("Versions dir from koda.yaml: %s", cfg.KodaVersionsDir)
		return cfg.KodaVersionsDir
	}
	if configFilePath != "" {
		configDir := filepath.Dir(configFilePath)
		if configDir != projectRoot {
			if dir, err := findVersionsDir(configDir); err == nil {
				log.Debugf("Versions dir discovered from config directory %s: %s", configDir, dir)
				return dir
			}
		}
	}
	if dir, err := findVersionsDir(projectRoot); err == nil {
		log.Debugf("Versions dir discovered from project root %s: %s", projectRoot, dir)
		return dir
	}
	log.Debug("Versions dir not found on disk, using embedded versions registry")
	return ""
}

// findVersionsDir walks upward from start looking for a versions/ directory,
// then checks next to the koda binary.
func findVersionsDir(start string) (string, error) {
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
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "versions")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("cannot find versions/ directory; set KODA_VERSIONS_DIR or run from koda source root")
}

// parseAssetsShortcut splits "--assets <source>[@<ref>]" into components.
// Returns ("", "", nil) for an empty shortcut.
func parseAssetsShortcut(shortcut string) (string, string, error) {
	if strings.TrimSpace(shortcut) == "" {
		return "", "", nil
	}
	src, ref, err := config.ParseAssetsShortcut(shortcut)
	if err != nil {
		return "", "", err
	}
	return src, ref, nil
}

// resolveAbsPath returns the absolute form of p, or "" when p is empty.
func resolveAbsPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", nil
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	return abs, nil
}

// firstNonEmpty returns the first non-empty string from the variadic list.
func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
