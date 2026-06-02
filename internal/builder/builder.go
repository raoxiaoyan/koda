// Package builder builds the koda test image (Kong + busted + dev toolchain).
//
// Spec assets (the /kong tree containing helpers, fixtures, bin/busted) are
// not part of the image — they are materialized into a host cache by
// internal/assets and bind-mounted into containers at runtime. This package
// is therefore concerned only with the Lua/Rust/build-tool layers atop a
// base Kong image.
package builder

import (
	"archive/tar"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/trust"
)

// dockerfile is embedded at compile time from Dockerfile.test so the build
// works regardless of the user's CWD and binary location.
//
//go:embed Dockerfile.test
var dockerfile []byte

// kongVersionLuaScript is run inside a Kong image by ResolveImageVersion to
// discover the effective version (used when the user supplies --kong-image).
const kongVersionLuaScript = `
local command = [[kong version]]
local version_output = io.popen(command):read()

local version_pattern = [[([%d%.%-]+[%d%.])]]
local parsed_version = version_output:match(version_pattern)

if not parsed_version then
	error("could not parse Kong version from output: " .. tostring(version_output))
end

io.stdout:write(parsed_version)
`

// TestImageTag returns the local image tag for the koda test image.
//
// Format: `koda-<buildSpec>-<edition>:<kongVersion>`
//
//	kong 3.9.0  (oss)        → koda-<buildSpec>-ce:3.9.0
//	kong 3.9.1.0 (enterprise)→ koda-<buildSpec>-ee:3.9.1.0
//	dev (oss)                → koda-<buildSpec>-ce:dev
//	dev-ee (enterprise)      → koda-<buildSpec>-ee:dev-ee
//
// kongVersion is used verbatim as the docker tag after light sanitisation —
// callers should pass the canonical version string returned by the version
// registry (e.g. `kv.Version`) rather than a raw base image tag, so that
// custom base images (`--kong-image my/kong:nightly`) still produce a
// deterministic koda tag tied to the resolved Kong version.
func TestImageTag(edition, kongVersion string) string {
	return fmt.Sprintf("koda-%s-%s:%s",
		buildinfo.BuildSpec,
		buildinfo.EditionTag(edition),
		sanitizeDockerTag(kongVersion),
	)
}

// ImagePrefix returns the repository prefix that identifies every image koda
// has ever built with the current BuildSpec (e.g. `koda-b1-`).
//
// Used by cache/list helpers to filter koda-managed images without depending
// on a specific edition or Kong version.
func ImagePrefix() string {
	return fmt.Sprintf("koda-%s-", buildinfo.BuildSpec)
}

// sanitizeDockerTag maps a koda version string onto a docker-valid tag.
//
// Docker tags must match `[A-Za-z0-9_.-]{1,128}`. The version strings koda
// passes here are already conservative (numeric dotted versions, plus the
// `dev` / `dev-ee` aliases), but defensive sanitisation keeps us safe if
// upstream version metadata ever introduces a `+` build suffix or similar.
func sanitizeDockerTag(value string) string {
	if value == "" {
		return "unknown"
	}
	out := make([]byte, 0, len(value))
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z',
			c >= 'A' && c <= 'Z',
			c >= '0' && c <= '9',
			c == '.', c == '-', c == '_':
			out = append(out, c)
		default:
			out = append(out, '-')
		}
	}
	tag := string(out)
	if len(tag) > 128 {
		tag = tag[:128]
	}
	return tag
}

// ImageExists returns true when imageRef is present in the local Docker daemon.
func ImageExists(ctx context.Context, cli *dockerclient.Client, imageRef string) bool {
	_, _, err := cli.ImageInspectWithRaw(ctx, imageRef)
	return err == nil
}

// EnsureTestImage builds the test image if it is not already cached locally.
// dockerfilePath: "" means use the embedded Dockerfile.
func EnsureTestImage(ctx context.Context, cli *dockerclient.Client, baseImage, testImage, dockerfilePath, customCACert string) error {
	trustResolution, err := trust.ResolveOptional(customCACert)
	if err != nil {
		return err
	}
	return EnsureTestImageWithTrust(ctx, cli, baseImage, testImage, dockerfilePath, trustResolution)
}

