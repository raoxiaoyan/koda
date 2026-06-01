package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	dockernetwork "github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/kong/koda/internal/log"
)

// RunTests executes busted inside the Kong test container.
func (e *Environment) RunTests(ctx context.Context, projectPath string, bustedArgs []string) error {
	e.checkDeprecatedEnv()
	if err := e.validateCustomCACert(); err != nil {
		return err
	}
	if err := e.ensureAssetsVolume(ctx); err != nil {
		return err
	}
	if err := e.clearRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("resetting Kong runtime volume: %w", err)
	}
	kongImage := e.kongImage()

	specDir := e.cfg.Test.SpecDir
	if specDir == "" {
		specDir = "spec"
	}
	containerSpecDir := projectRelativePathToContainerPath(specDir)

	setupTestConf := strings.Join([]string{
		"tmp_conf=/tmp/koda_kong_tests.conf",
		"cp /kong/spec/kong_tests.conf $tmp_conf",
		"sed -i 's|^pg_host = .*|pg_host = postgres|' $tmp_conf",
		"sed -i 's|^pg_port = .*|pg_port = 5432|' $tmp_conf",
		"if grep -q '^pg_user = ' $tmp_conf; then sed -i 's|^pg_user = .*|pg_user = kong|' $tmp_conf; else echo 'pg_user = kong' >> $tmp_conf; fi",
		"sed -i 's|^pg_password = .*|pg_password = kong|' $tmp_conf",
		"sed -i 's|^pg_database = .*|pg_database = kong|' $tmp_conf",
		"export KONG_SPEC_TEST_CONF_PATH=$tmp_conf",
	}, " && ")

	testArgs := []string{"--output=gtest", containerSpecDir}

	helperPath := filepath.Join(projectPath, filepath.FromSlash(specDir), "helpers.lua")
	if _, err := os.Stat(helperPath); err == nil {
		testArgs = append([]string{"--helper=" + projectRelativePathToContainerPath(filepath.ToSlash(filepath.Join(specDir, "helpers.lua")))}, testArgs...)
	}

	if len(bustedArgs) > 0 {
		testArgs = normalizeBustedArgs(projectPath, bustedArgs)
	}

	cmd := []string{"bash", "-c", setupTestConf + " && cd /kong && bin/busted " + shellJoinArgs(testArgs)}

	log.Info("Running tests", "kong", e.kv.Version)
	log.Debugf("Command: %s", strings.Join(cmd, " "))

	mounts := e.kongMounts(projectPath, true)

	containerName := e.ns.ContainerName("test-run")
	e.removeContainer(ctx, containerName) //nolint:errcheck
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		Cmd:   cmd,
		Env:   e.buildKongEnv(nil),
	}, &container.HostConfig{
		Mounts:      mounts,
		NetworkMode: container.NetworkMode(e.ns.NetworkName()),
	}, &dockernetwork.NetworkingConfig{
		EndpointsConfig: map[string]*dockernetwork.EndpointSettings{
			e.ns.NetworkName(): {},
		},
	}, nil, containerName)
	if err != nil {
		return fmt.Errorf("creating test container: %w", err)
	}
	defer e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	out, err := e.cli.ContainerAttach(ctx, resp.ID, container.AttachOptions{
		Stream: true, Stdout: true, Stderr: true,
	})
	if err != nil {
		return fmt.Errorf("attaching: %w", err)
	}
	defer out.Close()

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("starting test container: %w", err)
	}

	if _, err := stdcopy.StdCopy(os.Stdout, os.Stderr, out.Reader); err != nil && !strings.Contains(err.Error(), "use of closed network connection") {
		return fmt.Errorf("streaming test output: %w", err)
	}

	statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("waiting: %w", err)
		}
	case status := <-statusCh:
		if status.StatusCode != 0 {
			return fmt.Errorf("tests exited with code %d\n  Tip: run 'koda tail' to inspect Kong error.log, or use 'koda tail -f' while tests are running",
				status.StatusCode)
		}
	}
	return nil
}

func normalizeBustedArgs(projectPath string, args []string) []string {
	normalized := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]

		switch {
		case arg == "--helper" && i+1 < len(args):
			normalized = append(normalized, arg)
			i++
			helperArg := args[i]
			if mapped, ok := projectArgToContainerPath(projectPath, helperArg); ok {
				helperArg = mapped
			}
			normalized = append(normalized, helperArg)
			continue
		case strings.HasPrefix(arg, "--helper="):
			helperArg := strings.TrimPrefix(arg, "--helper=")
			if mapped, ok := projectArgToContainerPath(projectPath, helperArg); ok {
				arg = "--helper=" + mapped
			}
		default:
			if mapped, ok := projectArgToContainerPath(projectPath, arg); ok {
				arg = mapped
			}
		}

		normalized = append(normalized, arg)
	}
	return normalized
}

func projectArgToContainerPath(projectPath, arg string) (string, bool) {
	if arg == "" || strings.HasPrefix(arg, "-") {
		return "", false
	}

	if arg == "/custom-plugin" || strings.HasPrefix(arg, "/custom-plugin/") {
		return arg, true
	}

	if filepath.IsAbs(arg) {
		return hostPathToContainerPath(projectPath, arg)
	}

	cleaned := filepath.Clean(arg)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", false
	}

	if strings.ContainsAny(arg, "*?[") {
		return projectRelativePathToContainerPath(arg), true
	}

	if cleaned == "." || strings.Contains(filepath.ToSlash(cleaned), "/") {
		return projectRelativePathToContainerPath(cleaned), true
	}

	candidate := filepath.Join(projectPath, cleaned)
	if _, err := os.Stat(candidate); err == nil {
		return projectRelativePathToContainerPath(cleaned), true
	}

	return "", false
}

func hostPathToContainerPath(projectPath, hostPath string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(projectPath), filepath.Clean(hostPath))
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return projectRelativePathToContainerPath(rel), true
}

func projectRelativePathToContainerPath(rel string) string {
	cleaned := filepath.Clean(rel)
	if cleaned == "." {
		return "/custom-plugin"
	}
	return "/custom-plugin/" + filepath.ToSlash(cleaned)
}

func shellJoinArgs(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, shellQuoteArg(arg))
	}
	return strings.Join(quoted, " ")
}

func shellQuoteArg(arg string) string {
	if arg == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
}
