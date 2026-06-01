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
	resolvedCACert, err := cacert.ResolveOptional(customCACert)
	if err != nil {
		return err
	}

	if ImageExists(ctx, cli, testImage) {
		matches, err := imageMatchesCustomCACert(ctx, cli, testImage, resolvedCACert)
		if err == nil && matches {
			log.Debugf("Test image %s found in local cache", testImage)
			return nil
		}
		if err != nil {
			log.Warnf("Could not inspect custom CA metadata for %s, rebuilding: %v", testImage, err)
		} else {
			log.Step("Rebuilding test image %s because the configured custom CA certificate changed", testImage)
		}
	} else {
		log.Step("Building test image %s (runs once, then cached)", testImage)
	}

	return buildImage(ctx, cli, baseImage, testImage, dockerfilePath, resolvedCACert, false)
}

// BuildTestImage forces a (re)build of the test image. Called by `koda build`.
func BuildTestImage(ctx context.Context, cli *dockerclient.Client, baseImage, testImage, dockerfilePath, customCACert string, noCache bool) error {
	resolvedCACert, err := cacert.ResolveOptional(customCACert)
	if err != nil {
		return err
	}
	return buildImage(ctx, cli, baseImage, testImage, dockerfilePath, resolvedCACert, noCache)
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
	// Export a clean template: the custom CA certificate steps are woven in by
	// buildImage at build time only when a CA is configured, so the exported
	// Dockerfile stays portable (buildable by a plain docker build).
	content := strings.ReplaceAll(
		string(contentBytes),
		"ARG KONG_BASE_IMAGE\n",
		fmt.Sprintf("ARG KONG_BASE_IMAGE=%s\n", baseImage),
	)
	return os.WriteFile(destPath, []byte(content), 0644)
}

// buildImage is the shared build implementation used by EnsureTestImage and
// BuildTestImage.
func buildImage(ctx context.Context, cli *dockerclient.Client, baseImage, testImage, dockerfilePath string, customCACert *cacert.Resolved, noCache bool) error {
	var dockerfileBytes []byte
	if dockerfilePath != "" {
		data, err := os.ReadFile(dockerfilePath)
		if err != nil {
			return fmt.Errorf("reading Dockerfile %s: %w", dockerfilePath, err)
		}
		dockerfileBytes = data
		log.Debugf("Using Dockerfile: %s", dockerfilePath)
	} else {
		dockerfileBytes = dockerfile
		log.Debugf("Using embedded Dockerfile.test")
	}
	// Only weave in the custom CA certificate steps when a CA is configured.
	// Without one the Dockerfile (and build context) stays free of any
	// koda-custom-ca.crt reference, keeping it buildable by a plain docker build.
	if customCACert != nil {
		baseUser := ""
		if !bytes.Contains(dockerfileBytes, []byte(cacert.BuildArgEnabled)) {
			var err error
			baseUser, err = imageDefaultUser(ctx, cli, baseImage)
			if err != nil {
				return fmt.Errorf("inspecting base image %s: %w", baseImage, err)
			}
		}
		dockerfileBytes = ensureCustomCACertDockerfile(dockerfileBytes, baseUser)
	} else {
		// Old exported Dockerfiles may still carry an unconditional
		// COPY koda-custom-ca.crt step. Drop that legacy snippet when no custom
		// CA is configured so builds never depend on a missing cert file.
		dockerfileBytes = stripCustomCACertDockerfileSnippet(dockerfileBytes)
	}

	buildCtx, err := buildContext(dockerfileBytes, customCACert)
	if err != nil {
		return fmt.Errorf("preparing build context: %w", err)
	}
	buildArgs := imageBuildArgs(baseImage, customCACert)
	labels := imageBuildLabels(customCACert)

	resp, err := cli.ImageBuild(ctx, buildCtx, types.ImageBuildOptions{
		Tags:       []string{testImage},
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
			err, baseImage, testImage)
	}

	log.Success("Test image built", "image", testImage)
	return nil
}

// buildContext creates an in-memory tar archive containing Dockerfile for the
// Docker build API.
func buildContext(df []byte, customCACert *cacert.Resolved) (io.Reader, error) {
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

	// Include the cert file when a CA is configured, or when the Dockerfile
	// itself references it (e.g. a Dockerfile exported by an older koda that
	// still carries the COPY line) — otherwise that COPY would fail. With no
	// configured cert the file is an empty placeholder gated by the build ARG.
	if customCACert != nil || bytes.Contains(df, []byte(cacert.BuildContextPath)) {
		var certContent []byte
		if customCACert != nil {
			certContent = customCACert.Content
		}
		if err := tw.WriteHeader(&tar.Header{
			Name: cacert.BuildContextPath,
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
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return &buf, nil
}

func imageBuildArgs(baseImage string, customCACert *cacert.Resolved) map[string]*string {
	args := map[string]*string{"KONG_BASE_IMAGE": &baseImage}
	// The CA build args are only meaningful when the CA steps are injected;
	// without a configured cert the Dockerfile declares no such ARG.
	if customCACert != nil {
		enabled := cacert.EnabledBuildArgValue
		sha := customCACert.SHA256
		args[cacert.BuildArgEnabled] = &enabled
		args[cacert.BuildArgSHA256] = &sha
	}
	return args
}

func imageBuildLabels(customCACert *cacert.Resolved) map[string]string {
	sha := ""
	if customCACert != nil {
		sha = customCACert.SHA256
	}
	return map[string]string{cacert.ImageLabelSHA256: sha}
}

func imageMatchesCustomCACert(ctx context.Context, cli *dockerclient.Client, imageRef string, customCACert *cacert.Resolved) (bool, error) {
	inspect, _, err := cli.ImageInspectWithRaw(ctx, imageRef)
	if err != nil {
		return false, err
	}
	if inspect.Config == nil {
		return imageMatchesCustomCACertLabel(nil, customCACert), nil
	}
	return imageMatchesCustomCACertLabel(inspect.Config.Labels, customCACert), nil
}

func imageMatchesCustomCACertLabel(labels map[string]string, customCACert *cacert.Resolved) bool {
	desiredSHA := ""
	if customCACert != nil {
		desiredSHA = customCACert.SHA256
	}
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

func stripCustomCACertDockerfileSnippet(df []byte) []byte {
	lines := strings.SplitAfter(string(df), "\n")
	if len(lines) == 0 {
		return df
	}

	trimmedPrefix := "ARG " + cacert.BuildArgEnabled + "="
	copyPrefix := "COPY " + cacert.BuildContextPath + " "
	out := make([]string, 0, len(lines))

	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(trimmed, trimmedPrefix) {
			out = append(out, lines[i])
			continue
		}
		if i+2 >= len(lines) {
			out = append(out, lines[i])
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(lines[i+1]), copyPrefix) {
			out = append(out, lines[i])
			continue
		}
		runLine := strings.TrimSpace(lines[i+2])
		if !strings.HasPrefix(runLine, "RUN set -eux") {
			out = append(out, lines[i])
			continue
		}

		end := -1
		for j := i + 2; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "fi" {
				end = j
				break
			}
		}
		if end < 0 {
			out = append(out, lines[i])
			continue
		}

		// Skip the whole legacy CA snippet block.
		i = end
	}

	return []byte(strings.Join(out, ""))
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
