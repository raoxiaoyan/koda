package builder

import (
	"testing"

	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/trust"
)

func TestImageSpecZeroValue(t *testing.T) {
	var spec ImageSpec
	if spec.BaseImage != "" || spec.TestImage != "" || spec.DockerfilePath != "" {
		t.Error("zero-value ImageSpec should have empty string fields")
	}
}

func TestImageSpecTrustLabelPassthrough(t *testing.T) {
	digest := "abc123"
	spec := ImageSpec{
		BaseImage: "kong:3.9.0",
		TestImage: "koda-b1-ce:3.9.0",
		Trust: trust.BuildTrustSpec{
			Labels: map[string]string{
				cacert.ImageLabelSHA256: digest,
			},
		},
	}
	if spec.Trust.Labels[cacert.ImageLabelSHA256] != digest {
		t.Errorf("trust label not preserved: got %q, want %q",
			spec.Trust.Labels[cacert.ImageLabelSHA256], digest)
	}
}
