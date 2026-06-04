package app

import (
	"context"
	"fmt"
	"strings"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/versions"
)

const developmentRevisionLabel = "org.opencontainers.image.revision"

// ResolveAssets computes the complete assets decision for the given Kong version.
//
// For dev aliases with local snapshot mode and no explicit ref, it inspects the
// base Kong image label (org.opencontainers.image.revision) to auto-pin the ref
// so that spec helpers stay in lock-step with the binary shipped in the image.
// Live mode is deliberately excluded from auto-pinning: the caller chose an
// unpinned worktree and downgrading to snapshot would defeat that intent.
func (c *Context) ResolveAssets(ctx context.Context, kv *versions.KongVersion) (assets.AssetsResolution, error) {
	rc := c.Config
	edition := assetsEdition(rc.Gateway.Edition)
	explicit := strings.ToLower(strings.TrimSpace(rc.Assets.Source))

	if err := config.ValidateAssetsSource(explicit); err != nil {
		return assets.AssetsResolution{}, err
	}

	det := assets.DetectSource(assets.DetectInput{
		Source:      explicit,
		Ref:         strings.TrimSpace(rc.Assets.Ref),
		Path:        strings.TrimSpace(rc.Assets.Path),
		IsDevEE:     kv.Version == versions.DevelopmentEEVersionAlias,
		IsDevAlias:  kv.IsDevelopmentAlias(),
		Edition:     edition,
		ProjectPath: rc.ProjectRoot,
	})

	// Determine the effective local path. User-supplied value wins over auto-detected.
	path := strings.TrimSpace(rc.Assets.Path)
	autoDetected := false
	if path == "" && det.AutoPath != "" {
		path = det.AutoPath
		autoDetected = true
	}

	ref := strings.TrimSpace(rc.Assets.Ref)
	mode := det.Mode

	// Auto-pin the git revision for dev aliases in snapshot mode when the user
	// has not supplied an explicit ref. This keeps spec helpers in lock-step with
	// the binary shipped in the base image.
	if ref == "" && kv.IsDevelopmentAlias() && det.Source == assets.SourceLocal && mode != assets.ModeLive {
		baseImage := resolveBaseImageRef(rc, kv)
		rev, err := imageRevisionLabel(ctx, c.cli, baseImage)
		if err != nil {
			return assets.AssetsResolution{}, fmt.Errorf("auto-resolving assets ref from %s: %w", baseImage, err)
		}
		ref = rev
		mode = assets.ModeSnapshot
	}

	// Validate the final (source, mode, ref, path) combination.
	if err := validateAssetsResolution(det.Source, mode, ref, path, edition); err != nil {
		return assets.AssetsResolution{}, err
	}

	// Log the chosen source so users can verify without --verbose.
	if det.Reason != "" {
		modeSuffix := ""
		if det.Source == assets.SourceLocal {
			modeSuffix = ":" + mode.String()
		}
		log.Infof("assets source: %s%s (%s)", det.Source, modeSuffix, det.Reason)
	}

	return assets.AssetsResolution{
		Source:       det.Source,
		Mode:         mode,
		KongVersion:  kv.AssetsRelease(),
		Edition:      edition,
		Ref:          ref,
		Path:         path,
		AutoDetected: autoDetected,
		Reason:       det.Reason,
	}, nil
}

// validateAssetsResolution checks that the resolved combination of source, mode,
// ref, and path is consistent. These are the same checks previously done inside
// runtime.buildLocalProvider.
func validateAssetsResolution(source assets.Source, mode assets.LocalMode, ref, path string, edition assets.Edition) error {
	if source != assets.SourceLocal {
		return nil
	}
	switch mode {
	case assets.ModeSnapshot:
		if ref == "" {
			return fmt.Errorf("local snapshot mode requires a pinned ref in koda.yaml assets or --assets")
		}
		if path == "" {
			return fmt.Errorf("local snapshot mode requires assets_path " +
				"(set --assets-path or KODA_KONG[_EE]_SOURCE_DIR)")
		}
	case assets.ModeLive:
		if path == "" {
			return fmt.Errorf("local live mode requires assets_path " +
				"(set --assets-path or KODA_KONG[_EE]_SOURCE_DIR)")
		}
	case assets.ModeRemote:
		if ref == "" {
			return fmt.Errorf("local remote mode requires a pinned ref in koda.yaml assets or --assets")
		}
		if edition == assets.EditionEnterprise {
			return fmt.Errorf("kong-ee assets require a local checkout " +
				"(set --assets-path or KODA_KONG_EE_SOURCE_DIR)")
		}
	}
	return nil
}

// assetsEdition maps the gateway edition string to assets.Edition.
func assetsEdition(edition string) assets.Edition {
	if strings.EqualFold(strings.TrimSpace(edition), "enterprise") {
		return assets.EditionEnterprise
	}
	return assets.EditionOSS
}

// resolveBaseImageRef returns the effective base Kong image reference for
// version probing and dev-alias ref auto-pinning.
func resolveBaseImageRef(rc ResolvedConfig, kv *versions.KongVersion) string {
	if rc.Gateway.Image != "" {
		return rc.Gateway.Image
	}
	return kv.ImageRef(rc.Gateway.Edition)
}

// imageRevisionLabel reads the OCI revision label off a Docker image.
func imageRevisionLabel(ctx context.Context, cli *dockerclient.Client, imageRef string) (string, error) {
	inspect, _, err := cli.ImageInspectWithRaw(ctx, imageRef)
	if err != nil {
		return "", fmt.Errorf("inspecting %s: %w", imageRef, err)
	}
	if inspect.Config == nil {
		return "", fmt.Errorf("image %s has no config", imageRef)
	}
	rev := strings.TrimSpace(inspect.Config.Labels[developmentRevisionLabel])
	if rev == "" {
		return "", fmt.Errorf("image %s missing label %s", imageRef, developmentRevisionLabel)
	}
	return rev, nil
}
