package runtime

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/docker/docker/api/types/mount"
	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

func TestKongMountsIncludesCustomCACert(t *testing.T) {
	tmpDir := t.TempDir()
	caCertPath := filepath.Join(tmpDir, "ca.pem")
	if err := writeTestCACert(caCertPath); err != nil {
		t.Fatalf("writeTestCACert: %v", err)
	}

	e := &Environment{
		cfg: &config.ProjectConfig{},
		trust: trust.TrustResolution{
			Run: trust.RuntimeTrustSpec{
				Enabled:   true,
				HostPath:  caCertPath,
				MountPath: cacert.RuntimeMountPath,
			},
		},
	}

	mounts := e.kongMounts("/tmp/project", true)

	var caCertMount *mount.Mount
	for i := range mounts {
		if mounts[i].Target == cacert.RuntimeMountPath {
			caCertMount = &mounts[i]
			break
		}
	}

	if caCertMount == nil {
		t.Fatal("custom CA certificate mount not found")
	}
	if caCertMount.Source != caCertPath {
		t.Errorf("mount source = %q, want %q", caCertMount.Source, caCertPath)
	}
	if !caCertMount.ReadOnly {
		t.Errorf("mount should be read-only")
	}
}

func TestKongMountsSkipsCAMountWhenNotConfigured(t *testing.T) {
	e := &Environment{
		cfg:   &config.ProjectConfig{},
		trust: trust.TrustResolution{}, // Enabled=false
	}

	mounts := e.kongMounts("/tmp/project", true)

	for _, m := range mounts {
		if m.Target == cacert.RuntimeMountPath {
			t.Fatal("should not mount CA certificate when trust is disabled")
		}
	}
}

func TestBuildKongEnvIncludesCAEnvVars(t *testing.T) {
	kv := &versions.KongVersion{}
	kv.Env.Defaults = make(map[string]string)

	runtimeEnv := make(map[string]string, len(cacert.RuntimeEnvKeys()))
	for _, k := range cacert.RuntimeEnvKeys() {
		runtimeEnv[k] = cacert.RuntimeMountPath
	}

	e := &Environment{
		cfg: &config.ProjectConfig{
			KongConfig: config.KongEnvConfig{Env: make(map[string]string)},
		},
		kv: kv,
		trust: trust.TrustResolution{
			Run: trust.RuntimeTrustSpec{
				Enabled:   true,
				MountPath: cacert.RuntimeMountPath,
				Env:       runtimeEnv,
			},
		},
	}

	envMap := buildEnvMap(e.buildKongEnv(nil))

	for _, varName := range cacert.RuntimeEnvKeys() {
		if val, ok := envMap[varName]; !ok {
			t.Errorf("environment variable %s not found", varName)
		} else if val != cacert.RuntimeMountPath {
			t.Errorf("%s = %q, want %s", varName, val, cacert.RuntimeMountPath)
		}
	}
}

func TestBuildKongEnvSkipsCAEnvVarsWhenNotConfigured(t *testing.T) {
	kv := &versions.KongVersion{}
	kv.Env.Defaults = make(map[string]string)

	e := &Environment{
		cfg: &config.ProjectConfig{
			KongConfig: config.KongEnvConfig{Env: make(map[string]string)},
		},
		kv:    kv,
		trust: trust.TrustResolution{}, // Enabled=false
	}

	envMap := buildEnvMap(e.buildKongEnv(nil))

	for _, varName := range cacert.RuntimeEnvKeys() {
		if _, ok := envMap[varName]; ok {
			t.Errorf("environment variable %s should not be set when trust is disabled", varName)
		}
	}
}

// buildEnvMap converts "KEY=VALUE" pairs to a map for assertion.
func buildEnvMap(pairs []string) map[string]string {
	m := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		for i := 0; i < len(pair); i++ {
			if pair[i] == '=' {
				m[pair[:i]] = pair[i+1:]
				break
			}
		}
	}
	return m
}

func writeTestCACert(certPath string) error {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}

	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "koda-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}

	certBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		return err
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certBytes})
	return os.WriteFile(certPath, certPEM, 0o644)
}