func EnsureTestImageWithTrust(ctx context.Context, cli *dockerclient.Client, baseImage, testImage, dockerfilePath string, trustResolution *trust.Resolution) error {
	return EnsureImageSpec(ctx, cli, NewImageSpec(baseImage, "", "", testImage, dockerfilePath, trustResolution))
}

func EnsureImageSpec(ctx context.Context, cli *dockerclient.Client, spec ImageSpec) error {
	if ImageExists(ctx, cli, spec.TestImage) {
		matches, err := imageMatchesTrustLabel(ctx, cli, spec.TestImage, spec.Trust)
		if err == nil && matches {
			log.Debugf("Test image %s found in local cache", spec.TestImage)
			return nil
		}
		if err != nil {
			log.Warnf("Could not inspect custom CA metadata for %s, rebuilding: %v", spec.TestImage, err)
		} else {
			log.Step("Rebuilding test image %s because the configured custom CA certificate changed", spec.TestImage)
		}
	} else {
		log.Step("Building test image %s (runs once, then cached)", spec.TestImage)
	}

	return buildImage(ctx, cli, spec, false)
}

// BuildTestImage forces a (re)build of the test image. Called by `koda build`.
func BuildTestImage(ctx context.Context, cli *dockerclient.Client, baseImage, testImage, dockerfilePath, customCACert string, noCache bool) error {
	trustResolution, err := trust.ResolveOptional(customCACert)
	if err != nil {
		return err
	}
	return BuildTestImageWithTrust(ctx, cli, baseImage, testImage, dockerfilePath, trustResolution, noCache)
}

func BuildTestImageWithTrust(ctx context.Context, cli *dockerclient.Client, baseImage, testImage, dockerfilePath string, trustResolution *trust.Resolution, noCache bool) error {
	return BuildImageSpec(ctx, cli, NewImageSpec(baseImage, "", "", testImage, dockerfilePath, trustResolution), noCache)
}

func BuildImageSpec(ctx context.Context, cli *dockerclient.Client, spec ImageSpec, noCache bool) error {
	return buildImage(ctx, cli, spec, noCache)
}

// ResolveImageVersion executes `kong version` inside the image and returns the
// reported Kong release. Used by `koda up` / `koda build` when the user
// supplies --kong-image so koda can pick the right per-version metadata.
func ResolveImageVersion(ctx context.Context, cli *dockerclient.Client, imageRef, license string) (string, error) {
	env := []string(nil)
	if strings.TrimSpace(license) != "" {
		env = append(env, "KONG_LICENSE_DATA="+strings.TrimSpace(license))
	}

	resp, err := cli.ContainerCreate(ctx, &container.Config{
		Image:      imageRef,
		Entrypoint: []string{"/usr/local/openresty/luajit/bin/luajit"},
		Cmd:        []string{"-e", kongVersionLuaScript},
		Env:        env,
	}, nil, nil, nil, "")
	if err != nil {
		return "", fmt.Errorf("creating version probe container for %s: %w", imageRef, err)
	}
	defer cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	if err := cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("starting version probe container for %s: %w", imageRef, err)
	}

	statusCh, errCh := cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		if err != nil {
			return "", fmt.Errorf("waiting for version probe container for %s: %w", imageRef, err)
		}
	case status := <-statusCh:
		if status.StatusCode != 0 {
			logs, logErr := containerLogs(ctx, cli, resp.ID)
			if logErr != nil {
				return "", fmt.Errorf("version probe for %s exited with code %d", imageRef, status.StatusCode)
			}
			return "", fmt.Errorf("version probe for %s exited with code %d: %s", imageRef, status.StatusCode, strings.TrimSpace(logs))
		}
	}

	logs, err := containerLogs(ctx, cli, resp.ID)
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(logs)
	if version == "" {
		return "", fmt.Errorf("image %s reported an empty Kong version", imageRef)
	}
	return version, nil
}

