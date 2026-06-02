package builder

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/trust"
)

func TestTestImageTagOSS(t *testing.T) {
	got := TestImageTag("oss", "3.7.1")
	want := "koda-" + buildinfo.BuildSpec + "-ce:3.7.1"
	if got != want {
		t.Errorf("TestImageTag(oss, 3.7.1) = %q, want %q", got, want)
	}
}

func TestTestImageTagEnterprise(t *testing.T) {
	got := TestImageTag("enterprise", "3.7.1.0")
	want := "koda-" + buildinfo.BuildSpec + "-ee:3.7.1.0"
	if got != want {
		t.Errorf("TestImageTag(enterprise, 3.7.1.0) = %q, want %q", got, want)
	}
}

func TestTestImageTagDevAlias(t *testing.T) {
	got := TestImageTag("enterprise", "dev-ee")
	want := "koda-" + buildinfo.BuildSpec + "-ee:dev-ee"
	if got != want {
		t.Errorf("TestImageTag(enterprise, dev-ee) = %q, want %q", got, want)
	}
}

func TestTestImageTagSanitisesInvalidTagChars(t *testing.T) {
	got := TestImageTag("oss", "3.9.0+nightly/bad")
	want := "koda-" + buildinfo.BuildSpec + "-ce:3.9.0-nightly-bad"
	if got != want {
		t.Errorf("TestImageTag with invalid chars = %q, want %q", got, want)
	}
}

func TestTestImageTagEmptyVersionFallsBackToUnknown(t *testing.T) {
	got := TestImageTag("oss", "")
	want := "koda-" + buildinfo.BuildSpec + "-ce:unknown"
	if got != want {
		t.Errorf("TestImageTag(oss, \"\") = %q, want %q", got, want)
	}
}

func TestImagePrefixMatchesEveryEdition(t *testing.T) {
	prefix := ImagePrefix()
	for _, edition := range []string{"oss", "enterprise"} {
		img := TestImageTag(edition, "3.9.0")
		if !strings.HasPrefix(img, prefix) {
			t.Errorf("image %q does not start with prefix %q", img, prefix)
		}
	}
}

func TestStreamBuildOutputShowsVisibleProgress(t *testing.T) {
	body := strings.NewReader(strings.Join([]string{
		`{"stream":"Step 1/2 : FROM kong\\n"}`,
		`{"status":"Downloading","id":"layer-1","progress":"[====>  ] 10MB/20MB"}`,
		`{"stream":" ---> using cache\\n"}`,
	}, "\n"))

	var out bytes.Buffer
	if err := streamBuildOutputWithProgress(body, &out, time.Hour); err != nil {
		t.Fatalf("streamBuildOutputWithProgress: %v", err)
	}

	got := out.String()
	for _, want := range []string{
		"Step 1/2 : FROM kong",
		"layer-1 Downloading [====>  ] 10MB/20MB",
		"---> using cache",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected output to contain %q, got %q", want, got)
		}
	}
}

func TestStreamBuildOutputReturnsDockerError(t *testing.T) {
	body := strings.NewReader(`{"error":"build failed"}`)
	var out bytes.Buffer
	err := streamBuildOutputWithProgress(body, &out, time.Hour)
	if err == nil || err.Error() != "build failed" {
		t.Fatalf("expected build failed error, got %v", err)
	}
}

func TestStreamBuildOutputEmitsHeartbeatWhileSilent(t *testing.T) {
	reader, writer := io.Pipe()
	var out bytes.Buffer
	done := make(chan error, 1)

	go func() {
		done <- streamBuildOutputWithProgress(reader, &out, 10*time.Millisecond)
	}()

	if _, err := fmt.Fprintln(writer, `{"stream":"Step 1/1 : RUN make install\n"}`); err != nil {
		t.Fatalf("writing build stream: %v", err)
	}
	time.Sleep(35 * time.Millisecond)
	if err := writer.Close(); err != nil {
		t.Fatalf("closing build stream: %v", err)
	}

	if err := <-done; err != nil {
		t.Fatalf("streamBuildOutputWithProgress: %v", err)
	}

	if !strings.Contains(out.String(), "still building: Step 1/1 : RUN make install") {
		t.Fatalf("expected heartbeat in output, got %q", out.String())
	}
}

func TestBuildContextIncludesCustomCACert(t *testing.T) {
	buildTrust := trust.BuildSpec{ContextPath: cacert.BuildContextPath, Content: []byte("test-cert")}

	ctx, err := buildContext([]byte("FROM kong\n"), buildTrust)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}

	entries := readTarEntries(t, ctx)
	if string(entries["Dockerfile"]) != "FROM kong\n" {
		t.Fatalf("Dockerfile content mismatch: %q", string(entries["Dockerfile"]))
	}
	if string(entries[cacert.BuildContextPath]) != "test-cert" {
		t.Fatalf("custom CA content mismatch: %q", string(entries[cacert.BuildContextPath]))
	}
}

