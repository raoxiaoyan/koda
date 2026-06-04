package app

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

// DoctorExecutionPlan contains all decisions that koda build and koda run
// would use, so the doctor command reports the same effective configuration.
// Fields that could not be resolved (e.g. when version resolution fails) are
// left at their zero values; Execute skips the corresponding checks.
type DoctorExecutionPlan struct {
	Config  ResolvedConfig
	Assets  assets.AssetsResolution
	Trust   trust.TrustResolution
	Image   builder.ImageSpec
	Runtime runtime.RuntimeSpec

	appCtx *Context
	kv     *versions.KongVersion // nil when version could not be resolved
	env    *runtime.Environment  // nil when version could not be resolved
}

// PrepareDoctor resolves all configuration decisions that doctor needs to
// report. Version-specific fields (Assets, Image, Runtime, env) are populated
// only when version resolution succeeds; a non-nil error is returned for
// setup-level failures but partial plans are always returned so the caller
// can still run connectivity checks.
func (c *Context) PrepareDoctor(ctx context.Context) (DoctorExecutionPlan, error) {
	plan := DoctorExecutionPlan{
		Config: c.Config,
		Trust:  c.Trust,
		appCtx: c,
	}

	kv, err := c.ResolveVersion()
	if err != nil {
		return plan, fmt.Errorf("resolving Kong version: %w", err)
	}
	plan.kv = kv

	env, envErr := c.MakeEnvironment(ctx, kv)
	if envErr != nil {
		return plan, fmt.Errorf("preparing environment: %w", envErr)
	}
	plan.env = env
	plan.Assets = env.AssetsResolution()
	plan.Runtime = c.buildRuntimeSpec(kv)

	baseImg := c.Config.Gateway.Image
	if baseImg == "" {
		baseImg = kv.ImageRef(c.Config.Gateway.Edition)
	}
	plan.Image = builder.ImageSpec{
		BaseImage: baseImg,
		TestImage: env.ResolveTestImage(),
		Trust:     c.Trust.Build,
	}

	return plan, nil
}

// Execute runs all doctor checks and prints a summary report.
// Returns true when all checks pass, false when one or more fail.
func (p DoctorExecutionPlan) Execute(ctx context.Context) (bool, error) {
	allOK := true

	// 1. Docker daemon
	info, err := p.appCtx.DockerClient().Info(ctx)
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

	// 2. Host UID/GID
	uid := runtime.ResolveUID(p.Config.Runtime.UID, p.Config.Runtime.GID)
	log.Success("Host UID/GID detected", "uid", uid)

	// 3. Version registry
	all := p.appCtx.Registry().All()
	vers := make([]string, len(all))
	for i, kv := range all {
		vers[i] = kv.Version
	}
	log.Success("Version registry loaded", "count", len(all), "versions", strings.Join(vers, ", "))

	// 4. Kong license
	licenseStatus, licenseErr := InspectLicense(p.Config)
	switch {
	case licenseErr != nil:
		log.Error("Gateway license invalid", "err", licenseErr)
		allOK = false
	case licenseStatus.Source != "":
		log.Success("Gateway license resolved", "source", licenseStatus.Source, "bytes", licenseStatus.Bytes)
	default:
		log.Warn("Gateway license not configured (OSS mode only)")
	}

	// 5. Config file
	if p.appCtx.ConfigMeta.ConfigFileFound {
		log.Success("Config file found", "path", p.appCtx.ConfigMeta.ConfigFilePath)
	} else {
		log.Warn("No koda.yaml found — using defaults")
		log.Infof("Run 'koda init' to create one")
	}
	log.Info("Active config",
		"version", p.Config.Gateway.Version,
		"edition", p.Config.Gateway.Edition,
		"image", p.Config.Gateway.Image,
	)

	// 6. Custom CA certificate
	if !p.Trust.Enabled {
		log.Info("Custom CA certificate not configured")
	} else {
		fingerprint := p.Trust.Digest
		if len(fingerprint) > 12 {
			fingerprint = fingerprint[:12]
		}
		log.Success("Custom CA certificate valid", "path", p.Trust.ResolvedPath, "sha256", fingerprint)
	}

	// 7. Assets (requires version resolution to have succeeded)
	if p.kv != nil {
		sourceSuffix := ""
		if p.Assets.Source == assets.SourceLocal {
			sourceSuffix = ":" + p.Assets.Mode.String()
		}
		log.Info("Assets source", "source", string(p.Assets.Source)+sourceSuffix, "reason", p.Assets.Reason)

		if p.env != nil {
			if err := p.env.PrepareAssets(ctx); err != nil {
				log.Error("Configured test assets invalid", "err", err)
				allOK = false
			} else {
				log.Success("Configured test assets validated")
			}
		}
	}

	// 8. Enterprise checks (requires version resolution)
	if p.Config.Gateway.Edition == "enterprise" && p.kv != nil {
		eeImg := p.Image.BaseImage
		if eeImg != "" && eeImg != ":" {
			log.Success("EE image configured", "image", eeImg)
		} else {
			log.Error("EE image not configured", "version", p.kv.Version)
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

	return allOK, nil
}
