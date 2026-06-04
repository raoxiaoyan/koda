package builder

import "github.com/kong/koda/internal/trust"

// ImageSpec is the frozen set of inputs consumed by the builder executor.
// It is produced once by internal/app and passed directly to builder functions,
// so the builder executes a spec rather than re-interpreting raw config.
type ImageSpec struct {
	// BaseImage is the official Kong base image (no test tools).
	BaseImage string
	// TestImage is the local tag for the koda test image derived from BaseImage.
	TestImage string
	// DockerfilePath is the resolved path to a custom Dockerfile, or "" to use
	// the embedded Dockerfile.test.
	DockerfilePath string
	// Trust carries the custom CA certificate inputs needed during the build.
	Trust trust.BuildTrustSpec
}
