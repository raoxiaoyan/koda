package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

type GatewayNormalizeInput struct {
	FlagKongVersion string
	FlagEdition     string
	FlagKongImage   string
	EnvKongImage    string

	Config   *config.ProjectConfig
	Meta     config.LoadMetadata
	Registry *versions.Registry
	Docker   *dockerclient.Client
}

func NormalizeGatewayConfig(in GatewayNormalizeInput) error {
	versionExplicit := in.FlagKongVersion != "" || in.Meta.GatewayVersionSet
	editionExplicit := in.FlagEdition != "" || in.Meta.GatewayEditionSet
	imageExplicit := in.FlagKongImage != "" || strings.TrimSpace(in.EnvKongImage) != "" || in.Meta.GatewayImageSet

	if !versionExplicit {
		switch {
		case imageExplicit:
			in.Config.Gateway.Version = ""
		case editionExplicit && in.Config.Gateway.Edition == "enterprise":
			kv, err := in.Registry.LatestForEdition("enterprise")
			if err != nil {
				return err
			}
			in.Config.Gateway.Version = kv.Version
		default:
			kv, err := in.Registry.LatestForEdition("oss")
			if err != nil {
				return err
			}
			in.Config.Gateway.Version = kv.Version
		}
	}

	if !editionExplicit {
		edition, err := InferGatewayEdition(in.Config, in.Registry, in.Docker)
		if err != nil {
			return err
		}
		in.Config.Gateway.Edition = edition
	}

	if in.Config.Gateway.Edition == "" {
		in.Config.Gateway.Edition = "oss"
	}

	return nil
}

func InferGatewayEdition(cfg *config.ProjectConfig, registry *versions.Registry, cli *dockerclient.Client) (string, error) {
	if cfg.Gateway.Image != "" && cfg.Gateway.Version != versions.DevelopmentVersionAlias && cfg.Gateway.Version != versions.DevelopmentEEVersionAlias {
		imageVersion, err := builder.ResolveImageVersion(context.Background(), cli, cfg.Gateway.Image, ResolveGatewayLicense(cfg))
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
		return InferEditionFromVersionSpec(imageVersion), nil
	}

	if cfg.Gateway.Version == "" || cfg.Gateway.Version == "latest" {
		return "oss", nil
	}

	if strings.HasSuffix(cfg.Gateway.Version, ".x") {
		return InferEditionFromVersionSpec(cfg.Gateway.Version), nil
	}

	if cfg.Gateway.Version == versions.DevelopmentVersionAlias || cfg.Gateway.Version == versions.DevelopmentEEVersionAlias {
		return InferEditionFromVersionSpec(cfg.Gateway.Version), nil
	}

	if kv, err := registry.Resolve(cfg.Gateway.Version); err == nil {
		if kv.HasImageForEdition("oss") && !kv.HasImageForEdition("enterprise") {
			return "oss", nil
		}
		if kv.HasImageForEdition("enterprise") && !kv.HasImageForEdition("oss") {
			return "enterprise", nil
		}
	}

	return InferEditionFromVersionSpec(cfg.Gateway.Version), nil
}

func InferEditionFromVersionSpec(spec string) string {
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

func ResolveGatewayLicense(cfg *config.ProjectConfig) string {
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

type GatewayLicenseStatus struct {
	Source string
	Bytes  int
}

func InspectGatewayLicense(cfg *config.ProjectConfig) (GatewayLicenseStatus, error) {
	if license := strings.TrimSpace(os.Getenv("KONG_LICENSE_DATA")); license != "" {
		if err := ValidateGatewayLicenseContent(license); err != nil {
			return GatewayLicenseStatus{Source: "env KONG_LICENSE_DATA", Bytes: len(license)}, fmt.Errorf("env KONG_LICENSE_DATA: %w", err)
		}
		return GatewayLicenseStatus{Source: "env KONG_LICENSE_DATA", Bytes: len(license)}, nil
	}

	if license := strings.TrimSpace(cfg.Gateway.LicenseData); license != "" {
		if err := ValidateGatewayLicenseContent(license); err != nil {
			return GatewayLicenseStatus{Source: "koda.yaml gateway.license_data", Bytes: len(license)}, fmt.Errorf("koda.yaml gateway.license_data: %w", err)
		}
		return GatewayLicenseStatus{Source: "koda.yaml gateway.license_data", Bytes: len(license)}, nil
	}

	if path := strings.TrimSpace(cfg.Gateway.LicensePath); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return GatewayLicenseStatus{Source: "koda.yaml gateway.license_path"}, fmt.Errorf("reading gateway.license_path %q: %w", path, err)
		}
		license := strings.TrimSpace(string(data))
		if err := ValidateGatewayLicenseContent(license); err != nil {
			return GatewayLicenseStatus{Source: fmt.Sprintf("koda.yaml gateway.license_path (%s)", path), Bytes: len(license)}, fmt.Errorf("gateway.license_path %q: %w", path, err)
		}
		return GatewayLicenseStatus{Source: fmt.Sprintf("koda.yaml gateway.license_path (%s)", path), Bytes: len(license)}, nil
	}

	return GatewayLicenseStatus{}, nil
}

func ValidateGatewayLicenseContent(license string) error {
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

func FindVersionsDir(start string) (string, error) {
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
