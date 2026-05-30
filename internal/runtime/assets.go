package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
)

// developmentRevisionLabel is the OCI label on Kong development images carrying
// the source commit. koda uses it to auto-pin the ref portion of koda.yaml
// assets for dev / dev-ee when the user has not set one explicitly.
const developmentRevisionLabel = "org.opencontainers.image.revision"

// resolution captures the decisions detectAssetsSource has made for one
// invocation. It exists so the resolver can stay pure (no side effects on
// cfg) and the caller can log a single coherent line.
type resolution struct {
	source   assets.Source
	mode     assets.LocalMode // meaningful only when source == SourceLocal
	autoPath string           // sibling checkout discovered by auto-detection
	reason   string           // free-form, logged at Info level
}

// resolveAssetsProvider picks the right Provider based on the gateway version
// and assets configuration.
//
// Resolution priority (highest first):
//
//  1. cfg.Assets.Source set explicitly (via --assets or koda.yaml assets)
//     → use it verbatim; for local, pick the mode
//     from the (path-set, ref-set) matrix.
//  2. dev / dev-ee aliases → local with ref auto-pinned from the base image's
//     org.opencontainers.image.revision label (snapshot mode).
//  3. Auto-detected sibling local checkout (KODA_KONG[_EE]_SOURCE_DIR or
//     `<project>/../{kong,kong-ee}/.git`) when a normalized ref is already
//     present on cfg.Assets → local in
//     snapshot mode against that path.
//  4. pongo at DefaultPongoRef — the everyday default for released versions.
//
// The chosen source/mode is logged so users can verify which path koda picked
// without needing --verbose.
func (e *Environment) resolveAssetsProvider(ctx context.Context, cache *assets.Cache) (assets.Provider, error) {
	cfg := e.cfg.Assets
	if err := config.ValidateAssetsSource(cfg.Source); err != nil {
		return nil, err
	}
	explicit := strings.ToLower(strings.TrimSpace(cfg.Source))
	kongVersion := e.kv.AssetsRelease()

	res := e.detectAssetsSource(explicit)
	if res.reason != "" {
		log.Infof("assets source: %s%s (%s)", res.source, formatModeSuffix(res), res.reason)
	}

	// Auto-detection may discover a path the user didn't write in koda.yaml.
	// Prefer the explicit value when set, fall back to the detected one.
	repoPath := strings.TrimSpace(cfg.Path)
	if repoPath == "" {
		repoPath = res.autoPath
	}

	switch res.source {
	case assets.SourceRegistry:
		return assets.NewRegistryProvider(e.cli, cache, kongVersion, ""), nil
	case assets.SourcePongo:
		return assets.NewPongoProvider(cache, kongVersion, cfg.Ref), nil
	case assets.SourceLocal:
		return e.buildLocalProvider(ctx, cache, res.mode, repoPath)
	}
	return nil, fmt.Errorf("unknown assets source %q (want one of: %s)", cfg.Source, sourceList())
}

// formatModeSuffix renders ":<mode>" for local sources so the log line is
// unambiguous. Non-local sources return "".
func formatModeSuffix(r resolution) string {
	if r.source != assets.SourceLocal {
		return ""
	}
	return ":" + r.mode.String()
}

func sourceList() string {
	out := make([]string, 0, len(assets.AllSources))
	for _, s := range assets.AllSources {
		out = append(out, string(s))
	}
	return strings.Join(out, ", ")
}