func TestBuildContextIncludesEmptyCustomCACertPlaceholder(t *testing.T) {
	ctx, err := buildContext([]byte("FROM kong\n"), trust.BuildSpec{ContextPath: cacert.BuildContextPath})
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}

	entries := readTarEntries(t, ctx)
	content, ok := entries[cacert.BuildContextPath]
	if !ok {
		t.Fatalf("expected %s entry in build context", cacert.BuildContextPath)
	}
	if len(content) != 0 {
		t.Fatalf("expected empty custom CA placeholder, got %q", string(content))
	}
}

func TestEnsureCustomCACertDockerfileInjectsBeforeNetworkSteps(t *testing.T) {
	input := []byte("FROM kong\nUSER root\nRUN apk add curl\nUSER kong\n")
	output := string(ensureCustomCACertDockerfile(input, "kong"))

	if !strings.Contains(output, cacert.BuildArgEnabled) {
		t.Fatalf("expected injected Dockerfile to contain %s", cacert.BuildArgEnabled)
	}
	if strings.Index(output, cacert.BuildArgEnabled) > strings.Index(output, "RUN apk add curl") {
		t.Fatalf("expected custom CA install snippet before networked RUN step\n%s", output)
	}
	if strings.Contains(output, "\n+") {
		t.Fatalf("expected injected Dockerfile snippet to omit patch markers\n%s", output)
	}
}

func TestEnsureCustomCACertDockerfilePreservesExplicitUserDirective(t *testing.T) {
	input := []byte("FROM kong\nARG FOO=bar\nUSER kong\nRUN whoami\n")
	output := string(ensureCustomCACertDockerfile(input, "kong"))

	if !strings.Contains(output, "USER root\nARG "+cacert.BuildArgEnabled) {
		t.Fatalf("expected injected snippet to switch to root before the explicit user\n%s", output)
	}
	if !strings.Contains(output, "USER kong\nRUN whoami") {
		t.Fatalf("expected existing user directive to remain in place\n%s", output)
	}
	if strings.Count(output, "USER kong\n") != 1 {
		t.Fatalf("expected to preserve exactly one explicit user restore\n%s", output)
	}
}

func TestEnsureCustomCACertDockerfileRestoresBaseImageUserWhenUnset(t *testing.T) {
	input := []byte("FROM kong\nRUN whoami\n")
	output := string(ensureCustomCACertDockerfile(input, "kong"))

	if !strings.Contains(output, "USER root\nARG "+cacert.BuildArgEnabled) {
		t.Fatalf("expected injected snippet to switch to root\n%s", output)
	}
	if !strings.Contains(output, "USER kong\nRUN whoami") {
		t.Fatalf("expected injected snippet to restore the base image user before the original RUN\n%s", output)
	}
}

func TestImageMatchesCustomCACertLabel(t *testing.T) {
	buildTrust := trust.BuildSpec{Labels: map[string]string{cacert.ImageLabelSHA256: "abc123"}}
	if !imageMatchesTrustLabelMap(map[string]string{cacert.ImageLabelSHA256: "abc123"}, buildTrust) {
		t.Fatal("expected matching custom CA label to be accepted")
	}
	if imageMatchesTrustLabelMap(map[string]string{cacert.ImageLabelSHA256: "other"}, buildTrust) {
		t.Fatal("expected mismatched custom CA label to be rejected")
	}
	if !imageMatchesTrustLabelMap(nil, trust.BuildSpec{Labels: map[string]string{cacert.ImageLabelSHA256: ""}}) {
		t.Fatal("expected nil labels to match when no custom CA is configured")
	}
}

func TestNewImageSpecCopiesBuildTrustFromResolution(t *testing.T) {
	resolved, err := trust.ResolveOptional("")
	if err != nil {
		t.Fatalf("ResolveOptional: %v", err)
	}
	spec := NewImageSpec("kong:3.9", "3.9.0", "oss", "koda:test", "Dockerfile.test", resolved)
	if spec.Trust.BuildArgs[cacert.BuildArgEnabled] != cacert.DisabledBuildArgValue {
		t.Fatalf("BuildArgEnabled = %q, want %q", spec.Trust.BuildArgs[cacert.BuildArgEnabled], cacert.DisabledBuildArgValue)
	}
}

func readTarEntries(t *testing.T, reader io.Reader) map[string][]byte {
	t.Helper()

	entries := map[string][]byte{}
	tr := tar.NewReader(reader)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return entries
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("ReadAll(%s): %v", hdr.Name, err)
		}
		entries[hdr.Name] = content
	}
}
