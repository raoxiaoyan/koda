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
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/kong/koda/internal/log"
)

// dockerfile is embedded at compile time from Dockerfile.test.
// This means the Dockerfile is always available regardless of CWD,
// and users never need to worry about file paths.
//
//go:embed Dockerfile.test
var dockerfile []byte

const pongoArchiveURL = "https://codeload.github.com/Kong/kong-pongo/tar.gz/refs/heads/master"

const developmentArchiveURLFormat = "https://codeload.github.com/Kong/%s/tar.gz/%s"

const developmentRevisionLabel = "org.opencontainers.image.revision"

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

const (
	developmentKongSourceRepo   = "kong"
	developmentKongEESourceRepo = "kong-ee"
	developmentKongSourceEnv    = "KODA_KONG_SOURCE_DIR"
	developmentKongEESourceEnv  = "KODA_KONG_EE_SOURCE_DIR"
)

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
	return testImageTag(baseImage, "")
}

// TestImageTagWithVariant returns the local image tag for the koda test image,
// with an extra variant suffix such as a development commit SHA.
func TestImageTagWithVariant(baseImage, variant string) string {
	return testImageTag(baseImage, variant)
}

func testImageTag(baseImage, variant string) string {
	repo, tag := "kong", "latest"
	if idx := strings.LastIndex(baseImage, ":"); idx != -1 {
		repo = baseImage[:idx]
		tag = baseImage[idx+1:]
	}
	name := strings.ReplaceAll(strings.TrimPrefix(repo, "kong/"), "/", "-")
	if name == "" {
		name = "kong"
	}
	if variant != "" {
		tag += "-" + sanitizeDockerTagPart(variant)
	}
	return fmt.Sprintf("koda/%s:%s-test", name, tag)
}

// TestAssetsImageTag returns the Kong test-assets image for a specific Kong version.
func TestAssetsImageTag(kongVersion string) string {
	return fmt.Sprintf("kong/kong-test-assets:%s", kongVersion)
}

// TestAssetsImageTagWithVariant returns the Kong test-assets image tag with an extra variant suffix.
func TestAssetsImageTagWithVariant(kongVersion, variant string) string {
	if variant == "" {
		return TestAssetsImageTag(kongVersion)
	}
	return fmt.Sprintf("kong/kong-test-assets:%s-%s", kongVersion, sanitizeDockerTagPart(variant))
}

// DevelopmentTestAssetsImageTag returns the Kong test-assets image tag for a commit-based dev image.
func DevelopmentTestAssetsImageTag(alias, revision string) string {
	return TestAssetsImageTagWithVariant(alias, revision)
}

// ImageExists returns true if the image tag is present in the local Docker daemon.
func ImageExists(ctx context.Context, cli *dockerclient.Client, imageRef string) bool {
	_, _, err := cli.ImageInspectWithRaw(ctx, imageRef)
	return err == nil
}

// EnsureDevelopmentAssetsImage makes sure the companion development test-assets image is available.
// It prefers a prebuilt image from the registry and falls back to a source build only when needed.
func EnsureDevelopmentAssetsImage(ctx context.Context, cli *dockerclient.Client, baseImage, sourceRepo, commit, targetImage, localRepoDir string, refresh bool) error {
	if refresh && ImageExists(ctx, cli, targetImage) {
		log.Step("Removing cached image %s (forced rebuild)", targetImage)
		if _, err := cli.ImageRemove(ctx, targetImage, image.RemoveOptions{Force: true}); err != nil {
			log.Warnf("Could not remove %s: %v", targetImage, err)
		}
	}

	if !refresh && ImageExists(ctx, cli, targetImage) {
		log.Debugf("Development assets image %s found in local cache", targetImage)
		return nil
	}

	log.Step("Pulling development assets image %s", targetImage)
	pullErr := pullImage(ctx, cli, targetImage)
	if pullErr == nil {
		log.Success("Development assets image ready", "image", targetImage, "source", "registry")
		return nil
	}
	log.Debugf("Could not pull development assets image %s: %v", targetImage, pullErr)

	if localRepoDir != "" {
		log.Infof("Development assets source: local %s checkout at %s", sourceRepo, localRepoDir)
	} else {
		log.Infof("Development assets source: GitHub archive for %s at commit %s", sourceRepo, commit)
	}
	log.Step("Building development assets image %s", targetImage)
	if buildErr := BuildDevelopmentAssetsImage(ctx, cli, baseImage, sourceRepo, commit, targetImage, localRepoDir, refresh); buildErr != nil {
		return fmt.Errorf("pulling prebuilt development assets image %s failed: %w; fallback source build failed: %v", targetImage, pullErr, buildErr)
	}

	return nil
}

