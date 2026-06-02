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
	"github.com/kong/koda/internal/versions"
)

func TestKongMountsIncludesCustomCACert(t *testing.T) {
	tmpDir := t.TempDir()
	caCertPath := filepath.Join(tmpDir, "ca.pem")
	if err := writeTestCACert(caCertPath); err != nil {
		t.Fatalf("writeTestCACert: %v", err)
	}

	e := &Environment{
		cfg: &config.ProjectConfig{
			Runtime: config.RuntimeConfig{
				CustomCACert: caCertPath,
			},
		},
	}

	mounts := e.kongMounts("/tmp/project", true)

	// Find the CA cert mount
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

func TestKongMountsSkipsInvalidCustomCACert(t *testing.T) {
	e := &Environment{
		cfg: &config.ProjectConfig{
			Runtime: config.RuntimeConfig{
				CustomCACert: "/nonexistent/ca.pem",
			},
		},
	}

	mounts := e.kongMounts("/tmp/project", true)

	// Verify no CA cert mount was added
	for _, m := range mounts {
		if m.Target == cacert.RuntimeMountPath {
			t.Fatal("should not mount nonexistent CA certificate file")
		}
	}
}

func TestBuildKongEnvIncludesCAEnvVars(t *testing.T) {
	tmpDir := t.TempDir()
	caCertPath := filepath.Join(tmpDir, "ca.pem")
	if err := writeTestCACert(caCertPath); err != nil {
		t.Fatalf("writeTestCACert: %v", err)
	}

	kv := &versions.KongVersion{}
	kv.Env.Defaults = make(map[string]string)

	e := &Environment{
		cfg: &config.ProjectConfig{
			Runtime: config.RuntimeConfig{
				CustomCACert: caCertPath,
			},
			KongConfig: config.KongEnvConfig{
				Env: make(map[string]string),
			},
		},
		kv: kv,
	}

	env := e.buildKongEnv(nil)

	// Convert to map for easier checking
	envMap := make(map[string]string)
	for _, pair := range env {
		parts := splitEnvVar(pair)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}

	expectedVars := cacert.RuntimeEnvKeys()
	for _, varName := range expectedVars {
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
			Runtime: config.RuntimeConfig{},
			KongConfig: config.KongEnvConfig{
				Env: make(map[string]string),
			},
		},
		kv: kv,
	}

	env := e.buildKongEnv(nil)

	// Convert to map for easier checking
	envMap := make(map[string]string)
	for _, pair := range env {
		parts := splitEnvVar(pair)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}

	restrictedVars := cacert.RuntimeEnvKeys()
	for _, varName := range restrictedVars {
		if _, ok := envMap[varName]; ok {
			t.Errorf("environment variable %s should not be set when CustomCACert is not configured", varName)
		}
	}
}

func TestValidateCustomCACertRejectsInvalidPEM(t *testing.T) {
	tmpDir := t.TempDir()
	caCertPath := filepath.Join(tmpDir, "ca.pem")
	if err := os.WriteFile(caCertPath, []byte("not a certificate"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	e := &Environment{
		cfg: &config.ProjectConfig{
			Runtime: config.RuntimeConfig{CustomCACert: caCertPath},
		},
	}

	if err := validateCustomCACertConfig(e.cfg); err == nil {
		t.Fatal("validateCustomCACert should reject invalid PEM data")
	}
}

// splitEnvVar splits an environment variable string into key and value
func splitEnvVar(envVar string) []string {
	for i := 0; i < len(envVar); i++ {
		if envVar[i] == '=' {
			return []string{envVar[:i], envVar[i+1:]}
		}
	}
	return []string{envVar}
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
