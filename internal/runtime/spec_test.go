package runtime

import (
	"path/filepath"
	"testing"

	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

func TestResolveImageSpecIncludesTrustBuildSpec(t *testing.T) {
	tmpDir := t.TempDir()
	caCertPath := filepath.Join(tmpDir, "ca.pem")
	if err := writeTestCACert(caCertPath); err != nil {
		t.Fatalf("writeTestCACert: %v", err)
	}

	e := &Environment{
		cfg: &config.ProjectConfig{
			Gateway: config.GatewayConfig{Edition: "oss", Image: "kong:3.9"},
			Runtime: config.RuntimeConfig{CustomCACert: caCertPath},
		},
		kv: &versions.KongVersion{Version: "3.9.0"},
	}

	imageSpec, err := e.ResolveImageSpec(false)
	if err != nil {
		t.Fatalf("ResolveImageSpec: %v", err)
	}
	if imageSpec.Trust.BuildArgs[cacert.BuildArgEnabled] != cacert.EnabledBuildArgValue {
		t.Fatalf("BuildArgEnabled = %q, want %q", imageSpec.Trust.BuildArgs[cacert.BuildArgEnabled], cacert.EnabledBuildArgValue)
	}
	if imageSpec.Trust.Labels[cacert.ImageLabelSHA256] == "" {
		t.Fatal("expected image trust label SHA to be populated")
	}
}

func TestResolveRuntimeSpecIncludesTrustEnvAndMounts(t *testing.T) {
	tmpDir := t.TempDir()
	caCertPath := filepath.Join(tmpDir, "ca.pem")
	if err := writeTestCACert(caCertPath); err != nil {
		t.Fatalf("writeTestCACert: %v", err)
	}

	kv := &versions.KongVersion{Version: "3.9.0"}
	kv.Env.Defaults = map[string]string{}

	e := &Environment{
		cfg: &config.ProjectConfig{
			Gateway:    config.GatewayConfig{Edition: "oss", Image: "kong:3.9"},
			Runtime:    config.RuntimeConfig{CustomCACert: caCertPath},
			KongConfig: config.KongEnvConfig{Env: map[string]string{}},
		},
		kv: kv,
	}

	runtimeSpec, err := e.ResolveRuntimeSpec("/tmp/project", true, nil)
	if err != nil {
		t.Fatalf("ResolveRuntimeSpec: %v", err)
	}
	if runtimeSpec.Trust.Target != cacert.RuntimeMountPath {
		t.Fatalf("Trust.Target = %q, want %q", runtimeSpec.Trust.Target, cacert.RuntimeMountPath)
	}

	envMap := make(map[string]string)
	for _, pair := range runtimeSpec.KongEnv {
		parts := splitEnvVar(pair)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}
	for _, varName := range cacert.RuntimeEnvKeys() {
		if envMap[varName] != cacert.RuntimeMountPath {
			t.Fatalf("%s = %q, want %q", varName, envMap[varName], cacert.RuntimeMountPath)
		}
	}

	foundMount := false
	for _, mount := range runtimeSpec.Mounts {
		if mount.Target == cacert.RuntimeMountPath && mount.Source == caCertPath {
			foundMount = true
			break
		}
	}
	if !foundMount {
		t.Fatal("expected custom CA mount in runtime spec")
	}
}

func TestResolveMigrationSpecIncludesTrustEnvAndRuntimeVolume(t *testing.T) {
	tmpDir := t.TempDir()
	caCertPath := filepath.Join(tmpDir, "ca.pem")
	if err := writeTestCACert(caCertPath); err != nil {
		t.Fatalf("writeTestCACert: %v", err)
	}

	kv := &versions.KongVersion{Version: "3.9.0"}
	kv.Env.Defaults = map[string]string{}

	e := &Environment{
		ns: Namespace{Base: "spec-test"},
		cfg: &config.ProjectConfig{
			Gateway:    config.GatewayConfig{Edition: "oss", Image: "kong:3.9"},
			Runtime:    config.RuntimeConfig{CustomCACert: caCertPath},
			KongConfig: config.KongEnvConfig{Env: map[string]string{}},
		},
		kv: kv,
	}

	runtimeSpec, err := e.ResolveRuntimeSpec("/tmp/project", true, nil)
	if err != nil {
		t.Fatalf("ResolveRuntimeSpec: %v", err)
	}
	helperSpec := ResolveMigrationHelperSpec(runtimeSpec)
	if helperSpec.KongImage == "" {
		t.Fatal("expected migration helper image")
	}
	if len(helperSpec.Mounts) != 1 || helperSpec.Mounts[0].Target != defaultKongPrefix {
		t.Fatalf("unexpected helper mounts: %#v", helperSpec.Mounts)
	}
	envMap := make(map[string]string)
	for _, pair := range helperSpec.KongEnv {
		parts := splitEnvVar(pair)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}
	for _, varName := range cacert.RuntimeEnvKeys() {
		if envMap[varName] != cacert.RuntimeMountPath {
			t.Fatalf("%s = %q, want %q", varName, envMap[varName], cacert.RuntimeMountPath)
		}
	}
}