func containerLogs(ctx context.Context, cli *dockerclient.Client, containerID string) (string, error) {
	reader, err := cli.ContainerLogs(ctx, containerID, container.LogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return "", fmt.Errorf("reading logs from container %s: %w", containerID, err)
	}
	defer reader.Close()

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	if _, err := stdcopy.StdCopy(&stdout, &stderr, reader); err != nil {
		return "", fmt.Errorf("reading log stream from container %s: %w", containerID, err)
	}
	if stderr.Len() > 0 {
		return stdout.String() + stderr.String(), nil
	}
	return stdout.String(), nil
}

// ExportDockerfile writes a Dockerfile.test template to destPath with the
// baseImage pre-filled as the ARG default so the exported file is
// self-documenting.
//
// When templatePath exists, it is preferred over the embedded template. This
// keeps local development stable when running ./koda from the repo without
// rebuilding the binary first.
func ExportDockerfile(destPath, baseImage, templatePath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return err
	}

	contentBytes := dockerfile
	if templatePath != "" {
		if data, err := os.ReadFile(templatePath); err == nil {
			contentBytes = data
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("reading template Dockerfile %s: %w", templatePath, err)
		}
	}
	contentBytes = ensureCustomCACertDockerfile(contentBytes, "")

	content := strings.ReplaceAll(
		string(contentBytes),
		"ARG KONG_BASE_IMAGE\n",
		fmt.Sprintf("ARG KONG_BASE_IMAGE=%s\n", baseImage),
	)
	return os.WriteFile(destPath, []byte(content), 0644)
}

// buildImage is the shared build implementation used by EnsureTestImage and
// BuildTestImage.
func buildImage(ctx context.Context, cli *dockerclient.Client, spec ImageSpec, noCache bool) error {
	var dockerfileBytes []byte
	if spec.DockerfilePath != "" {
		data, err := os.ReadFile(spec.DockerfilePath)
		if err != nil {
			return fmt.Errorf("reading Dockerfile %s: %w", spec.DockerfilePath, err)
		}
		dockerfileBytes = data
		log.Debugf("Using Dockerfile: %s", spec.DockerfilePath)
	} else {
		dockerfileBytes = dockerfile
		log.Debugf("Using embedded Dockerfile.test")
	}
	baseUser := ""
	if !bytes.Contains(dockerfileBytes, []byte(cacert.BuildArgEnabled)) {
		var err error
		baseUser, err = imageDefaultUser(ctx, cli, spec.BaseImage)
		if err != nil {
			return fmt.Errorf("inspecting base image %s: %w", spec.BaseImage, err)
		}
	}
	dockerfileBytes = ensureCustomCACertDockerfile(dockerfileBytes, baseUser)

	buildCtx, err := buildContext(dockerfileBytes, spec.Trust)
	if err != nil {
		return fmt.Errorf("preparing build context: %w", err)
	}
	buildArgs := imageBuildArgs(spec.BaseImage, spec.Trust)
	labels := imageBuildLabels(spec.Trust)

	resp, err := cli.ImageBuild(ctx, buildCtx, types.ImageBuildOptions{
		Tags:       []string{spec.TestImage},
		Dockerfile: "Dockerfile",
		BuildArgs:  buildArgs,
		Labels:     labels,
		Remove:     true,
		NoCache:    noCache,
	})
	if err != nil {
		return fmt.Errorf("docker build: %w", err)
	}
	defer resp.Body.Close()

	if err := streamBuildOutput(resp.Body); err != nil {
		return fmt.Errorf("build failed: %w\n  To debug manually:\n    docker build --build-arg KONG_BASE_IMAGE=%s -t %s -f internal/builder/Dockerfile.test .",
			err, spec.BaseImage, spec.TestImage)
	}

	log.Success("Test image built", "image", spec.TestImage)
	return nil
}

// buildContext creates an in-memory tar archive containing Dockerfile for the
// Docker build API.
func buildContext(df []byte, buildTrust trust.BuildSpec) (io.Reader, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: "Dockerfile",
		Size: int64(len(df)),
		Mode: 0644,
	}); err != nil {
		return nil, err
	}
	if _, err := tw.Write(df); err != nil {
		return nil, err
	}

	contextPath := buildTrust.ContextPath
	if contextPath == "" {
		contextPath = cacert.BuildContextPath
	}
	certContent := buildTrust.Content
	if err := tw.WriteHeader(&tar.Header{
		Name: contextPath,
		Size: int64(len(certContent)),
		Mode: 0644,
	}); err != nil {
		return nil, err
	}
	if len(certContent) > 0 {
		if _, err := tw.Write(certContent); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return &buf, nil
}

