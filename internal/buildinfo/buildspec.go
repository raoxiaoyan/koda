package buildinfo

// BuildSpec identifies the koda build-recipe version embedded into image and
// container names (e.g. `koda-b1-ee:3.9.1.0`).
//
// It is deliberately decoupled from the user-facing koda CLI version
// (`buildinfo.Version`) so that bug-fix releases of the CLI do not invalidate
// cached test images. Bump BuildSpec only when:
//
//   - the embedded Dockerfile.test changes in a way that affects the built layers
//   - the asset packaging layout that containers expect changes shape
//   - the container/image naming scheme itself changes
//
// Anything that is purely a CLI/UX change (flag wording, log output, command
// surface) must NOT bump BuildSpec — those releases should silently reuse the
// existing image cache.
const BuildSpec = "b1"

// EditionTag maps a koda edition string ("oss" / "enterprise") onto the short
// suffix used inside image and container names (`ce` / `ee`).
//
// Unknown / empty editions default to `ce` so we never produce an image tag
// containing an empty segment.
func EditionTag(edition string) string {
	switch edition {
	case "enterprise", "ee", "EE", "Enterprise":
		return "ee"
	default:
		return "ce"
	}
}