func pullImage(ctx context.Context, cli *dockerclient.Client, imageRef string) error {
	_, _, err := cli.ImageInspectWithRaw(ctx, imageRef)
	if err == nil {
		log.Debugf("Image %s found in local cache", imageRef)
		return nil
	}

	reader, err := cli.ImagePull(ctx, imageRef, image.PullOptions{})
	if err != nil {
		return err
	}
	defer reader.Close()

	return log.StreamPullOutput(reader, imageRef)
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

// BuildDevelopmentAssetsImage builds a local kong/kong-test-assets:<alias>-<commit> image
// from Kong development files matching the base image's revision label.
func BuildDevelopmentAssetsImage(ctx context.Context, cli *dockerclient.Client, baseImage, sourceRepo, commit, targetImage, localRepoDir string, noCache bool) error {
	buildCtx, err := buildDevelopmentAssetsContext(ctx, sourceRepo, commit, localRepoDir)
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
		return fmt.Errorf("docker build development assets image: %w", err)
	}
	defer resp.Body.Close()

	if err := streamBuildOutput(resp.Body); err != nil {
		return fmt.Errorf("building development assets image failed: %w", err)
	}

	log.Success("Development assets image built", "image", targetImage, "commit", commit)
	return nil
}

// ResolveImageRevision returns the OCI revision label from a pulled image.
func ResolveImageRevision(ctx context.Context, cli *dockerclient.Client, imageRef string) (string, error) {
	inspect, _, err := cli.ImageInspectWithRaw(ctx, imageRef)
	if err != nil {
		return "", fmt.Errorf("inspecting image %s: %w", imageRef, err)
	}
	if inspect.Config == nil {
		return "", fmt.Errorf("image %s has no config; missing %s label", imageRef, developmentRevisionLabel)
	}
	revision := strings.TrimSpace(inspect.Config.Labels[developmentRevisionLabel])
	if revision == "" {
		return "", fmt.Errorf("image %s does not expose the %s label", imageRef, developmentRevisionLabel)
	}
	return revision, nil
}

// ResolveImageVersion executes `kong version` inside the image and returns the reported Kong release.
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
	_, err = stdcopy.StdCopy(&stdout, &stderr, reader)
	if err != nil {
		return "", fmt.Errorf("reading log stream from container %s: %w", containerID, err)
	}
	if stderr.Len() > 0 {
		return stdout.String() + stderr.String(), nil
	}
	return stdout.String(), nil
}

// ResolveLocalRepoDir finds a local Kong source checkout for development assets.
// For OSS, an explicit env override is optional. For EE, a local checkout is required.
func ResolveLocalRepoDir(sourceRepo string, roots ...string) string {
	envName := developmentSourceEnvVar(sourceRepo)
	if envName != "" {
		if envPath := strings.TrimSpace(os.Getenv(envName)); envPath != "" {
			if dirExists(envPath) {
				return envPath
			}
			return ""
		}
	}

	if sourceRepo != developmentKongEESourceRepo {
		return ""
	}

	searchRoots := append([]string{}, roots...)
	if cwd, err := os.Getwd(); err == nil {
		searchRoots = append(searchRoots, cwd)
	}

	seen := map[string]struct{}{}
	for _, root := range searchRoots {
		if root == "" {
			continue
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			absRoot = root
		}
		current := absRoot
		for i := 0; i < 5; i++ {
			if current == "" {
				break
			}
			if filepath.Base(current) == sourceRepo && dirExists(current) {
				return current
			}
			candidate := filepath.Join(filepath.Dir(current), sourceRepo)
			if _, ok := seen[candidate]; !ok {
				seen[candidate] = struct{}{}
				if dirExists(candidate) {
					return candidate
				}
			}
			parent := filepath.Dir(current)
			if parent == current {
				break
			}
			current = parent
		}
	}

	return ""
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

func buildDevelopmentAssetsContext(ctx context.Context, sourceRepo, commit, localRepoDir string) (io.Reader, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: "Dockerfile",
		Size: int64(len(pongoAssetsDockerfile)),
		Mode: 0644,
	}); err != nil {
		return nil, fmt.Errorf("writing development assets Dockerfile: %w", err)
	}
	if _, err := tw.Write([]byte(pongoAssetsDockerfile)); err != nil {
		return nil, fmt.Errorf("writing development assets Dockerfile content: %w", err)
	}

	var err error
	if localRepoDir != "" {
		err = addDevelopmentAssetsFromGitRepo(ctx, tw, localRepoDir, commit)
	} else {
		err = addDevelopmentAssetsFromGitHub(ctx, tw, sourceRepo, commit)
	}
	if err != nil {
		return nil, err
	}

	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("finalizing development assets build context: %w", err)
	}

	return &buf, nil
}