func imageBuildArgs(baseImage string, buildTrust trust.BuildSpec) map[string]*string {
	args := map[string]*string{
		"KONG_BASE_IMAGE": &baseImage,
	}
	for key, value := range buildTrust.BuildArgs {
		valueCopy := value
		args[key] = &valueCopy
	}
	return args
}

func imageBuildLabels(buildTrust trust.BuildSpec) map[string]string {
	labels := make(map[string]string, len(buildTrust.Labels))
	for key, value := range buildTrust.Labels {
		labels[key] = value
	}
	if len(labels) == 0 {
		labels[cacert.ImageLabelSHA256] = ""
	}
	return labels
}

func imageMatchesTrustLabel(ctx context.Context, cli *dockerclient.Client, imageRef string, buildTrust trust.BuildSpec) (bool, error) {
	inspect, _, err := cli.ImageInspectWithRaw(ctx, imageRef)
	if err != nil {
		return false, err
	}
	if inspect.Config == nil {
		return imageMatchesTrustLabelMap(nil, buildTrust), nil
	}
	return imageMatchesTrustLabelMap(inspect.Config.Labels, buildTrust), nil
}

func imageMatchesTrustLabelMap(labels map[string]string, buildTrust trust.BuildSpec) bool {
	desiredSHA := buildTrust.Labels[cacert.ImageLabelSHA256]
	if labels == nil {
		return desiredSHA == ""
	}
	return labels[cacert.ImageLabelSHA256] == desiredSHA
}

func legacyEnsureCustomCACertDockerfile(df []byte) []byte {
	if bytes.Contains(df, []byte(cacert.BuildArgEnabled)) {
		return df
	}

	snippet := legacyCustomCACertDockerfileSnippet()
	lines := strings.SplitAfter(string(df), "\n")
	insertAfterFrom := -1
	offset := 0
	for _, line := range lines {
		trimmed := strings.ToUpper(strings.TrimSpace(line))
		if strings.HasPrefix(trimmed, "FROM ") && insertAfterFrom < 0 {
			insertAfterFrom = offset + len(line)
		}
		if trimmed == "USER ROOT" {
			return insertDockerfileSnippet(df, offset+len(line), snippet)
		}
		offset += len(line)
	}

	prefixed := append([]byte("USER root\n"), snippet...)
	if insertAfterFrom >= 0 {
		return insertDockerfileSnippet(df, insertAfterFrom, prefixed)
	}
	if len(df) > 0 && df[len(df)-1] != '\n' {
		df = append(df, '\n')
	}
	return append(df, prefixed...)
}

func insertDockerfileSnippet(df []byte, offset int, snippet []byte) []byte {
	out := make([]byte, 0, len(df)+len(snippet))
	out = append(out, df[:offset]...)
	out = append(out, snippet...)
	out = append(out, df[offset:]...)
	return out
}

func legacyCustomCACertDockerfileSnippet() []byte {
	return []byte(fmt.Sprintf("ARG %s=%s\nCOPY %s %s\nRUN set -eux \\\n+    && if [ \"${%s}\" = \"%s\" ]; then \\\n+           install_dir=/usr/local/share/ca-certificates; \\\n+           if grep -q -i -E 'rhel|centos|almalinux|rocky' /etc/os-release 2>/dev/null; then \\\n+               install_dir=/etc/pki/ca-trust/source/anchors; \\\n+           fi; \\\n+           install -D -m 0644 %s \"${install_dir}/%s\"; \\\n+           if command -v update-ca-certificates >/dev/null 2>&1; then \\\n+               update-ca-certificates; \\\n+           elif command -v update-ca-trust >/dev/null 2>&1; then \\\n+               update-ca-trust extract; \\\n+           else \\\n+               echo \"warning: no CA update command found\" >&2; \\\n+           fi; \\\n+       fi\n",
		cacert.BuildArgEnabled,
		cacert.DisabledBuildArgValue,
		cacert.BuildContextPath,
		cacert.BuildStagePath,
		cacert.BuildArgEnabled,
		cacert.EnabledBuildArgValue,
		cacert.BuildStagePath,
		cacert.FileName,
	))
}

