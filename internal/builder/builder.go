// Package builder builds the koda test image (Kong + busted) from Dockerfile.test.
package builder

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"

	"github.com/docker/docker/api/types"
	dockerclient "github.com/docker/docker/client"
	"github.com/kong/koda/internal/log"
)

// dockerfile is embedded at compile time from Dockerfile.test.
// This means the Dockerfile is always available regardless of CWD,
// and users never need to worry about file paths.
//
//go:embed Dockerfile.test
var dockerfile []byte

const pongoArchiveURL = "https://codeload.github.com/Kong/kong-pongo/tar.gz/refs/heads/master"

const pongoAssetsDockerfile = `ARG KONG_BASE
FROM ${KONG_BASE}

USER root
COPY --chown=kong:kong kong /kong
WORKDIR /kong
`

// TestImageTag returns the local image tag for the koda test image.
// e.g. "kong:3.7.1" → "koda/kong:3.7.1-test"
// e.g. "kong/kong-gateway:3.7.1.0" → "koda/kong-gateway:3.7.1.0-test"
func TestImageTag(baseImage string) string {
	repo, tag := "kong", "latest"
	if idx := strings.LastIndex(baseImage, ":"); idx != -1 {
		repo = baseImage[:idx]
		tag = baseImage[idx+1:]
	}
	name := strings.ReplaceAll(strings.TrimPrefix(repo, "kong/"), "/", "-")
	if name == "" {
		name = "kong"
	}
	return fmt.Sprintf("koda/%s:%s-test", name, tag)
}

// TestAssetsImageTag returns the Kong test-assets image for a specific Kong version.
func TestAssetsImageTag(kongVersion string) string {
	return fmt.Sprintf("kong/kong-test-assets:%s", kongVersion)
}

// ImageExists returns true if the image tag is present in the local Docker daemon.
func ImageExists(ctx context.Context, cli *dockerclient.Client, imageRef string) bool {
	_, _, err := cli.ImageInspectWithRaw(ctx, imageRef)
	return err == nil
}

// EnsureTestImage checks for a cached test image and builds one if absent.
// dockerfilePath: path to a Dockerfile to use; "" means use embedded.
func EnsureTestImage(ctx context.Context, cli *dockerclient.Client, baseImage, testAssetsImage, testImage, dockerfilePath string) error {
	if ImageExists(ctx, cli, testImage) {
		log.Debugf("Test image %s found in local cache", testImage)
		return nil
	}
	log.Step("Building test image %s (runs once, then cached)", testImage)
	return buildImage(ctx, cli, baseImage, testAssetsImage, testImage, dockerfilePath, false)
}

// BuildTestImage builds the test image explicitly (called by koda build).
// dockerfilePath: "" means use embedded Dockerfile.
func BuildTestImage(ctx context.Context, cli *dockerclient.Client, baseImage, testAssetsImage, testImage, dockerfilePath string, noCache bool) error {
	return buildImage(ctx, cli, baseImage, testAssetsImage, testImage, dockerfilePath, noCache)
}

// BuildPongoAssetsImage builds a local kong/kong-test-assets:<version>-style image
// from the upstream kong-pongo repository for the requested Kong version.
func BuildPongoAssetsImage(ctx context.Context, cli *dockerclient.Client, baseImage, kongVersion, targetImage string, noCache bool) error {
	buildCtx, err := buildPongoAssetsContext(ctx, kongVersion)
	if err != nil {
		return err
	}

	resp, err := cli.ImageBuild(ctx, buildCtx, types.ImageBuildOptions{
		Tags:       []string{targetImage},
		Dockerfile: "Dockerfile",
		BuildArgs: map[string]*string{
			"KONG_BASE": &baseImage,
		},
		Remove:  true,
		NoCache: noCache,
	})
	if err != nil {
		return fmt.Errorf("docker build pongo assets image: %w", err)
	}
	defer resp.Body.Close()

	if err := streamBuildOutput(resp.Body); err != nil {
		return fmt.Errorf("building pongo assets image failed: %w", err)
	}

	log.Success("Pongo assets image built", "image", targetImage)
	return nil
}

// ExportDockerfile writes a Dockerfile.test template to destPath,
// with the baseImage pre-filled as the ARG default so users know
// which Kong image this file corresponds to.
//
// When templatePath exists, it is preferred over the embedded template.
// This keeps local development stable when running ./koda from the repo
// without rebuilding the binary first.
func ExportDockerfile(destPath, baseImage, testAssetsImage, templatePath string) error {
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

	// Replace the ARG line to include the current base image as default.
	// This makes the exported file self-documenting.
	content := strings.ReplaceAll(
		string(contentBytes),
		"ARG KONG_BASE_IMAGE\n",
		fmt.Sprintf("ARG KONG_BASE_IMAGE=%s\n", baseImage),
	)
	content = strings.ReplaceAll(
		content,
		"ARG KONG_TEST_ASSETS_IMAGE\n",
		fmt.Sprintf("ARG KONG_TEST_ASSETS_IMAGE=%s\n", testAssetsImage),
	)
	return os.WriteFile(destPath, []byte(content), 0644)
}

// buildImage is the shared build implementation.
func buildImage(ctx context.Context, cli *dockerclient.Client, baseImage, testAssetsImage, testImage, dockerfilePath string, noCache bool) error {
	var dockerfileBytes []byte

	if dockerfilePath != "" {
		data, err := os.ReadFile(dockerfilePath)
		if err != nil {
			return fmt.Errorf("reading Dockerfile %s: %w", dockerfilePath, err)
		}
		dockerfileBytes = data
		log.Debugf("Using Dockerfile: %s", dockerfilePath)
	} else {
		dockerfileBytes = dockerfile // embedded via go:embed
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
			"KONG_BASE_IMAGE":        &baseImage,
			"KONG_TEST_ASSETS_IMAGE": &testAssetsImage,
		},
		Remove:  true,
		NoCache: noCache,
	})
	if err != nil {
		return fmt.Errorf("docker build: %w", err)
	}
	defer resp.Body.Close()

	if err := streamBuildOutput(resp.Body); err != nil {
		return formatBuildError(err, baseImage, testAssetsImage, testImage)
	}

	log.Success("Test image built", "image", testImage)
	return nil
}

