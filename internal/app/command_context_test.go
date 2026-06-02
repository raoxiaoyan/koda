package app

import (
	"testing"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

func TestCommandContextResolveVersionUsesRegistrySpec(t *testing.T) {
	registry, err := versions.LoadRegistry("")
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}

	ctx := &CommandContext{
		Config:   &config.ProjectConfig{Gateway: config.GatewayConfig{Version: "3.9.0", Edition: "oss"}},
		Registry: registry,
	}

	kv, err := ctx.ResolveVersion()
	if err != nil {
		t.Fatalf("ResolveVersion: %v", err)
	}
	if kv.Version != "3.9.0" {
		t.Fatalf("expected 3.9.0, got %s", kv.Version)
	}
}

func TestCommandContextResolveRuntimeEnvironment(t *testing.T) {
	registry, err := versions.LoadRegistry("")
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}

	ctx := &CommandContext{
		Config:      &config.ProjectConfig{Gateway: config.GatewayConfig{Version: "3.9.0", Edition: "oss"}},
		Registry:    registry,
		ProjectPath: t.TempDir(),
		VersionsDir: t.TempDir(),
	}

	kv, env, err := ctx.ResolveRuntimeEnvironment()
	if err != nil {
		t.Fatalf("ResolveRuntimeEnvironment: %v", err)
	}
	if kv.Version != "3.9.0" {
		t.Fatalf("expected resolved version 3.9.0, got %s", kv.Version)
	}
	if env == nil {
		t.Fatal("expected runtime environment")
	}
	if _, err := env.ResolveImageSpec(false); err != nil {
		t.Fatalf("ResolveImageSpec: %v", err)
	}
	if _, err := env.ResolveRuntimeSpec(ctx.ProjectPath, true, nil); err != nil {
		t.Fatalf("ResolveRuntimeSpec: %v", err)
	}
}