func imageDefaultUser(ctx context.Context, cli *dockerclient.Client, imageRef string) (string, error) {
	inspect, _, err := cli.ImageInspectWithRaw(ctx, imageRef)
	if err != nil {
		return "", err
	}
	if inspect.Config == nil {
		return "", nil
	}
	return strings.TrimSpace(inspect.Config.User), nil
}

func ensureCustomCACertDockerfile(df []byte, baseUser string) []byte {
	if bytes.Contains(df, []byte(cacert.BuildArgEnabled)) {
		return df
	}

	snippet := customCACertDockerfileSnippet()
	lines := strings.SplitAfter(string(df), "\n")
	insertAfterFrom := -1
	firstUserOffset := -1
	offset := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		upper := strings.ToUpper(trimmed)
		if strings.HasPrefix(upper, "FROM ") && insertAfterFrom < 0 {
			insertAfterFrom = offset + len(line)
		}
		if strings.HasPrefix(upper, "USER ") {
			if firstUserOffset < 0 {
				firstUserOffset = offset
			}
			if userDirectiveRunsAsRoot(trimmed) {
				return insertDockerfileSnippet(df, offset+len(line), snippet)
			}
		}
		offset += len(line)
	}

	prefixed := append([]byte("USER root\n"), snippet...)
	if firstUserOffset >= 0 {
		return insertDockerfileSnippet(df, firstUserOffset, prefixed)
	}
	if restoreUserDirective(baseUser) != "" {
		prefixed = append(prefixed, []byte(restoreUserDirective(baseUser)+"\n")...)
	}
	if insertAfterFrom >= 0 {
		return insertDockerfileSnippet(df, insertAfterFrom, prefixed)
	}
	if len(df) > 0 && df[len(df)-1] != '\n' {
		df = append(df, '\n')
	}
	return append(df, prefixed...)
}

func userDirectiveRunsAsRoot(line string) bool {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return false
	}
	user, _, _ := strings.Cut(strings.Trim(fields[1], `"'`), ":")
	return user == "root" || user == "0"
}

func restoreUserDirective(baseUser string) string {
	trimmed := strings.TrimSpace(baseUser)
	if trimmed == "" {
		return ""
	}
	if userDirectiveRunsAsRoot("USER " + trimmed) {
		return ""
	}
	return "USER " + trimmed
}

func legacyCustomCACertDockerfileSnippetV2() []byte {
	return []byte(fmt.Sprintf("ARG %s=%s\nCOPY %s %s\nRUN set -eux \\\n+    && if [ \"${%s}\" = \"%s\" ]; then \\\n+           install_dir=/usr/local/share/ca-certificates; \\\n+           if grep -q -i -E 'rhel|centos|almalinux|rocky' /etc/os-release 2>/dev/null; then \\\n+               install_dir=/etc/pki/ca-trust/source/anchors; \\\n+           fi; \\\n+           install -D -m 0644 %s \"${install_dir}/%s\"; \\\n+           if command -v update-ca-certificates >/dev/null 2>&1; then \\\n+               update-ca-certificates; \\\n+           elif command -v update-ca-trust >/dev/null 2>&1; then \\\n+               update-ca-trust extract; \\\n+           else \\\n+               echo \"warning: no CA update command found\" >&2; \\\n+           fi; \\\n+       fi\n",
		cacert.BuildArgEnabled,
		cacert.DisabledBuildArgValue,
		cacert.BuildContextPath,
		cacert.BuildStagePath,
		cacert.BuildArgEnabled,
		cacert.EnabledBuildArgValue,
		cacert.BuildStagePath,
		cacert.FileName,
	))
}

