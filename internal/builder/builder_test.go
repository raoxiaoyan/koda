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
