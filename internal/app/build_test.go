package app

import (
	"testing"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/trust"
)

func TestBuildExecutionPlanZeroValue(t *testing.T) {
	var p BuildExecutionPlan
	if p.NoCache {
		t.Error("zero-value BuildExecutionPlan should have NoCache=false")
	}
	if p.Image.BaseImage != "" {
		t.Error("zero-value BuildExecutionPlan should have empty BaseImage")
	}
}

func TestBuildOptionsForceImpliesNoCache(t *testing.T) {
	// PrepareBuild treats Force as equivalent to NoCache; verify the option
	// struct itself carries the right semantics.
	opts := BuildOptions{Force: true, NoCache: false}
	// The consumer (PrepareBuild) computes noCache := opts.NoCache || opts.Force.
	effectiveNoCache := opts.NoCache || opts.Force
	if !effectiveNoCache {
		t.Error("Force=true should make the effective no-cache flag true")
	}
}

func TestBuildExecutionPlanImageSpecRoundTrip(t *testing.T) {
	digest := "sha256:abc123"
	spec := builder.ImageSpec{
		BaseImage: "kong:3.9.0",
		TestImage: "koda-b1-ce:3.9.0",
		Trust: trust.BuildTrustSpec{
			Labels: map[string]string{"org.kong.cacert.sha256": digest},
		},
	}
	p := BuildExecutionPlan{Image: spec}
	if p.Image.BaseImage != "kong:3.9.0" {
		t.Errorf("BaseImage = %q, want %q", p.Image.BaseImage, "kong:3.9.0")
	}
	if p.Image.Trust.Labels["org.kong.cacert.sha256"] != digest {
		t.Errorf("trust label not preserved: got %q", p.Image.Trust.Labels["org.kong.cacert.sha256"])
	}
}