func formatBuildError(err error, baseImage, testAssetsImage, testImage string) error {
	message := fmt.Sprintf("build failed: %v\n"+
		"  To debug manually:\n"+
		"    docker build --build-arg KONG_BASE_IMAGE=%s --build-arg KONG_TEST_ASSETS_IMAGE=%s -t %s -f internal/builder/Dockerfile.test .",
		err, baseImage, testAssetsImage, testImage)

	if hint := pongoRetryHint(err, testAssetsImage); hint != "" {
		message += "\n  Tip: " + hint
	}

	return fmt.Errorf("%s", message)
}

func pongoRetryHint(err error, testAssetsImage string) string {
	if !isMissingTestAssetsError(err, testAssetsImage) {
		return ""
	}

	version := strings.TrimPrefix(testAssetsImage, "kong/kong-test-assets:")
	if version == "" || version == testAssetsImage {
		return "try `koda build --pongo` to build the local kong/kong-test-assets image, then retry"
	}

	return fmt.Sprintf("try `koda build --pongo --kong-version %s` to build the local %s image, then retry", version, testAssetsImage)
}

func isMissingTestAssetsError(err error, testAssetsImage string) bool {
	if err == nil {
		return false
	}
	if !strings.HasPrefix(testAssetsImage, "kong/kong-test-assets:") {
		return false
	}

	message := err.Error()
	return strings.Contains(message, testAssetsImage) && strings.Contains(message, "failed to resolve reference")
}

// buildContext creates an in-memory tar archive containing Dockerfile for the Docker build API.
func buildContext(dockerfile []byte) (io.Reader, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: "Dockerfile",
		Size: int64(len(dockerfile)),
		Mode: 0644,
	}); err != nil {
		return nil, err
	}
	if _, err := tw.Write(dockerfile); err != nil {
		return nil, err
	}
	tw.Close()
	return &buf, nil
}

func buildPongoAssetsContext(ctx context.Context, kongVersion string) (io.Reader, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: "Dockerfile",
		Size: int64(len(pongoAssetsDockerfile)),
		Mode: 0644,
	}); err != nil {
		return nil, fmt.Errorf("writing pongo assets Dockerfile: %w", err)
	}
	if _, err := tw.Write([]byte(pongoAssetsDockerfile)); err != nil {
		return nil, fmt.Errorf("writing pongo assets Dockerfile content: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pongoArchiveURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating kong-pongo archive request: %w", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("downloading kong-pongo archive: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading kong-pongo archive: unexpected status %s", resp.Status)
	}

	gzr, err := gzip.NewReader(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading kong-pongo archive: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)

	wantedKongPrefix := ""
	foundKong := false

	for {
		hdr, err := tr.Next()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("reading kong-pongo archive entries: %w", err)
		}

		name := strings.TrimPrefix(hdr.Name, "./")
		parts := strings.SplitN(name, "/", 2)
		if len(parts) != 2 {
			continue
		}

		root := parts[0]
		if wantedKongPrefix == "" {
			wantedKongPrefix = root + "/" + pathpkg.Join("kong-versions", kongVersion, "kong") + "/"
		}

		switch {
		case name == strings.TrimSuffix(wantedKongPrefix, "/") || strings.HasPrefix(name, wantedKongPrefix):
			foundKong = true
			targetName := "kong"
			if suffix := strings.TrimPrefix(name, strings.TrimSuffix(wantedKongPrefix, "/")); suffix != "" {
				targetName = pathpkg.Join("kong", strings.TrimPrefix(suffix, "/"))
			}
			if err := writeTarEntry(tw, hdr, tr, targetName); err != nil {
				return nil, err
			}
		}
	}

	if !foundKong {
		return nil, fmt.Errorf("kong-pongo archive does not contain kong-versions/%s/kong", kongVersion)
	}

	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("finalizing kong-pongo build context: %w", err)
	}

	return &buf, nil
}

func writeTarEntry(tw *tar.Writer, hdr *tar.Header, src io.Reader, targetName string) error {
	clone := *hdr
	clone.Name = targetName
	if hdr.FileInfo().IsDir() && !strings.HasSuffix(clone.Name, "/") {
		clone.Name += "/"
	}

	if err := tw.WriteHeader(&clone); err != nil {
		return fmt.Errorf("writing tar header %s: %w", targetName, err)
	}

	if !hdr.FileInfo().Mode().IsRegular() {
		return nil
	}

	if _, err := io.Copy(tw, src); err != nil {
		return fmt.Errorf("writing tar content %s: %w", targetName, err)
	}
	return nil
}

// streamBuildOutput reads Docker's JSON build stream, prints each step,
// and returns an error if the build failed.
func streamBuildOutput(r io.Reader) error {
	type buildEvent struct {
		Stream string `json:"stream"`
		Error  string `json:"error"`
	}
	dec := json.NewDecoder(r)
	for {
		var evt buildEvent
		if err := dec.Decode(&evt); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if evt.Error != "" {
			return fmt.Errorf("%s", strings.TrimSpace(evt.Error))
		}
		if line := strings.TrimRight(evt.Stream, "\n"); line != "" {
			fmt.Println(" ", line)
		}
	}
}
