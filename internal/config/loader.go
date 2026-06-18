package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

type LoadMetadata struct {
	ConfigFileFound       bool
	ConfigFilePath        string
	GatewayVersionSet     bool
	GatewayEditionSet     bool
	GatewayImageSet       bool
	GatewayLicensePathSet bool
	GatewayLicenseDataSet bool
}

// DefaultConfig returns sensible defaults matching the design doc.
func DefaultConfig() *ProjectConfig {
	cfg := &ProjectConfig{}
	cfg.Gateway.Version = "3.9.0.0"
	cfg.Gateway.Edition = "enterprise"
	cfg.Services.Postgres = true
	cfg.Matrix.DBStrategies = []string{"postgres"}
	cfg.Matrix.Concurrency = 4
	cfg.Matrix.ContinueOnFailure = true
	cfg.Test.SpecDir = "spec"
	cfg.Test.Timeout = "300s"
	cfg.Runtime.HealthTimeout = "120s"
	cfg.Output.Format = "pretty"
	cfg.Output.ShowErrorLog = true
	cfg.Output.ErrorLogTail = 100
	return cfg
}

// Load reads koda.yaml from projectRoot (or defaults if not found).
// CLI flags are applied on top by the caller via ApplyFlags().
func Load(projectRoot string) (*ProjectConfig, LoadMetadata, error) {
	cfg := DefaultConfig()
	meta := LoadMetadata{}

	v := viper.New()
	v.SetConfigName("koda")
	v.SetConfigType("yaml")
	v.AddConfigPath(projectRoot)
	v.AddConfigPath(filepath.Join(projectRoot, ".koda"))

	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); ok {
			return cfg, meta, nil // no config file is fine — use defaults
		}
		return nil, meta, fmt.Errorf("reading koda.yaml: %w", err)
	}

	meta.ConfigFileFound = true
	meta.ConfigFilePath = v.ConfigFileUsed()
	meta.GatewayVersionSet = v.IsSet("gateway.version")
	meta.GatewayEditionSet = v.IsSet("gateway.edition")
	meta.GatewayImageSet = v.IsSet("gateway.image")
	meta.GatewayLicensePathSet = v.IsSet("gateway.license_path")
	meta.GatewayLicenseDataSet = v.IsSet("gateway.license_data")

	raw, err := loadRawConfig(meta.ConfigFilePath)
	if err != nil {
		return nil, meta, err
	}
	if err := validateRawAssetsConfig(raw); err != nil {
		return nil, meta, err
	}

	if err := v.Unmarshal(cfg); err != nil {
		return nil, meta, fmt.Errorf("parsing koda.yaml: %w", err)
	}

	configDir := ""
	if meta.ConfigFilePath != "" {
		configDir = filepath.Dir(meta.ConfigFilePath)
	}
	customCompose, composeFiles, err := normalizeCustomServices(raw["services"], configDir)
	if err != nil {
		return nil, meta, fmt.Errorf("parsing services: %w", err)
	}
	cfg.Services.CustomCompose = customCompose
	cfg.Services.ComposeFiles = composeFiles
	if err := normalizeAssetsConfig(cfg, raw); err != nil {
		return nil, meta, err
	}

	return cfg, meta, nil
}

func validateRawAssetsConfig(raw map[string]any) error {
	switch raw["assets"].(type) {
	case nil, string:
		return nil
	case map[string]any:
		return fmt.Errorf("parsing assets: koda.yaml now uses top-level assets: <source>[@<ref>] and assets_path: <path>; nested assets.* keys are no longer supported")
	default:
		return fmt.Errorf("parsing assets: assets must be a string like pongo, pongo@master, local, or local@<ref>")
	}
}

func normalizeAssetsConfig(cfg *ProjectConfig, raw map[string]any) error {
	if cfg == nil {
		return nil
	}

	switch rawAssets := raw["assets"].(type) {
	case nil:
	case string:
		cfg.AssetsShortcut = strings.TrimSpace(rawAssets)
	case map[string]any:
		return fmt.Errorf("parsing assets: koda.yaml now uses top-level assets: <source>[@<ref>] and assets_path: <path>; nested assets.* keys are no longer supported")
	default:
		return fmt.Errorf("parsing assets: assets must be a string like pongo, pongo@master, local, or local@<ref>")
	}

	source, ref, err := ParseAssetsShortcut(cfg.AssetsShortcut)
	if err != nil {
		return fmt.Errorf("parsing assets: %w", err)
	}
	cfg.Assets.Use = FormatAssetsShortcut(source, ref)
	cfg.Assets.Source = source
	cfg.Assets.Ref = ref
	cfg.Assets.Path = strings.TrimSpace(cfg.AssetsPath)
	return nil
}

