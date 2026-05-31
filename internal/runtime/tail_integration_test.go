//go:build integration
// +build integration

package runtime

import (
	"context"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/sidecar"
	"github.com/kong/koda/internal/versions"
)

func TestTailFileAfterRunDoesNotReportMissingDefaultErrorLog(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test skipped in short mode")
	}

	cli, err := NewDockerClient()
	if err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	defer cli.Close()

	repoRoot := repoRootFromTestFile(t)
	versionsDir := filepath.Join(repoRoot, "versions")
	projectDir := filepath.Join(t.TempDir(), "go-plugin")
	copyTree(t, filepath.Join(repoRoot, "fixtures", "go-plugin"), projectDir)

	cfg, _, err := config.Load(projectDir)
	if err != nil {
		t.Fatalf("config.Load(%q): %v", projectDir, err)
	}
	if cfg.Gateway.LicensePath != "" && !filepath.IsAbs(cfg.Gateway.LicensePath) {
		cfg.Gateway.LicensePath = filepath.Join(projectDir, cfg.Gateway.LicensePath)
	}

	registry, err := versions.LoadRegistry(versionsDir)
	if err != nil {
		t.Fatalf("LoadRegistry(%q): %v", versionsDir, err)
	}
	kv, err := registry.ResolveForEdition(cfg.Gateway.Version, cfg.Gateway.Edition)
	if err != nil {
		t.Fatalf("ResolveForEdition(%q, %q): %v", cfg.Gateway.Version, cfg.Gateway.Edition, err)
	}

	env, err := NewEnvironment(cli, NewNamespace(projectDir, cfg.Gateway.Edition, kv.Version), kv, cfg, versionsDir, projectDir)
	if err != nil {
		t.Fatalf("NewEnvironment: %v", err)
	}
	t.Cleanup(func() {
		_ = env.Down(context.Background())
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	if err := env.Up(ctx, projectDir); err != nil {
		t.Fatalf("Up: %v", err)
	}

	if _, err := env.TailFile(ctx, projectDir, defaultErrorLogPath, 50, false); err != nil {
		t.Fatalf("TailFile before run: %v", err)
	}

	if err := env.RunTests(ctx, projectDir, nil); err != nil {
		t.Fatalf("RunTests: %v", err)
	}

	content, err := env.TailFile(ctx, projectDir, defaultErrorLogPath, 50, false)
	if err != nil {
		t.Fatalf("TailFile after run: %v", err)
	}
	if strings.Contains(content, "file not found:") {
		t.Fatalf("TailFile returned missing-file output after run: %q", content)
	}
}

func TestTailFileWhileRunShowsGoPluginStdoutLogs(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test skipped in short mode")
	}

	cli, err := NewDockerClient()
	if err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	defer cli.Close()

	repoRoot := repoRootFromTestFile(t)
	versionsDir := filepath.Join(repoRoot, "versions")
	projectDir := filepath.Join(t.TempDir(), "go-plugin")
	copyTree(t, filepath.Join(repoRoot, "fixtures", "go-plugin"), projectDir)
	const marker = "koda-go-plugin-log"
	injectGoPluginStdoutLog(t, filepath.Join(projectDir, "main.go"), marker, "2 * time.Second")

	cfg, _, err := config.Load(projectDir)
	if err != nil {
		t.Fatalf("config.Load(%q): %v", projectDir, err)
	}
	if cfg.Gateway.LicensePath != "" && !filepath.IsAbs(cfg.Gateway.LicensePath) {
		cfg.Gateway.LicensePath = filepath.Join(projectDir, cfg.Gateway.LicensePath)
	}

	registry, err := versions.LoadRegistry(versionsDir)
	if err != nil {
		t.Fatalf("LoadRegistry(%q): %v", versionsDir, err)
	}
	kv, err := registry.ResolveForEdition(cfg.Gateway.Version, cfg.Gateway.Edition)
	if err != nil {
		t.Fatalf("ResolveForEdition(%q, %q): %v", cfg.Gateway.Version, cfg.Gateway.Edition, err)
	}

	env, err := NewEnvironment(cli, NewNamespace(projectDir, cfg.Gateway.Edition, kv.Version), kv, cfg, versionsDir, projectDir)
	if err != nil {
		t.Fatalf("NewEnvironment: %v", err)
	}
	t.Cleanup(func() {
		_ = env.Down(context.Background())
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	if err := env.Up(ctx, projectDir); err != nil {
		t.Fatalf("Up: %v", err)
	}

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- env.RunTests(ctx, projectDir, nil)
	}()

	deadline := time.NewTimer(2 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	observed := false
	runDone := false
	for !observed {
		select {
		case err := <-runErrCh:
			runDone = true
			if err != nil {
				t.Fatalf("RunTests: %v", err)
			}
			content, tailErr := env.TailFile(ctx, projectDir, defaultErrorLogPath, 200, false)
			if tailErr != nil {
				t.Fatalf("TailFile after run: %v", tailErr)
			}
			t.Fatalf("RunTests completed before TailFile observed Go plugin stdout log; last output %q", content)
		case <-ticker.C:
			content, err := env.TailFile(ctx, projectDir, defaultErrorLogPath, 200, false)
			if err != nil {
				continue
			}
			if strings.Contains(content, marker) {
				observed = true
			}
		case <-deadline.C:
			content, _ := env.TailFile(ctx, projectDir, defaultErrorLogPath, 200, false)
			t.Fatalf("did not observe Go plugin stdout log while tests were running; last output %q", content)
		}
	}

	if !runDone {
		if err := <-runErrCh; err != nil {
			t.Fatalf("RunTests: %v", err)
		}
	}
}

func TestTailFileAfterRunShowsPersistentGoPluginStdoutLogs(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test skipped in short mode")
	}

	cli, err := NewDockerClient()
	if err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	defer cli.Close()

	repoRoot := repoRootFromTestFile(t)
	versionsDir := filepath.Join(repoRoot, "versions")
	projectDir := filepath.Join(t.TempDir(), "go-plugin")
	copyTree(t, filepath.Join(repoRoot, "fixtures", "go-plugin"), projectDir)
	const marker = "koda-go-plugin-log-persist"
	injectGoPluginStdoutLog(t, filepath.Join(projectDir, "main.go"), marker, "")

	cfg, _, err := config.Load(projectDir)
	if err != nil {
		t.Fatalf("config.Load(%q): %v", projectDir, err)
	}
	if cfg.Gateway.LicensePath != "" && !filepath.IsAbs(cfg.Gateway.LicensePath) {
		cfg.Gateway.LicensePath = filepath.Join(projectDir, cfg.Gateway.LicensePath)
	}

	registry, err := versions.LoadRegistry(versionsDir)
	if err != nil {
		t.Fatalf("LoadRegistry(%q): %v", versionsDir, err)
	}
	kv, err := registry.ResolveForEdition(cfg.Gateway.Version, cfg.Gateway.Edition)
	if err != nil {
		t.Fatalf("ResolveForEdition(%q, %q): %v", cfg.Gateway.Version, cfg.Gateway.Edition, err)
	}

	env, err := NewEnvironment(cli, NewNamespace(projectDir, cfg.Gateway.Edition, kv.Version), kv, cfg, versionsDir, projectDir)
	if err != nil {
		t.Fatalf("NewEnvironment: %v", err)
	}
	t.Cleanup(func() {
		_ = env.Down(context.Background())
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	if err := env.Up(ctx, projectDir); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if err := env.RunTests(ctx, projectDir, nil); err != nil {
		t.Fatalf("RunTests: %v", err)
	}

	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	lastContent := ""
	var lastErr error
	for {
		content, err := env.TailFile(ctx, projectDir, sidecar.PluginServerLogPath("go-hello"), 200, false)
		if err == nil {
			lastContent = content
			if strings.Contains(content, marker) {
				break
			}
		} else {
			lastErr = err
		}

		select {
		case <-ticker.C:
		case <-deadline.C:
			if lastErr != nil {
				t.Fatalf("TailFile persistent log: %v", lastErr)
			}
			t.Fatalf("TailFile output %q does not contain persistent Go plugin stdout log", lastContent)
		}
	}
}

func repoRootFromTestFile(t *testing.T) string {
	t.Helper()
	_, file, _, ok := goruntime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	if err := filepath.Walk(src, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)

		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}

		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}

		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()

		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	}); err != nil {
		t.Fatalf("copyTree(%q, %q): %v", src, dst, err)
	}
}

func injectGoPluginStdoutLog(t *testing.T, filePath, marker, sleepExpr string) {
	t.Helper()
	content, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", filePath, err)
	}

	updated := string(content)
	imports := "import (\n\t\"log\"\n"
	logStmt := "log.Println(\"" + marker + "\")"
	if sleepExpr != "" {
		imports += "\t\"time\"\n"
		logStmt += "\n\ttime.Sleep(" + sleepExpr + ")"
	}
	imports += "\n\t\"github.com/Kong/go-pdk\""
	updated = strings.Replace(updated,
		"import (\n\t\"github.com/Kong/go-pdk\"",
		imports,
		1,
	)
	updated = strings.Replace(updated,
		"msg := conf.Message",
		logStmt+"\n\tmsg := conf.Message",
		1,
	)

	if updated == string(content) {
		t.Fatalf("failed to inject Go plugin log into %q", filePath)
	}
	if err := os.WriteFile(filePath, []byte(updated), 0o644); err != nil {
		t.Fatalf("WriteFile(%q): %v", filePath, err)
	}
}