// detectAssetsSource picks the source, sub-mode, and any auto-detected path.
// It is deliberately pure (never mutates e.cfg) so it is safe to call multiple
// times and easy to test.
func (e *Environment) detectAssetsSource(explicit string) resolution {
	pathSet := strings.TrimSpace(e.cfg.Assets.Path) != ""
	refSet := strings.TrimSpace(e.cfg.Assets.Ref) != ""

	if explicit != "" {
		src := assets.Source(explicit)
		if src == assets.SourceLocal {
			mode, autoPath, reason := e.pickLocalMode(pathSet, refSet)
			return resolution{source: assets.SourceLocal, mode: mode, autoPath: autoPath, reason: reason}
		}
		return resolution{source: src, reason: "explicit, via --assets / koda.yaml assets"}
	}

	// dev / dev-ee aliases imply local assets. The runtime auto-pins the ref
	// from the base image's revision label later, so we report snapshot mode
	// here even though we haven't read the label yet.
	switch {
	case e.kv.Version == "dev-ee":
		return resolution{source: assets.SourceLocal, mode: assets.ModeSnapshot, reason: "dev-ee alias → local kong-ee snapshot"}
	case e.kv.IsDevelopmentAlias():
		return resolution{source: assets.SourceLocal, mode: assets.ModeSnapshot, reason: "dev alias → local kong snapshot"}
	}

	// Sibling auto-detection (snapshot only): we only promote to local when
	// the user has supplied an explicit ref. Without one we have no git
	// revision to extract and live mode wasn't asked for either.
	if refSet {
		if dir, ok := e.detectSiblingCheckout(); ok {
			return resolution{
				source:   assets.SourceLocal,
				mode:     assets.ModeSnapshot,
				autoPath: dir,
				reason:   fmt.Sprintf("auto-detected local %s checkout at %s", currentEdition(e).Repo(), dir),
			}
		}
	}

	return resolution{source: assets.SourcePongo, reason: "default for non-dev versions"}
}

// pickLocalMode applies the (path, ref) matrix when the user explicitly chose
// source: local.
func (e *Environment) pickLocalMode(pathSet, refSet bool) (assets.LocalMode, string, string) {
	switch {
	case pathSet && refSet:
		return assets.ModeSnapshot, "", "explicit local (snapshot: path + ref)"
	case pathSet && !refSet:
		return assets.ModeLive, "", "explicit local (live: path only)"
	case !pathSet && refSet:
		return assets.ModeRemote, "", "explicit local (remote: ref only)"
	}
	// Both unset → auto-detect sibling checkout, fall through to live mode.
	if dir, ok := e.detectSiblingCheckout(); ok {
		return assets.ModeLive, dir, fmt.Sprintf("explicit local (auto: sibling %s at %s → live)", currentEdition(e).Repo(), dir)
	}
	return assets.ModeLive, "", "explicit local (auto)"
}

// detectSiblingCheckout consults the edition-appropriate env var first, then
// falls back to a sibling `<project>/../{kong|kong-ee}/.git` directory.
func (e *Environment) detectSiblingCheckout() (string, bool) {
	edition := currentEdition(e)
	envVar := "KODA_KONG_SOURCE_DIR"
	repo := "kong"
	if edition == assets.EditionEnterprise {
		envVar = "KODA_KONG_EE_SOURCE_DIR"
		repo = "kong-ee"
	}
	return detectLocalKongCheckout(envVar, e.projectPath(), repo)
}

// currentEdition is shorthand: enterprise iff cfg.Gateway.Edition is the
// canonical "enterprise" string. Anything else (including empty) is OSS.
func currentEdition(e *Environment) assets.Edition {
	if strings.EqualFold(strings.TrimSpace(e.cfg.Gateway.Edition), "enterprise") {
		return assets.EditionEnterprise
	}
	return assets.EditionOSS
}

// detectLocalKongCheckout returns the absolute path of a sibling Kong source
// checkout when one is available. It checks the env var override first, then
// looks for `<projectParent>/<repoSlug>/.git`. The boolean is false when no
// checkout can be found.
func detectLocalKongCheckout(envVar, projectPath, repoSlug string) (string, bool) {
	if v := strings.TrimSpace(os.Getenv(envVar)); v != "" {
		if abs, err := filepath.Abs(v); err == nil {
			if _, err := os.Stat(filepath.Join(abs, ".git")); err == nil {
				return abs, true
			}
		}
	}
	if projectPath == "" {
		return "", false
	}
	candidate := filepath.Join(filepath.Dir(projectPath), repoSlug)
	if _, err := os.Stat(filepath.Join(candidate, ".git")); err == nil {
		abs, err := filepath.Abs(candidate)
		if err != nil {
			return "", false
		}
		return abs, true
	}
	return "", false
}

