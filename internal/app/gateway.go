package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/versions"
)

// LicenseStatus describes the gateway license resolution result.
// Used by the doctor command to display detailed status.
type LicenseStatus struct {
	Source string // human-readable source description; empty when no license found
	Bytes  int
}

// normalizeGateway fills in implied gateway fields (edition, version) that
// require the version registry or the Docker client to compute. It is called
// by Setup after Resolve and registry/client construction.
//
// The rm.versionExplicit / editionExplicit flags prevent us from overwriting a
// value the user set intentionally with an inferred default.
func normalizeGateway(rc *ResolvedConfig, rm resolveMetadata, registry *versions.Registry, cli *dockerclient.Client) error {
	if !rm.versionExplicit {
		switch {
		case rm.imageExplicit:
			rc.Gateway.Version = ""
		case rm.editionExplicit && rc.Gateway.Edition == "enterprise":
			kv, err := registry.LatestForEdition("enterprise")
			if err != nil {
				return err
			}
			rc.Gateway.Version = kv.Version
		default:
			kv, err := registry.LatestForEdition("oss")
			if err != nil {
				return err
			}
			rc.Gateway.Version = kv.Version
		}
	}

	if !rm.editionExplicit {
		edition, err := inferEdition(rc, registry, cli)
		if err != nil {
			return err
		}
		rc.Gateway.Edition = edition
	}

	if rc.Gateway.Edition == "" {
		rc.Gateway.Edition = "oss"
	}

	return nil
}

// inferEdition determines the Kong edition (oss / enterprise) from the gateway
// configuration when the user did not specify it explicitly.
func inferEdition(rc *ResolvedConfig, registry *versions.Registry, cli *dockerclient.Client) (string, error) {
	// Custom image: probe the running Kong to read its version, then look it up.
	if rc.Gateway.Image != "" &&
		rc.Gateway.Version != versions.DevelopmentVersionAlias &&
		rc.Gateway.Version != versions.DevelopmentEEVersionAlias {

		imageVersion, err := builder.ResolveImageVersion(context.Background(), cli, rc.Gateway.Image, resolveLicenseData(rc))
		if err != nil {
			return "", fmt.Errorf("reading Kong version from gateway image %s: %w", rc.Gateway.Image, err)
		}
		if kv, err := registry.Resolve(imageVersion); err == nil {
			if kv.HasImageForEdition("oss") && !kv.HasImageForEdition("enterprise") {
				return "oss", nil
			}
			if kv.HasImageForEdition("enterprise") && !kv.HasImageForEdition("oss") {
				return "enterprise", nil
			}
		}
		return inferEditionFromVersion(imageVersion), nil
	}

	if rc.Gateway.Version == "" || rc.Gateway.Version == "latest" {
		return "oss", nil
	}
	if strings.HasSuffix(rc.Gateway.Version, ".x") {
		return inferEditionFromVersion(rc.Gateway.Version), nil
	}
	if rc.Gateway.Version == versions.DevelopmentVersionAlias ||
		rc.Gateway.Version == versions.DevelopmentEEVersionAlias {
		return inferEditionFromVersion(rc.Gateway.Version), nil
	}

	if kv, err := registry.Resolve(rc.Gateway.Version); err == nil {
		if kv.HasImageForEdition("oss") && !kv.HasImageForEdition("enterprise") {
			return "oss", nil
		}
		if kv.HasImageForEdition("enterprise") && !kv.HasImageForEdition("oss") {
			return "enterprise", nil
		}
	}

	return inferEditionFromVersion(rc.Gateway.Version), nil
}

// inferEditionFromVersion infers the Kong edition from a version spec string.
// This is a heuristic: 3-part versions are OSS, 4-part versions are enterprise.
func inferEditionFromVersion(spec string) string {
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

// InspectLicense resolves the gateway license and returns its status.
// Used by the doctor command to display detailed source information.
func InspectLicense(rc ResolvedConfig) (LicenseStatus, error) {
	if license := strings.TrimSpace(os.Getenv("KONG_LICENSE_DATA")); license != "" {
		if err := validateLicense(license); err != nil {
			return LicenseStatus{Source: "env KONG_LICENSE_DATA", Bytes: len(license)}, fmt.Errorf("env KONG_LICENSE_DATA: %w", err)
		}
		return LicenseStatus{Source: "env KONG_LICENSE_DATA", Bytes: len(license)}, nil
	}

	if license := strings.TrimSpace(rc.Gateway.LicenseData); license != "" {
		if err := validateLicense(license); err != nil {
			return LicenseStatus{Source: "koda.yaml gateway.license_data", Bytes: len(license)}, fmt.Errorf("koda.yaml gateway.license_data: %w", err)
		}
		return LicenseStatus{Source: "koda.yaml gateway.license_data", Bytes: len(license)}, nil
	}

	if path := strings.TrimSpace(rc.Gateway.LicensePath); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return LicenseStatus{Source: "koda.yaml gateway.license_path"}, fmt.Errorf("reading gateway.license_path %q: %w", path, err)
		}
		license := strings.TrimSpace(string(data))
		src := fmt.Sprintf("koda.yaml gateway.license_path (%s)", path)
		if err := validateLicense(license); err != nil {
			return LicenseStatus{Source: src, Bytes: len(license)}, fmt.Errorf("gateway.license_path %q: %w", path, err)
		}
		return LicenseStatus{Source: src, Bytes: len(license)}, nil
	}

	return LicenseStatus{}, nil
}

// resolveLicenseData returns the effective Kong license string from all sources
// (env > koda.yaml inline > koda.yaml file path). Used when probing a custom
// Kong image for its version via a temporary container.
func resolveLicenseData(rc *ResolvedConfig) string {
	if license := strings.TrimSpace(os.Getenv("KONG_LICENSE_DATA")); license != "" {
		return license
	}
	if license := strings.TrimSpace(rc.Gateway.LicenseData); license != "" {
		return license
	}
	if rc.Gateway.LicensePath == "" {
		return ""
	}
	data, err := os.ReadFile(rc.Gateway.LicensePath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// validateLicense checks that s is a non-empty JSON object with a top-level
// "license" key, which is the minimum structural validity check for a Kong
// Enterprise license string.
func validateLicense(s string) error {
	trimmed := strings.TrimSpace(s)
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
