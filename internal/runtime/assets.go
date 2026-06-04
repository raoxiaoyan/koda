package runtime

import (
	"context"
	"fmt"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/log"
)

// buildProvider constructs the assets Provider from the pre-computed AssetsResolution.
// It does not re-detect source or re-read config — all decisions were made upstream
// in internal/app.ResolveAssets.
func (e *Environment) buildProvider(cache *assets.Cache) (assets.Provider, error) {
	res := e.assetsRes
	switch res.Source {
	case assets.SourceRegistry:
		return assets.NewRegistryProvider(e.cli, cache, res.KongVersion, ""), nil
	case assets.SourcePongo:
		return assets.NewPongoProvider(cache, res.KongVersion, res.Ref), nil
	case assets.SourceLocal:
		return assets.NewLocalProvider(cache, res.KongVersion, res.Edition, res.Mode, res.Ref, res.Path), nil
	}
	return nil, fmt.Errorf("unknown assets source %q", res.Source)
}

// ensureAssets materializes the cache entry for the pre-computed AssetsResolution
// and stores the host directory on the Environment so kongMounts can bind it
// into /kong.
func (e *Environment) ensureAssets(ctx context.Context) error {
	if e.assetsDir != "" {
		return nil
	}
	cache, err := assets.NewCache()
	if err != nil {
		return err
	}
	provider, err := e.buildProvider(cache)
	if err != nil {
		return err
	}
	dir, err := provider.Materialize(ctx)
	if err != nil {
		return fmt.Errorf("materializing %s: %w", provider.Describe(), err)
	}
	e.assetsDir = dir
	return nil
}

// PrepareAssets validates and materializes the configured spec assets into the
// host cache. Commands that do not otherwise start the runtime can call this to
// fail early on invalid asset sources or refs.
func (e *Environment) PrepareAssets(ctx context.Context) error {
	return e.ensureAssets(ctx)
}

// EnsureTestImage builds the koda test image when it is not already cached
// locally. It is a side-effect-free check + build (no postgres, no
// migrations) used by `koda run` to auto-recover when the user runs tests
// without an explicit prior `koda build`.
func (e *Environment) EnsureTestImage(ctx context.Context) (string, error) {
	testImg := e.ResolveTestImage()
	if builder.ImageExists(ctx, e.cli, testImg) {
		return testImg, nil
	}

	baseImg := e.baseImage()
	if baseImg == "" {
		return "", fmt.Errorf("no %s image configured for Kong %s", e.spec.Edition, e.kv.Version)
	}

	log.Step("Test image %s not found — building once (use 'koda build' to do this explicitly)", testImg)
	if err := e.pullImage(ctx, baseImg); err != nil {
		return "", fmt.Errorf("pulling base image %s: %w", baseImg, err)
	}
	dockerfilePath := e.ensureDockerfile(false)
	if err := builder.EnsureTestImage(ctx, e.cli, builder.ImageSpec{
		BaseImage:      baseImg,
		TestImage:      testImg,
		DockerfilePath: dockerfilePath,
		Trust:          e.trust.Build,
	}); err != nil {
		return "", fmt.Errorf("building test image: %w", err)
	}
	return testImg, nil
}