// projectPath returns the absolute plugin project root recorded on the
// Environment. Auto-detection uses it to locate sibling Kong source checkouts.
func (e *Environment) projectPath() string {
	return e.project
}

func (e *Environment) buildLocalProvider(ctx context.Context, cache *assets.Cache, mode assets.LocalMode, repoPath string) (assets.Provider, error) {
	cfg := e.cfg.Assets
	ref := strings.TrimSpace(cfg.Ref)

	// Auto-pin the ref portion from the dev image's revision label when the user hasn't
	// set one explicitly. This keeps spec helpers in lock-step with the
	// binary that ships in the base image.
	// Skip when mode is already live: the caller explicitly chose an unpinned
	// worktree and silently downgrading to snapshot would defeat that intent.
	if ref == "" && e.kv.IsDevelopmentAlias() && mode != assets.ModeLive {
		rev, err := e.revisionLabelFn(ctx, e.cli, e.baseImage())
		if err != nil {
			return nil, fmt.Errorf("auto-resolving assets ref from %s: %w", e.baseImage(), err)
		}
		ref = rev
		mode = assets.ModeSnapshot
	}

	switch mode {
	case assets.ModeSnapshot:
		if ref == "" {
			return nil, fmt.Errorf("local snapshot mode requires a pinned ref in koda.yaml assets or --assets")
		}
		if repoPath == "" {
			return nil, fmt.Errorf("local snapshot mode requires assets_path " +
				"(set --assets-path or KODA_KONG[_EE]_SOURCE_DIR)")
		}
	case assets.ModeLive:
		if repoPath == "" {
			return nil, fmt.Errorf("local live mode requires assets_path " +
				"(set --assets-path or KODA_KONG[_EE]_SOURCE_DIR)")
		}
	case assets.ModeRemote:
		if ref == "" {
			return nil, fmt.Errorf("local remote mode requires a pinned ref in koda.yaml assets or --assets")
		}
		if currentEdition(e) == assets.EditionEnterprise {
			return nil, fmt.Errorf("kong-ee assets require a local checkout " +
				"(set --assets-path or KODA_KONG_EE_SOURCE_DIR)")
		}
	}

	return assets.NewLocalProvider(cache, e.kv.AssetsRelease(), currentEdition(e), mode, ref, repoPath), nil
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

// ensureAssets resolves the asset provider, materializes the cache entry, and
// caches the host directory on the Environment so subsequent kongMounts() can
// bind it into /kong.
func (e *Environment) ensureAssets(ctx context.Context) error {
	if e.assetsDir != "" {
		return nil
	}
	cache, err := assets.NewCache()
	if err != nil {
		return err
	}
	provider, err := e.resolveAssetsProvider(ctx, cache)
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
	if err := e.validateCustomCACert(); err != nil {
		return "", err
	}

	testImg := e.ResolveTestImage()
	if builder.ImageExists(ctx, e.cli, testImg) {
		return testImg, nil
	}

	baseImg := e.baseImage()
	if e.cfg.Gateway.Image == "" && !e.kv.HasImageForEdition(e.cfg.Gateway.Edition) {
		return "", fmt.Errorf("no %s image configured for Kong %s", e.cfg.Gateway.Edition, e.kv.Version)
	}

	log.Step("Test image %s not found — building once (use 'koda build' to do this explicitly)", testImg)
	if err := e.pullImage(ctx, baseImg); err != nil {
		return "", fmt.Errorf("pulling base image %s: %w", baseImg, err)
	}
	dockerfilePath := e.ensureDockerfile(false)
	if err := builder.EnsureTestImage(ctx, e.cli, baseImg, testImg, dockerfilePath, e.cfg.Runtime.CustomCACert); err != nil {
		return "", fmt.Errorf("building test image: %w", err)
	}
	return testImg, nil
}
