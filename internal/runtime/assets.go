package runtime

import (
	"context"
	"fmt"
	"strings"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
)

// developmentRevisionLabel is read from dev/dev-ee images to auto-pin assets refs.
const developmentRevisionLabel = "org.opencontainers.image.revision"

func formatModeSuffix(r assets.Resolution) string {
	if r.Source != assets.SourceLocal {
		return ""
	}
	return ":" + r.Mode.String()
}

func sourceList() string {
	out := make([]string, 0, len(assets.AllSources))
	for _, s := range assets.AllSources {
		out = append(out, string(s))
	}
	return strings.Join(out, ", ")
}

func (e *Environment) ResolveAssets(ctx context.Context) (assets.Resolution, error) {
	cfg := e.cfg.Assets
	if err := config.ValidateAssetsSource(cfg.Source); err != nil {
		return assets.Resolution{}, err
	}
	explicit := strings.ToLower(strings.TrimSpace(cfg.Source))
	devRevision := ""
	detected := assets.DetectSource(assets.DetectInput{
		Source:      explicit,
		Ref:         strings.TrimSpace(cfg.Ref),
		Path:        strings.TrimSpace(cfg.Path),
		IsDevEE:     e.kv.Version == "dev-ee",
		IsDevAlias:  e.kv.IsDevelopmentAlias(),
		Edition:     currentEditionFromConfig(e.cfg),
		ProjectPath: e.project,
	})
	if detected.Source == assets.SourceLocal && strings.TrimSpace(cfg.Ref) == "" && e.kv.IsDevelopmentAlias() && detected.Mode != assets.ModeLive {
		baseImage := resolveBaseImageRef(e.cfg.Gateway.Image, e.kv, e.cfg.Gateway.Edition)
		rev, err := e.revisionLabelFn(ctx, e.cli, baseImage)
		if err != nil {
			return assets.Resolution{}, fmt.Errorf("auto-resolving assets ref from %s: %w", baseImage, err)
		}
		devRevision = rev
	}
	return assets.Resolve(assets.ResolveInput{
		Source:                   explicit,
		Ref:                      cfg.Ref,
		Path:                     cfg.Path,
		IsDevEE:                  e.kv.Version == "dev-ee",
		IsDevAlias:               e.kv.IsDevelopmentAlias(),
		Edition:                  currentEditionFromConfig(e.cfg),
		ProjectPath:              e.project,
		DevelopmentImageRevision: devRevision,
	}), nil
}

// imageRevisionLabel reads `org.opencontainers.image.revision` off an image.
func imageRevisionLabel(ctx context.Context, cli *dockerclient.Client, ref string) (string, error) {
	inspect, _, err := cli.ImageInspectWithRaw(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("inspecting %s: %w", ref, err)
	}
	if inspect.Config == nil {
		return "", fmt.Errorf("image %s has no config", ref)
	}
	rev := strings.TrimSpace(inspect.Config.Labels[developmentRevisionLabel])
	if rev == "" {
		return "", fmt.Errorf("image %s missing label %s", ref, developmentRevisionLabel)
	}
	return rev, nil
}

// EnsureTestImage builds the koda test image when it is not already cached
// locally. It is a side-effect-free check + build (no postgres, no
// migrations) used by `koda run` to auto-recover when the user runs tests
// without an explicit prior `koda build`.
func (x *ImageExecutor) EnsureTestImage(ctx context.Context, imageSpec builder.ImageSpec) (string, error) {
	testImg := imageSpec.TestImage
	if builder.ImageExists(ctx, x.cli, testImg) {
		return testImg, nil
	}

	baseImg := strings.TrimSpace(imageSpec.BaseImage)
	if baseImg == "" || baseImg == ":" {
		return "", fmt.Errorf("no %s image configured for Kong %s", imageSpec.Edition, imageSpec.ResolvedVersion)
	}

	log.Step("Test image %s not found — building once (use 'koda build' to do this explicitly)", testImg)
	if err := x.pullImage(ctx, baseImg); err != nil {
		return "", fmt.Errorf("pulling base image %s: %w", baseImg, err)
	}
	if err := builder.EnsureImageSpec(ctx, x.cli, imageSpec); err != nil {
		return "", fmt.Errorf("building test image: %w", err)
	}
	return testImg, nil
}

