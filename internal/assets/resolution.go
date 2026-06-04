package assets

// AssetsResolution is the fully-computed assets decision for one command lifecycle.
// It captures the chosen source, mode, version, ref, and path — everything needed
// to construct a Provider without re-reading config.
//
// It is produced once by internal/app and consumed by runtime executors, which
// only do provider construction and materialization from the pre-computed values.
type AssetsResolution struct {
	// Source is the chosen assets provider kind.
	Source Source
	// Mode is the local sub-mode; meaningful only when Source == SourceLocal.
	Mode LocalMode
	// KongVersion is the effective version for provider materialization
	// (from kv.AssetsRelease()). May differ from the configured version for dev aliases.
	KongVersion string
	// Edition is the Kong edition used for local provider construction.
	Edition Edition
	// Ref is the pinned git revision or provider-specific ref.
	// Empty means provider-default (e.g. pongo uses its own default).
	// For dev aliases in snapshot mode this is auto-pinned from the base image label.
	Ref string
	// Path is the effective local checkout path.
	// Empty for non-local sources.
	Path string
	// AutoDetected is true when Path was discovered via sibling auto-detection
	// (not supplied by the user via --assets-path or koda.yaml assets.path).
	AutoDetected bool
	// Reason is a human-readable explanation suitable for Info-level logging.
	Reason string
}
