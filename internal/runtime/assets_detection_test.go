package runtime

import (
	"testing"

	"github.com/kong/koda/internal/versions"
)

// newDetectionEnv builds a minimal Environment suitable for unit tests that
// exercise detection-adjacent helpers (image-name resolution, volume naming,
// assets sync image). Docker / network state is not touched.
func newDetectionEnv(t *testing.T, edition, _, _, projectPath string, kongVersion string) *Environment {
	t.Helper()
	kv := &versions.KongVersion{Version: kongVersion}
	return &Environment{
		kv:      kv,
		spec:    RuntimeSpec{Edition: edition},
		project: projectPath,
		// assetsRes left as zero-value: tests using this helper only exercise
		// helpers that do not depend on the pre-computed assets resolution.
	}
}