func (x *ImageExecutor) pullImage(ctx context.Context, ref string) error {
	return pullImageRef(ctx, x.cli, ref)
}

// resolveProvider picks the right Provider based on the gateway version and
// assets configuration.
func (e *Environment) resolveAssetsProvider(ctx context.Context, cache *assets.Cache) (assets.Provider, error) {
	kongVersion := e.kv.AssetsRelease()

	res, err := e.ResolveAssets(ctx)
	if err != nil {
		return nil, err
	}
	if res.Reason != "" {
		log.Infof("assets source: %s%s (%s)", res.Source, formatModeSuffix(res), res.Reason)
	}

	switch res.Source {
	case assets.SourceRegistry:
		return assets.NewRegistryProvider(e.cli, cache, kongVersion, ""), nil
	case assets.SourcePongo:
		return assets.NewPongoProvider(cache, kongVersion, res.Ref), nil
	case assets.SourceLocal:
		return e.buildLocalProvider(cache, res)
	}
	return nil, fmt.Errorf("unknown assets source %q (want one of: %s)", e.cfg.Assets.Source, sourceList())
}

func currentEditionFromConfig(cfg *config.ProjectConfig) assets.Edition {
	if strings.EqualFold(strings.TrimSpace(cfg.Gateway.Edition), "enterprise") {
		return assets.EditionEnterprise
	}
	return assets.EditionOSS
}

func (e *Environment) buildLocalProvider(cache *assets.Cache, resolved assets.Resolution) (assets.Provider, error) {
	switch resolved.Mode {
	case assets.ModeSnapshot:
		if resolved.Ref == "" {
			return nil, fmt.Errorf("local snapshot mode requires a pinned ref in koda.yaml assets or --assets")
		}
		if resolved.Path == "" {
			return nil, fmt.Errorf("local snapshot mode requires assets_path (set --assets-path or KODA_KONG[_EE]_SOURCE_DIR)")
		}
	case assets.ModeLive:
		if resolved.Path == "" {
			return nil, fmt.Errorf("local live mode requires assets_path (set --assets-path or KODA_KONG[_EE]_SOURCE_DIR)")
		}
	case assets.ModeRemote:
		if resolved.Ref == "" {
			return nil, fmt.Errorf("local remote mode requires a pinned ref in koda.yaml assets or --assets")
		}
		if currentEditionFromConfig(e.cfg) == assets.EditionEnterprise {
			return nil, fmt.Errorf("kong-ee assets require a local checkout (set --assets-path or KODA_KONG_EE_SOURCE_DIR)")
		}
	}

	return assets.NewLocalProvider(cache, e.kv.AssetsRelease(), currentEditionFromConfig(e.cfg), resolved.Mode, resolved.Ref, resolved.Path), nil
}

func (e *Environment) ensureAssetsDir(ctx context.Context) (string, error) {
	if e.assetsDir != "" {
		return e.assetsDir, nil
	}
	cache, err := assets.NewCache()
	if err != nil {
		return "", err
	}
	provider, err := e.resolveAssetsProvider(ctx, cache)
	if err != nil {
		return "", err
	}
	dir, err := provider.Materialize(ctx)
	if err != nil {
		return "", fmt.Errorf("materializing %s: %w", provider.Describe(), err)
	}
	e.assetsDir = dir
	return dir, nil
}

func (e *Environment) assetsSyncImage() string {
	return resolveKongImageRef(e.cfg.Gateway.Edition, e.kv.Version)
}
