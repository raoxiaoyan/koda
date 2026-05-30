package cacert

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	EnvVar                = "KODA_CUSTOM_CA_CERT"
	FileName              = "koda-custom-ca.crt"
	RuntimeMountPath      = "/etc/ssl/certs/" + FileName
	BuildContextPath      = FileName
	BuildStagePath        = "/tmp/" + FileName
	BuildArgEnabled       = "KODA_CUSTOM_CA_CERT_ENABLED"
	BuildArgSHA256        = "KODA_CUSTOM_CA_CERT_SHA256"
	ImageLabelSHA256      = "io.koda.custom-ca-cert-sha256"
	DisabledBuildArgValue = "0"
	EnabledBuildArgValue  = "1"
)

var runtimeEnvKeys = []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "NODE_EXTRA_CA_CERTS"}

type Resolved struct {
	HostPath string
	SHA256   string
	Content  []byte
}

func ResolveOptional(path string) (*Resolved, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, nil
	}

	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("resolving custom CA certificate path %q: %w", path, err)
	}

	content, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("reading custom CA certificate %s: %w", absPath, err)
	}
	if err := ValidatePEM(content); err != nil {
		return nil, fmt.Errorf("validating custom CA certificate %s: %w", absPath, err)
	}

	sum := sha256.Sum256(content)
	return &Resolved{
		HostPath: absPath,
		SHA256:   hex.EncodeToString(sum[:]),
		Content:  content,
	}, nil
}

func ValidatePEM(content []byte) error {
	remaining := bytes.TrimSpace(content)
	if len(remaining) == 0 {
		return fmt.Errorf("certificate file is empty")
	}

	foundCertificate := false
	for len(remaining) > 0 {
		block, rest := pem.Decode(remaining)
		if block == nil {
			return fmt.Errorf("invalid PEM data")
		}
		if block.Type != "CERTIFICATE" {
			return fmt.Errorf("unexpected PEM block type %q", block.Type)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fmt.Errorf("parsing certificate: %w", err)
		}
		foundCertificate = true
		remaining = bytes.TrimSpace(rest)
	}

	if !foundCertificate {
		return fmt.Errorf("no PEM certificates found")
	}
	return nil
}

func ApplyRuntimeEnv(env map[string]string) {
	for _, key := range runtimeEnvKeys {
		env[key] = RuntimeMountPath
	}
}

func RuntimeEnvKeys() []string {
	out := make([]string, len(runtimeEnvKeys))
	copy(out, runtimeEnvKeys)
	return out
}