func addDevelopmentAssetsFromGitHub(ctx context.Context, tw *tar.Writer, sourceRepo, commit string) error {
	if sourceRepo == developmentKongEESourceRepo {
		return fmt.Errorf("development repo %s requires a local checkout; set %s or keep a %s sibling checkout available", sourceRepo, developmentKongEESourceEnv, sourceRepo)
	}

	archiveURL := fmt.Sprintf(developmentArchiveURLFormat, sourceRepo, commit)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL, nil)
	if err != nil {
		return fmt.Errorf("creating %s archive request: %w", sourceRepo, err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("downloading %s archive for %s: %w", sourceRepo, commit, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s archive for %s: unexpected status %s", sourceRepo, commit, resp.Status)
	}

	gzr, err := gzip.NewReader(resp.Body)
	if err != nil {
		return fmt.Errorf("reading %s archive for %s: %w", sourceRepo, commit, err)
	}
	defer gzr.Close()

	return copyDevelopmentAssets(tw, tar.NewReader(gzr))
}

func addDevelopmentAssetsFromGitRepo(ctx context.Context, tw *tar.Writer, repoDir, commit string) error {
	cmd := exec.CommandContext(ctx, "git", "archive", "--format=tar", commit)
	cmd.Dir = repoDir
	archive, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("reading development files from %s at %s: %w", repoDir, commit, err)
	}

	return copyDevelopmentAssets(tw, tar.NewReader(bytes.NewReader(archive)))
}

func copyDevelopmentAssets(tw *tar.Writer, tr *tar.Reader) error {
	foundMakefile := false
	foundBin := false

	for {
		hdr, err := tr.Next()
		if err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("reading development archive entries: %w", err)
		}

		relName := normalizeDevelopmentArchivePath(hdr.Name)
		if relName == "" || shouldSkipDevelopmentAsset(relName) {
			continue
		}

		targetName := pathpkg.Join("kong", relName)
		if err := writeTarEntry(tw, hdr, tr, targetName); err != nil {
			return err
		}

		if relName == "Makefile" {
			foundMakefile = true
		}
		if relName == "bin" || strings.HasPrefix(relName, "bin/") {
			foundBin = true
		}
	}

	if !foundMakefile || !foundBin {
		return fmt.Errorf("development archive is missing required Kong dev files (need Makefile and bin)")
	}

	return nil
}

func normalizeDevelopmentArchivePath(name string) string {
	name = strings.TrimPrefix(name, "./")
	if name == "" {
		return ""
	}
	if isDevelopmentAssetRoot(name) {
		return name
	}

	parts := strings.SplitN(name, "/", 2)
	if len(parts) != 2 {
		return ""
	}
	if isDevelopmentAssetRoot(parts[1]) {
		return parts[1]
	}
	return ""
}

func isDevelopmentAssetRoot(name string) bool {
	return name == "Makefile" ||
		name == "bin" || strings.HasPrefix(name, "bin/") ||
		name == "spec" || strings.HasPrefix(name, "spec/") ||
		name == "spec-ee" || strings.HasPrefix(name, "spec-ee/")
}

func shouldSkipDevelopmentAsset(name string) bool {
	if strings.HasPrefix(name, "spec/") {
		first := strings.Split(strings.TrimPrefix(name, "spec/"), "/")[0]
		return startsWithDigit(first)
	}
	if strings.HasPrefix(name, "spec-ee/") {
		first := strings.Split(strings.TrimPrefix(name, "spec-ee/"), "/")[0]
		return startsWithDigit(first) || first == "kong-api-tests"
	}
	return false
}

func startsWithDigit(value string) bool {
	if value == "" {
		return false
	}
	ch := value[0]
	return ch >= '0' && ch <= '9'
}

func sanitizeDockerTagPart(value string) string {
	if value == "" {
		return "latest"
	}
	var builder strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			builder.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			builder.WriteRune(r + ('a' - 'A'))
		case r >= '0' && r <= '9':
			builder.WriteRune(r)
		case r == '.', r == '-', r == '_':
			builder.WriteRune(r)
		default:
			builder.WriteRune('-')
		}
	}
	if builder.Len() == 0 {
		return "latest"
	}
	return builder.String()
}

func developmentSourceEnvVar(sourceRepo string) string {
	switch sourceRepo {
	case developmentKongSourceRepo:
		return developmentKongSourceEnv
	case developmentKongEESourceRepo:
		return developmentKongEESourceEnv
	default:
		return ""
	}
}

func dirExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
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