func customCACertDockerfileSnippet() []byte {
	lines := []string{
		fmt.Sprintf("ARG %s=%s", cacert.BuildArgEnabled, cacert.DisabledBuildArgValue),
		fmt.Sprintf("COPY %s %s", cacert.BuildContextPath, cacert.BuildStagePath),
		"RUN set -eux \\",
		fmt.Sprintf("    && if [ \"${%s}\" = \"%s\" ]; then \\", cacert.BuildArgEnabled, cacert.EnabledBuildArgValue),
		"           install_dir=/usr/local/share/ca-certificates; \\",
		"           if grep -q -i -E 'rhel|centos|almalinux|rocky' /etc/os-release 2>/dev/null; then \\",
		"               install_dir=/etc/pki/ca-trust/source/anchors; \\",
		"           fi; \\",
		fmt.Sprintf("           install -D -m 0644 %s \"${install_dir}/%s\"; \\", cacert.BuildStagePath, cacert.FileName),
		"           if command -v update-ca-certificates >/dev/null 2>&1; then \\",
		"               update-ca-certificates; \\",
		"           elif command -v update-ca-trust >/dev/null 2>&1; then \\",
		"               update-ca-trust extract; \\",
		"           else \\",
		"               echo \"warning: no CA update command found\" >&2; \\",
		"           fi; \\",
		"       fi",
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// streamBuildOutput parses Docker's JSON build stream, returning the first
// "error" payload as a Go error while surfacing visible progress to stderr.
func streamBuildOutput(body io.Reader) error {
	return streamBuildOutputWithProgress(body, os.Stderr, 15*time.Second)
}

type buildStreamMessage struct {
	Stream   string `json:"stream"`
	Error    string `json:"error"`
	Status   string `json:"status"`
	ID       string `json:"id"`
	Progress string `json:"progress"`
}

func streamBuildOutputWithProgress(body io.Reader, out io.Writer, heartbeatInterval time.Duration) error {
	dec := json.NewDecoder(body)
	messages := make(chan buildStreamMessage)
	decodeErr := make(chan error, 1)
	go func() {
		defer close(messages)
		for {
			var msg buildStreamMessage
			if err := dec.Decode(&msg); err == io.EOF {
				decodeErr <- nil
				return
			} else if err != nil {
				decodeErr <- fmt.Errorf("decoding build stream: %w", err)
				return
			}
			messages <- msg
		}
	}()

	start := time.Now()
	lastUpdate := start
	currentPhase := "starting docker build"
	statusLines := make(map[string]string)

	var ticker *time.Ticker
	var tickerC <-chan time.Time
	if heartbeatInterval > 0 {
		ticker = time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		tickerC = ticker.C
	}

	for {
		select {
		case msg, ok := <-messages:
			if !ok {
				return <-decodeErr
			}
			lastUpdate = time.Now()
			if msg.Error != "" {
				return fmt.Errorf("%s", msg.Error)
			}
			for _, line := range visibleBuildLines(msg, statusLines) {
				currentPhase = line
				fmt.Fprintf(out, "  %s\n", line)
			}
		case <-tickerC:
			if time.Since(lastUpdate) < heartbeatInterval {
				continue
			}
			fmt.Fprintf(out, "  still building: %s (elapsed %s)\n", currentPhase, formatBuildElapsed(time.Since(start)))
			lastUpdate = time.Now()
		}
	}
}

func visibleBuildLines(msg buildStreamMessage, statusLines map[string]string) []string {
	var lines []string
	if msg.Stream != "" {
		for _, raw := range strings.Split(msg.Stream, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" {
				continue
			}
			lines = append(lines, line)
		}
	}
	if msg.Status != "" {
		line := strings.TrimSpace(msg.Status)
		if msg.ID != "" {
			line = msg.ID + " " + line
		}
		if strings.TrimSpace(msg.Progress) != "" {
			line += " " + strings.TrimSpace(msg.Progress)
		}
		key := msg.ID
		if key == "" {
			key = "_"
		}
		if statusLines[key] != line {
			statusLines[key] = line
			lines = append(lines, line)
		}
	}
	return lines
}

func formatBuildElapsed(elapsed time.Duration) string {
	if elapsed < time.Second {
		return elapsed.Round(100 * time.Millisecond).String()
	}
	return elapsed.Round(time.Second).String()
}
