package builder

import (
	"errors"
	"fmt"
	"testing"
)

func TestPongoRetryHintForMissingTestAssets(t *testing.T) {
	version := "test-version"
	testAssetsImage := TestAssetsImageTag(version)
	err := fmt.Errorf("failed to resolve reference \"docker.io/%s\": failed to do request: Head \"https://registry-1.docker.io/v2/kong/kong-test-assets/manifests/%s\": EOF", testAssetsImage, version)

	hint := pongoRetryHint(err, testAssetsImage)
	want := fmt.Sprintf("try `koda build --pongo --kong-version %s` to build the local %s image, then retry", version, testAssetsImage)
	if hint != want {
		t.Fatalf("unexpected hint\nwant: %q\n got: %q", want, hint)
	}
}

func TestPongoRetryHintIgnoresUnrelatedErrors(t *testing.T) {
	err := errors.New("build context canceled")
	testAssetsImage := TestAssetsImageTag("test-version")

	hint := pongoRetryHint(err, testAssetsImage)
	if hint != "" {
		t.Fatalf("expected no hint, got %q", hint)
	}
}

func TestDevelopmentImageTagsIncludeRevision(t *testing.T) {
	revision := "ABCDEF1234567890"
	testImage := TestImageTagWithVariant("kong/kong:master-ubuntu", revision)
	if testImage != "koda/kong:master-ubuntu-abcdef1234567890-test" {
		t.Fatalf("unexpected development test image tag: %q", testImage)
	}

	testAssetsImage := DevelopmentTestAssetsImageTag("dev", revision)
	if testAssetsImage != "kong/kong-test-assets:dev-abcdef1234567890" {
		t.Fatalf("unexpected development test-assets tag: %q", testAssetsImage)
	}
}