func loadRawConfig(configPath string) (map[string]any, error) {
	if strings.TrimSpace(configPath) == "" {
		return nil, nil
	}

	contents, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("reading raw koda.yaml: %w", err)
	}

	raw := map[string]any{}
	if err := yaml.Unmarshal(contents, &raw); err != nil {
		return nil, fmt.Errorf("decoding raw koda.yaml: %w", err)
	}
	return raw, nil
}

var builtinServiceKeys = map[string]struct{}{
	"postgres":      {},
	"redis":         {},
	"cassandra":     {},
	"grpcbin":       {},
	"custom":        {},
	"compose_files": {},
}

func normalizeCustomServices(rawServices any, configDir string) (map[string]any, []string, error) {
	if rawServices == nil {
		return nil, nil, nil
	}

	servicesMap, ok := rawServices.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("services must be a mapping")
	}

	unsupported := make([]string, 0, len(servicesMap))
	for key := range servicesMap {
		if _, known := builtinServiceKeys[key]; known {
			continue
		}
		unsupported = append(unsupported, key)
	}
	sort.Strings(unsupported)
	if len(unsupported) > 0 {
		return nil, nil, fmt.Errorf("unsupported services entries %s; define custom services under services.custom.<name>", strings.Join(unsupported, ", "))
	}

	customCompose, err := parseCustomComposeServices(servicesMap["custom"])
	if err != nil {
		return nil, nil, err
	}

	composeFiles, err := parseComposeFiles(servicesMap["compose_files"], configDir)
	if err != nil {
		return nil, nil, err
	}

	return customCompose, composeFiles, nil
}

func parseComposeFiles(raw any, configDir string) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("services.compose_files must be a list of file paths")
	}
	out := make([]string, 0, len(list))
	for i, entry := range list {
		p, ok := entry.(string)
		if !ok {
			return nil, fmt.Errorf("services.compose_files[%d] must be a string", i)
		}
		p = strings.TrimSpace(p)
		if p == "" {
			return nil, fmt.Errorf("services.compose_files[%d] must not be empty", i)
		}
		if !filepath.IsAbs(p) && configDir != "" {
			p = filepath.Join(configDir, p)
		}
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("services.compose_files[%d] %q: file not found", i, p)
		}
		out = append(out, p)
	}
	return out, nil
}

func parseCustomComposeServices(raw any) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}

	switch typed := raw.(type) {
	case []any:
		return nil, fmt.Errorf("services.custom list syntax is no longer supported; use services.custom.<name>")
	case map[string]any:
		serviceNames := make([]string, 0, len(typed))
		for serviceName := range typed {
			serviceNames = append(serviceNames, serviceName)
		}
		sort.Strings(serviceNames)
		for _, serviceName := range serviceNames {
			if _, ok := typed[serviceName].(map[string]any); !ok {
				return nil, fmt.Errorf("services.custom.%s must be a mapping", serviceName)
			}
		}
		return typed, nil
	default:
		return nil, fmt.Errorf("services.custom must be a mapping of service names to Docker Compose service definitions")
	}
}

// ConfigPath returns the expected path of koda.yaml for display purposes.
func ConfigPath(projectRoot string) string {
	return filepath.Join(projectRoot, "koda.yaml")
}

// ConfigExists returns true if koda.yaml exists at projectRoot.
func ConfigExists(projectRoot string) bool {
	_, err := os.Stat(ConfigPath(projectRoot))
	return err == nil
}

// ApplyFlags overlays explicit CLI flag values onto a loaded config.
// Only non-zero/non-empty values are applied to avoid zero-value overwrites.
func ApplyFlags(cfg *ProjectConfig, version, edition, image, customCACert string, uid int) {
	if version != "" {
		cfg.Gateway.Version = version
	}
	if edition != "" {
		cfg.Gateway.Edition = edition
	}
	if image != "" {
		cfg.Gateway.Image = image
	}
	if customCACert != "" {
		cfg.Runtime.CustomCACert = customCACert
	}
	if uid > 0 {
		cfg.Runtime.UID = uid
	}
}

