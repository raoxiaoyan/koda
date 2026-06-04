package runtime

import (
	"testing"
	"time"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/trust"
)

func TestNewEnvironmentAppliesHealthTimeout(t *testing.T) {
	spec := RuntimeSpec{HealthTimeout: "90s"}
	env, err := NewEnvironment(nil, Namespace{}, nil, spec, "", "", trust.TrustResolution{}, assets.AssetsResolution{})
	if err != nil {
		t.Fatalf("NewEnvironment: %v", err)
	}
	if env.timeout != 90*time.Second {
		t.Errorf("timeout = %v, want 90s", env.timeout)
	}
}

func TestNewEnvironmentDefaultsTimeoutOnInvalidDuration(t *testing.T) {
	spec := RuntimeSpec{HealthTimeout: "notaduration"}
	env, err := NewEnvironment(nil, Namespace{}, nil, spec, "", "", trust.TrustResolution{}, assets.AssetsResolution{})
	if err != nil {
		t.Fatalf("NewEnvironment: %v", err)
	}
	if env.timeout != 120*time.Second {
		t.Errorf("timeout = %v, want 120s (default)", env.timeout)
	}
}

func TestNewEnvironmentResolvesUID(t *testing.T) {
	spec := RuntimeSpec{UID: 1234, GID: 5678}
	env, err := NewEnvironment(nil, Namespace{}, nil, spec, "", "", trust.TrustResolution{}, assets.AssetsResolution{})
	if err != nil {
		t.Fatalf("NewEnvironment: %v", err)
	}
	if env.uid.UID != 1234 || env.uid.GID != 5678 {
		t.Errorf("uid = %v, want 1234:5678", env.uid)
	}
}

func TestNewEnvironmentStoresSpec(t *testing.T) {
	spec := RuntimeSpec{
		Edition:     "enterprise",
		BaseImage:   "kong-ee:3.9.1.0",
		LicenseData: `{"license":{}}`,
		Postgres:    true,
		SpecDir:     "spec",
	}
	env, err := NewEnvironment(nil, Namespace{}, nil, spec, "", "", trust.TrustResolution{}, assets.AssetsResolution{})
	if err != nil {
		t.Fatalf("NewEnvironment: %v", err)
	}
	if env.spec.Edition != "enterprise" {
		t.Errorf("spec.Edition = %q, want %q", env.spec.Edition, "enterprise")
	}
	if !env.spec.Postgres {
		t.Error("spec.Postgres should be true")
	}
}

func TestResolveUIDUsesProvidedValues(t *testing.T) {
	uid := ResolveUID(42, 99)
	if uid.UID != 42 || uid.GID != 99 {
		t.Errorf("ResolveUID(42,99) = %v, want 42:99", uid)
	}
}

func TestResolveUIDDefaultsGIDToUID(t *testing.T) {
	uid := ResolveUID(42, 0)
	if uid.UID != 42 || uid.GID != 42 {
		t.Errorf("ResolveUID(42,0) = %v, want 42:42", uid)
	}
}

func TestResolveUIDFallsBackToSystemUID(t *testing.T) {
	uid := ResolveUID(0, 0)
	if uid.UID <= 0 {
		t.Errorf("ResolveUID(0,0) should detect a positive system UID, got %d", uid.UID)
	}
}
