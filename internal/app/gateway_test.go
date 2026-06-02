package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kong/koda/internal/config"
)

func TestInferEditionFromVersionSpec(t *testing.T) {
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
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := InferEditionFromVersionSpec(test.spec); got != test.edition {
				t.Fatalf("expected %q for %q, got %q", test.edition, test.spec, got)
			}
		})
	}
}

func TestValidateGatewayLicenseContentAcceptsLicenseObject(t *testing.T) {
	err := ValidateGatewayLicenseContent(`{"license":{"payload":"test"}}`)
	if err != nil {
		t.Fatalf("ValidateGatewayLicenseContent: %v", err)
	}
}

func TestValidateGatewayLicenseContentRejectsInvalidJSON(t *testing.T) {
	err := ValidateGatewayLicenseContent(`{"license":`)
	if err == nil {
		t.Fatal("expected invalid JSON to fail")
	}
}

func TestValidateGatewayLicenseContentRejectsMissingLicenseField(t *testing.T) {
	err := ValidateGatewayLicenseContent(`{"payload":"test"}`)
	if err == nil {
		t.Fatal("expected missing license field to fail")
	}
}

func TestInspectGatewayLicenseUsesLicensePath(t *testing.T) {
	licensePath := filepath.Join(t.TempDir(), "license.json")
	if err := os.WriteFile(licensePath, []byte(`{"license":{"payload":"test"}}`), 0644); err != nil {
		t.Fatal(err)
	}

	status, err := InspectGatewayLicense(&config.ProjectConfig{Gateway: config.GatewayConfig{LicensePath: licensePath}})
	if err != nil {
		t.Fatalf("InspectGatewayLicense: %v", err)
	}
	if !strings.Contains(status.Source, "gateway.license_path") {
		t.Fatalf("expected license_path source, got %q", status.Source)
	}
}

func TestInspectGatewayLicenseRejectsInvalidLicensePathContent(t *testing.T) {
	licensePath := filepath.Join(t.TempDir(), "license.json")
	if err := os.WriteFile(licensePath, []byte(`not-json`), 0644); err != nil {
		t.Fatal(err)
	}

	_, err := InspectGatewayLicense(&config.ProjectConfig{Gateway: config.GatewayConfig{LicensePath: licensePath}})
	if err == nil {
		t.Fatal("expected invalid license_path content to fail")
	}
}
