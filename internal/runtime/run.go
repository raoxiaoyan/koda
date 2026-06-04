package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RunTests executes busted inside the Kong test container.
func (e *Environment) RunTests(ctx context.Context, projectPath string, bustedArgs []string) error {
	if err := e.ensureAssetsVolume(ctx); err != nil {
		return err
	}
	if err := e.clearRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("resetting Kong runtime volume: %w", err)
	}
	return e.op.RunTests(ctx, projectPath, e.assetsDir, bustedArgs)
}

// ── Package-level helpers (unchanged) ────────────────────────────────────────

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
