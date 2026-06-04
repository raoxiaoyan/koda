//go:build integration
// +build integration

package runtime

import (
	"testing"

	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

// TestCustomCACertIntegration verifies the custom CA certificate workflow
// using the trust.TrustResolution path.
// Run with: go test -tags=integration ./internal/runtime -v -run TestCustomCACertIntegration
func TestCustomCACertIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test skipped in short mode")
	}

	caCertPath := writeTempCACertFile(t)

	t.Run("cert mounted at correct target", func(t *testing.T) {
		e := &Environment{
			cfg: &config.ProjectConfig{
				KongConfig: config.KongEnvConfig{Env: make(map[string]string)},
			},
			kv: &versions.KongVersion{},
			trust: trust.TrustResolution{
				Run: trust.RuntimeTrustSpec{
					Enabled:   true,
					HostPath:  caCertPath,
					MountPath: cacert.RuntimeMountPath,
				},
			},
		}
		e.kv.Env.Defaults = make(map[string]string)

		mounts := e.kongMounts("/tmp/project", true)

		found := false
		for _, m := range mounts {
			if m.Target == cacert.RuntimeMountPath {
				found = true
				if m.Source != caCertPath {
					t.Errorf("mount source = %q, want %q", m.Source, caCertPath)
				}
				if !m.ReadOnly {
					t.Error("mount should be read-only")
				}
				break
			}
		}
		if !found {
			t.Error("CA certificate mount not found")
		}
	})

	t.Run("SSL env vars set correctly", func(t *testing.T) {
		runtimeEnv := make(map[string]string, len(cacert.RuntimeEnvKeys()))
		for _, k := range cacert.RuntimeEnvKeys() {
			runtimeEnv[k] = cacert.RuntimeMountPath
		}

		e := &Environment{
			cfg: &config.ProjectConfig{
				KongConfig: config.KongEnvConfig{Env: make(map[string]string)},
			},
			kv: &versions.KongVersion{},
			trust: trust.TrustResolution{
				Run: trust.RuntimeTrustSpec{
					Enabled:   true,
					MountPath: cacert.RuntimeMountPath,
					Env:       runtimeEnv,
				},
			},
		}
		e.kv.Env.Defaults = make(map[string]string)

		env := toEnvMap(e.buildKongEnv(nil))

		expected := map[string]string{
			"SSL_CERT_FILE":       cacert.RuntimeMountPath,
			"CURL_CA_BUNDLE":      cacert.RuntimeMountPath,
			"NODE_EXTRA_CA_CERTS": cacert.RuntimeMountPath,
		}
		for varName, want := range expected {
			if got, ok := env[varName]; !ok {
				t.Errorf("env var %s not set", varName)
			} else if got != want {
				t.Errorf("%s = %q, want %q", varName, got, want)
			}
		}
	})

	t.Run("SSL env vars absent when trust disabled", func(t *testing.T) {
		e := &Environment{
			cfg: &config.ProjectConfig{
				KongConfig: config.KongEnvConfig{Env: make(map[string]string)},
			},
			kv:    &versions.KongVersion{},
			trust: trust.TrustResolution{}, // Enabled=false
		}
		e.kv.Env.Defaults = make(map[string]string)

		env := toEnvMap(e.buildKongEnv(nil))

		for _, varName := range cacert.RuntimeEnvKeys() {
			if _, ok := env[varName]; ok {
				t.Errorf("env var %s should not be set when trust is disabled", varName)
			}
		}
	})
}

func writeTempCACertFile(t *testing.T) string {
	t.Helper()
	path := t.TempDir() + "/test-ca.pem"
	if err := writeTestCACert(path); err != nil {
		t.Fatalf("writeTestCACert: %v", err)
	}
	return path
}
