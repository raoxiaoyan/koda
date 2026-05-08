// Package builder builds the koda test image (Kong + busted) from Dockerfile.test.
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

// BuildTestImage builds the test image explicitly (called by koda build / koda up --rebuild).
// dockerfilePath: "" means use embedded Dockerfile.
func BuildTestImage(ctx context.Context, cli *dockerclient.Client, baseImage, testAssetsImage, testImage, dockerfilePath string, noCache bool) error {
	return buildImage(ctx, cli, baseImage, testAssetsImage, testImage, dockerfilePath, noCache)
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
		return fmt.Errorf("build failed: %w\n"+
			"  To debug manually:\n"+
			"    docker build --build-arg KONG_BASE_IMAGE=%s --build-arg KONG_TEST_ASSETS_IMAGE=%s -t %s -f internal/builder/Dockerfile.test .",
			err, baseImage, testAssetsImage, testImage)
	}

	log.Success("Test image built", "image", testImage)
	return nil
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
