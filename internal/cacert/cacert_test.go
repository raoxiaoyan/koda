package cacert

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestResolveOptionalReturnsNilForEmptyValue(t *testing.T) {
	resolved, err := ResolveOptional("")
	if err != nil {
		t.Fatalf("ResolveOptional: %v", err)
	}
	if resolved != nil {
		t.Fatalf("ResolveOptional returned %+v, want nil", resolved)
	}
}

func TestResolveOptionalNormalizesPathAndComputesDigest(t *testing.T) {
	tmpDir := t.TempDir()
	certPath := filepath.Join(tmpDir, "ca.pem")
	content := generateTestCertificate(t)
	if err := os.WriteFile(certPath, content, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	resolved, err := ResolveOptional(certPath)
	if err != nil {
		t.Fatalf("ResolveOptional: %v", err)
	}

	absPath, err := filepath.Abs(certPath)
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if resolved.HostPath != absPath {
		t.Fatalf("HostPath = %q, want %q", resolved.HostPath, absPath)
	}

	sum := sha256.Sum256(content)
	wantDigest := hex.EncodeToString(sum[:])
	if resolved.SHA256 != wantDigest {
		t.Fatalf("SHA256 = %q, want %q", resolved.SHA256, wantDigest)
	}
	if string(resolved.Content) != string(content) {
		t.Fatalf("Content mismatch")
	}
}

func TestResolveOptionalRejectsMissingFile(t *testing.T) {
	_, err := ResolveOptional(filepath.Join(t.TempDir(), "missing.pem"))
	if err == nil {
		t.Fatal("ResolveOptional should fail for a missing file")
	}
}

func TestValidatePEMRejectsInvalidData(t *testing.T) {
	err := ValidatePEM([]byte("not a certificate"))
	if err == nil {
		t.Fatal("ValidatePEM should reject invalid data")
	}
}

func TestValidatePEMAcceptsCertificateChain(t *testing.T) {
	cert := generateTestCertificate(t)
	content := append([]byte{}, cert...)
	content = append(content, cert...)

	if err := ValidatePEM(content); err != nil {
		t.Fatalf("ValidatePEM: %v", err)
	}
}

func TestApplyRuntimeEnvSetsAllExpectedVariables(t *testing.T) {
	env := map[string]string{}
	ApplyRuntimeEnv(env)

	for _, key := range RuntimeEnvKeys() {
		if got := env[key]; got != RuntimeMountPath {
			t.Fatalf("%s = %q, want %q", key, got, RuntimeMountPath)
		}
	}
}

func generateTestCertificate(t *testing.T) []byte {
	t.Helper()

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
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
		t.Fatalf("CreateCertificate: %v", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certBytes})
}
