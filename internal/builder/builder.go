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
//	kong 3.9.0  (oss)        → koda-b1-ce:3.9.0
//	kong 3.9.1.0 (enterprise)→ koda-b1-ee:3.9.1.0
//	dev (oss)                → koda-b1-ce:dev
//	dev-ee (enterprise)      → koda-b1-ee:dev-ee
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
func EnsureTestImage(ctx context.Context, cli *dockerclient.Client, baseImage, testImage, dockerfilePath string) error {
	if ImageExists(ctx, cli, testImage) {
		log.Debugf("Test image %s found in local cache", testImage)
		return nil
	}
	log.Step("Building test image %s (runs once, then cached)", testImage)
	return buildImage(ctx, cli, baseImage, testImage, dockerfilePath, false)
}

// BuildTestImage forces a (re)build of the test image. Called by `koda build`.
func BuildTestImage(ctx context.Context, cli *dockerclient.Client, baseImage, testImage, dockerfilePath string, noCache bool) error {
	return buildImage(ctx, cli, baseImage, testImage, dockerfilePath, noCache)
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

	content := strings.ReplaceAll(
		string(contentBytes),
		"ARG KONG_BASE_IMAGE\n",
		fmt.Sprintf("ARG KONG_BASE_IMAGE=%s\n", baseImage),
	)
	return os.WriteFile(destPath, []byte(content), 0644)
}

// buildImage is the shared build implementation used by EnsureTestImage and
// BuildTestImage.
func buildImage(ctx context.Context, cli *dockerclient.Client, baseImage, testImage, dockerfilePath string, noCache bool) error {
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

	buildCtx, err := buildContext(dockerfileBytes)
	if err != nil {
		return fmt.Errorf("preparing build context: %w", err)
	}

	resp, err := cli.ImageBuild(ctx, buildCtx, types.ImageBuildOptions{
		Tags:       []string{testImage},
		Dockerfile: "Dockerfile",
		BuildArgs: map[string]*string{
			"KONG_BASE_IMAGE": &baseImage,
		},
		Remove:  true,
		NoCache: noCache,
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
func buildContext(df []byte) (io.Reader, error) {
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
	tw.Close()
	return &buf, nil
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
