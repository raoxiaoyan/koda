package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ── inferEditionFromVersion ──────────────────────────────────────────────────

func TestInferEditionFromVersion(t *testing.T) {
	tests := []struct {
		name    string
		spec    string
		edition string
	}{
		{name: "three-part exact is oss", spec: "3.9.0", edition: "oss"},
		{name: "three-part wildcard is oss", spec: "3.9.x", edition: "oss"},
		{name: "four-part exact is enterprise", spec: "3.9.1.2", edition: "enterprise"},
		{name: "four-part wildcard is enterprise", spec: "3.9.1.x", edition: "enterprise"},
		{name: "dev is oss", spec: "dev", edition: "oss"},
		{name: "dev-ee is enterprise", spec: "dev-ee", edition: "enterprise"},
		{name: "latest defaults to oss", spec: "latest", edition: "oss"},
		{name: "empty defaults to oss", spec: "", edition: "oss"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := inferEditionFromVersion(tc.spec); got != tc.edition {
				t.Fatalf("inferEditionFromVersion(%q) = %q, want %q", tc.spec, got, tc.edition)
			}
		})
	}
}

// ── validateLicense ──────────────────────────────────────────────────────────

func TestValidateLicenseAcceptsLicenseObject(t *testing.T) {
	if err := validateLicense(`{"license":{"payload":"test"}}`); err != nil {
		t.Fatalf("validateLicense: %v", err)
	}
}

func TestValidateLicenseRejectsInvalidJSON(t *testing.T) {
	if err := validateLicense(`{"license":`); err == nil {
		t.Fatal("expected invalid JSON to fail")
	}
}

func TestValidateLicenseRejectsMissingLicenseField(t *testing.T) {
	if err := validateLicense(`{"payload":"test"}`); err == nil {
		t.Fatal("expected missing license field to fail")
	}
}

func TestValidateLicenseRejectsEmpty(t *testing.T) {
	if err := validateLicense(""); err == nil {
		t.Fatal("expected empty license to fail")
	}
}

// ── InspectLicense ───────────────────────────────────────────────────────────

func TestInspectLicenseUsesLicensePath(t *testing.T) {
	licensePath := filepath.Join(t.TempDir(), "license.json")
	if err := os.WriteFile(licensePath, []byte(`{"license":{"payload":"test"}}`), 0644); err != nil {
		t.Fatal(err)
	}

	rc := ResolvedConfig{Gateway: GatewayInput{LicensePath: licensePath}}
	status, err := InspectLicense(rc)
	if err != nil {
		t.Fatalf("InspectLicense: %v", err)
	}
	if !strings.Contains(status.Source, "gateway.license_path") {
		t.Fatalf("expected license_path source, got %q", status.Source)
	}
	if status.Bytes == 0 {
		t.Fatal("expected non-zero Bytes")
	}
}

func TestInspectLicenseRejectsInvalidLicensePathContent(t *testing.T) {
	licensePath := filepath.Join(t.TempDir(), "license.json")
	if err := os.WriteFile(licensePath, []byte(`not-json`), 0644); err != nil {
		t.Fatal(err)
	}

	rc := ResolvedConfig{Gateway: GatewayInput{LicensePath: licensePath}}
	_, err := InspectLicense(rc)
	if err == nil {
		t.Fatal("expected invalid license_path content to fail")
	}
}

func TestInspectLicenseUsesInlineLicenseData(t *testing.T) {
	rc := ResolvedConfig{Gateway: GatewayInput{LicenseData: `{"license":{"payload":"inline"}}`}}
	status, err := InspectLicense(rc)
	if err != nil {
		t.Fatalf("InspectLicense: %v", err)
	}
	if !strings.Contains(status.Source, "license_data") {
		t.Fatalf("expected license_data source, got %q", status.Source)
	}
}

func TestInspectLicenseReturnsEmptyWhenNotConfigured(t *testing.T) {
	status, err := InspectLicense(ResolvedConfig{})
	if err != nil {
		t.Fatalf("InspectLicense: %v", err)
	}
	if status.Source != "" {
		t.Fatalf("expected empty source, got %q", status.Source)
	}
}
