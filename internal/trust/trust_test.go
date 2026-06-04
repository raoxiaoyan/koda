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

// ── Resolve ───────────────────────────────────────────────────────────────────

func TestResolveEmptyPathReturnsDisabled(t *testing.T) {
	tr, err := Resolve("")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if tr.Enabled {
		t.Fatal("expected Enabled=false for empty path")
	}
	if tr.ResolvedPath != "" || tr.Digest != "" {
		t.Fatal("expected empty ResolvedPath and Digest")
	}
	if tr.Build.BuildArgs[cacert.BuildArgEnabled] != cacert.DisabledBuildArgValue {
		t.Fatalf("expected disabled build arg, got %q", tr.Build.BuildArgs[cacert.BuildArgEnabled])
	}
}

func TestResolveValidCertReturnsEnabled(t *testing.T) {
	certPath := writeTempCert(t)
	tr, err := Resolve(certPath)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !tr.Enabled {
		t.Fatal("expected Enabled=true")
	}
	if tr.Digest == "" {
		t.Fatal("expected non-empty Digest")
	}
}

func TestResolveBuildArgsSHA256MatchesDigest(t *testing.T) {
	tr, err := Resolve(writeTempCert(t))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if tr.Build.BuildArgs[cacert.BuildArgEnabled] != cacert.EnabledBuildArgValue {
		t.Fatalf("expected enabled build arg, got %q", tr.Build.BuildArgs[cacert.BuildArgEnabled])
	}
	if tr.Build.BuildArgs[cacert.BuildArgSHA256] != tr.Digest {
		t.Fatal("BuildArgs SHA256 must match Digest")
	}
	if tr.Build.Labels[cacert.ImageLabelSHA256] != tr.Digest {
		t.Fatal("Labels SHA256 must match Digest")
	}
	if len(tr.Build.Content) == 0 {
		t.Fatal("expected non-empty Build.Content")
	}
}

func TestResolveRuntimeSpecEnabled(t *testing.T) {
	tr, err := Resolve(writeTempCert(t))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !tr.Run.Enabled {
		t.Fatal("expected Run.Enabled=true")
	}
	if tr.Run.MountPath != cacert.RuntimeMountPath {
		t.Fatalf("MountPath = %q, want %q", tr.Run.MountPath, cacert.RuntimeMountPath)
	}
}

func TestResolveRuntimeEnvSetsAllSSLVars(t *testing.T) {
	tr, err := Resolve(writeTempCert(t))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	for _, key := range cacert.RuntimeEnvKeys() {
		if got := tr.Run.Env[key]; got != cacert.RuntimeMountPath {
			t.Fatalf("env[%s] = %q, want %q", key, got, cacert.RuntimeMountPath)
		}
	}
}

func TestResolveMissingFileReturnsError(t *testing.T) {
	_, err := Resolve(filepath.Join(t.TempDir(), "missing.pem"))
	if err == nil {
		t.Fatal("expected error for missing cert file")
	}
}

func TestResolveInvalidPEMReturnsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(path, []byte("not-a-cert"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := Resolve(path)
	if err == nil {
		t.Fatal("expected error for invalid PEM")
	}
}

// ── helpers ───────────────────────────────────────────────────────────────────

func writeTempCert(t *testing.T) string {
	t.Helper()
	content := generateTestCertificate(t)
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, content, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

func generateTestCertificate(t *testing.T) []byte {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "koda-trust-test-ca"},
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
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certBytes})
}
