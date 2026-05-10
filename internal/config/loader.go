package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/viper"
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

	if err := v.Unmarshal(cfg); err != nil {
		return nil, meta, fmt.Errorf("parsing koda.yaml: %w", err)
	}

	return cfg, meta, nil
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
func ApplyFlags(cfg *ProjectConfig, version, edition, image string, uid int) {
	if version != "" {
		cfg.Gateway.Version = version
	}
	if edition != "" {
		cfg.Gateway.Edition = edition
	}
	if image != "" {
		cfg.Gateway.Image = image
	}
	if uid > 0 {
		cfg.Runtime.UID = uid
	}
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
