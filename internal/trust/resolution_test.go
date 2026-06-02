package trust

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

	"github.com/kong/koda/internal/cacert"
)

func TestResolveOptionalReturnsDisabledResolutionForEmptyPath(t *testing.T) {
	resolved, err := ResolveOptional("")
	if err != nil {
		t.Fatalf("ResolveOptional: %v", err)
	}
	if resolved == nil {
		t.Fatal("expected non-nil resolution")
	}
	if resolved.Enabled {
		t.Fatal("expected disabled resolution")
	}
}

func TestResolveOptionalBuildsRuntimeSpec(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "ca.pem")
	writeCert(t, certPath)

	resolved, err := ResolveOptional(certPath)
	if err != nil {
		t.Fatalf("ResolveOptional: %v", err)
	}
	if !resolved.Enabled {
		t.Fatal("expected enabled resolution")
	}
	if resolved.Runtime.Source != certPath {
		t.Fatalf("runtime source = %q, want %q", resolved.Runtime.Source, certPath)
	}
	if resolved.Runtime.Target != cacert.RuntimeMountPath {
		t.Fatalf("runtime target = %q, want %q", resolved.Runtime.Target, cacert.RuntimeMountPath)
	}
	for _, key := range cacert.RuntimeEnvKeys() {
		if resolved.Runtime.Env[key] != cacert.RuntimeMountPath {
			t.Fatalf("env %s = %q, want %q", key, resolved.Runtime.Env[key], cacert.RuntimeMountPath)
		}
	}
	if resolved.ResolvedCACert() == nil {
		t.Fatal("expected resolved CA cert payload")
	}
	if resolved.ResolvedPath != certPath {
		t.Fatalf("resolved path = %q, want %q", resolved.ResolvedPath, certPath)
	}
	if resolved.SHA256 == "" {
		t.Fatal("expected SHA256 to be populated")
	}
}

func writeCert(t *testing.T, path string) {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "koda-trust-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	certBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certBytes})
	if err := os.WriteFile(path, certPEM, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}