// ApplyAssetsFlags overlays explicit --assets / --assets-path CLI values onto
// cfg.Assets. Empty arguments leave the existing config value untouched so
// koda.yaml remains the lower-priority default.
func ApplyAssetsFlags(cfg *ProjectConfig, use, path string) error {
	if use != "" {
		source, ref, err := ParseAssetsShortcut(use)
		if err != nil {
			return err
		}
		cfg.Assets.Use = FormatAssetsShortcut(source, ref)
		cfg.Assets.Source = source
		cfg.Assets.Ref = ref
	}
	if path != "" {
		cfg.Assets.Path = path
	}
	return nil
}

// validAssetsSources is the closed set of public assets source values. It is
// exposed via ValidateAssetsSource and through error messages so users see one
// authoritative list.
var validAssetsSources = []string{"registry", "pongo", "local"}

// ValidAssetsSources returns the canonical lowercase list of accepted
// assets.source values, in stable order.
func ValidAssetsSources() []string {
	out := make([]string, len(validAssetsSources))
	copy(out, validAssetsSources)
	return out
}

// ValidateAssetsSource reports an error when v is non-empty and not one of the
// supported sources. Empty is allowed (the runtime resolver fills in a default
// based on gateway.version and auto-detection).
func ValidateAssetsSource(v string) error {
	trimmed := strings.ToLower(strings.TrimSpace(v))
	if trimmed == "" {
		return nil
	}
	if slices.Contains(validAssetsSources, trimmed) {
		return nil
	}
	return fmt.Errorf("invalid assets source %q (want one of: %s)", v, strings.Join(validAssetsSources, ", "))
}

// ParseAssetsShortcut splits a "--assets <source>[@<ref>]" value into its two
// components. Both are lowercased and trimmed. An empty value returns
// ("", "", nil) so callers can treat "flag unset" identically.
//
// Examples:
//
//	""              → ("", "", nil)
//	"pongo"         → ("pongo", "", nil)
//	"pongo@master"  → ("pongo", "master", nil)
//	"local@a1b2c3"  → ("local", "a1b2c3", nil)
//	"@master"       → error: missing source
//	"pongo@"        → error: trailing @ with empty ref
func ParseAssetsShortcut(value string) (string, string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", "", nil
	}
	source, ref, hasAt := strings.Cut(trimmed, "@")
	source = strings.ToLower(strings.TrimSpace(source))
	ref = strings.TrimSpace(ref)
	if source == "" {
		return "", "", fmt.Errorf("--assets %q: missing source before '@'", value)
	}
	if hasAt && ref == "" {
		return "", "", fmt.Errorf("--assets %q: empty ref after '@'", value)
	}
	if err := ValidateAssetsSource(source); err != nil {
		return "", "", err
	}
	return source, ref, nil
}

// FormatAssetsShortcut renders the canonical <source>[@<ref>] form used by
// assets.use and the --assets CLI flag.
func FormatAssetsShortcut(source, ref string) string {
	source = strings.ToLower(strings.TrimSpace(source))
	ref = strings.TrimSpace(ref)
	if source == "" {
		return ""
	}
	if ref == "" {
		return source
	}
	return source + "@" + ref
}

// LuaPlugins returns only the Lua-type plugins.
func (cfg *ProjectConfig) LuaPlugins() []PluginConfig {
	var out []PluginConfig
	for _, p := range cfg.Plugins {
		if p.Type == "lua" || p.Type == "" {
			out = append(out, p)
		}
	}
	return out
}

// ExternalPlugins returns non-Lua plugins that need a sidecar.
func (cfg *ProjectConfig) ExternalPlugins() []PluginConfig {
	var out []PluginConfig
	for _, p := range cfg.Plugins {
		if p.Type != "lua" && p.Type != "" {
			out = append(out, p)
		}
	}
	return out
}

// AllPluginNames returns a comma-separated list of all plugin names
// for KONG_PLUGINS injection.
func (cfg *ProjectConfig) AllPluginNames() string {
	names := "bundled"
	for _, p := range cfg.Plugins {
		names += "," + p.Name
	}
	return names
}
