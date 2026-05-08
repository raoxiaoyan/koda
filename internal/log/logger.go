// Package log wraps charmbracelet/log and provides a global logger.
package log

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	charmlog "github.com/charmbracelet/log"
	"github.com/charmbracelet/lipgloss"
)

var logger *charmlog.Logger

var serviceColors = []string{
	"\033[36m", "\033[32m", "\033[33m", "\033[35m", "\033[34m", "\033[96m", "\033[92m",
}
var colorReset = "\033[0m"

func init() {
	logger = newLogger(os.Stderr, false)
}

func newLogger(w io.Writer, verbose bool) *charmlog.Logger {
	l := charmlog.NewWithOptions(w, charmlog.Options{
		ReportCaller:    false,
		ReportTimestamp: true,
		TimeFormat:      "15:04:05",
		Prefix:          "koda",
	})
	if verbose {
		l.SetLevel(charmlog.DebugLevel)
	} else {
		l.SetLevel(charmlog.InfoLevel)
	}
	return l
}

// Init initialises the global logger. Must be called once before commands run.
func Init(verbose, noColor bool) {
	logger = newLogger(os.Stderr, verbose)
	if noColor {
		// charmbracelet/log doesn't have DisableColorProfile directly.
		// Set a plain-text style by clearing the default styles.
		styles := charmlog.DefaultStyles()
		styles.Levels = map[charmlog.Level]lipgloss.Style{
			charmlog.DebugLevel: lipgloss.NewStyle().SetString("DEBUG"),
			charmlog.InfoLevel:  lipgloss.NewStyle().SetString("INFO "),
			charmlog.WarnLevel:  lipgloss.NewStyle().SetString("WARN "),
			charmlog.ErrorLevel: lipgloss.NewStyle().SetString("ERROR"),
		}
		logger.SetStyles(styles)
	}
}

func Debug(msg string, kvs ...any) { logger.Debug(msg, kvs...) }
func Info(msg string, kvs ...any)  { logger.Info(msg, kvs...) }
func Warn(msg string, kvs ...any)  { logger.Warn(msg, kvs...) }
func Error(msg string, kvs ...any) { logger.Error(msg, kvs...) }

func Debugf(format string, args ...any) { logger.Debug(fmt.Sprintf(format, args...)) }
func Infof(format string, args ...any)  { logger.Info(fmt.Sprintf(format, args...)) }
func Warnf(format string, args ...any)  { logger.Warn(fmt.Sprintf(format, args...)) }
func Errorf(format string, args ...any) { logger.Error(fmt.Sprintf(format, args...)) }

func Step(format string, args ...any)    { logger.Info("→ " + fmt.Sprintf(format, args...)) }
func Success(msg string, kvs ...any)     { logger.Info("✓ "+msg, kvs...) }

func Divider() { fmt.Fprintln(os.Stderr, strings.Repeat("─", 64)) }

// ── Pull progress ──────────────────────────────────────────────────────────

type pullEvent struct {
	Status         string         `json:"status"`
	ID             string         `json:"id"`
	Error          string         `json:"error"`
	ProgressDetail progressDetail `json:"progressDetail"`
}
type progressDetail struct {
	Current int64 `json:"current"`
	Total   int64 `json:"total"`
}
type layerState struct {
	status  string
	current int64
	total   int64
}

// StreamPullOutput reads Docker's JSON pull stream and renders a progress line.
func StreamPullOutput(reader io.Reader, imageRef string) error {
	dec := json.NewDecoder(reader)
	layers := map[string]*layerState{}
	var lastLine string

	for {
		var evt pullEvent
		if err := dec.Decode(&evt); err != nil {
			if err == io.EOF {
				break
			}
			continue
		}
		if evt.Error != "" {
			fmt.Println()
			return fmt.Errorf("pull error: %s", evt.Error)
		}
		if evt.ID == "" {
			continue
		}
		if _, ok := layers[evt.ID]; !ok {
			layers[evt.ID] = &layerState{}
		}
		l := layers[evt.ID]
		l.status = evt.Status
		if evt.ProgressDetail.Total > 0 {
			l.current = evt.ProgressDetail.Current
			l.total = evt.ProgressDetail.Total
		}

		var done, pulling, total int
		var cur, tot int64
		for _, s := range layers {
			total++
			switch s.status {
			case "Pull complete", "Already exists":
				done++
			case "Downloading":
				pulling++
				cur += s.current
				tot += s.total
			}
		}
		pct := ""
		if tot > 0 {
			pct = fmt.Sprintf(" %.0f%%", float64(cur)/float64(tot)*100)
		}
		short := imageRef
		if len(short) > 40 {
			short = "…" + short[len(short)-39:]
		}
		line := fmt.Sprintf("  ↓ %s  layers: %d/%d done, %d pulling%s",
			short, done, total, pulling, pct)
		if line != lastLine {
			fmt.Printf("\r\033[2K%s", line)
			lastLine = line
		}
	}
	fmt.Println()
	return nil
}

// ── Error classification ───────────────────────────────────────────────────

type knownError struct{ pattern, category, suggestion string }

var knownErrors = []knownError{
	{"mkdir failed for '/usr/local/kong",
		"Kong container running as wrong user",
		"Koda bug — please file an issue."},
	{"permission denied",
		"File permission error",
		"Mount read-only or set runtime.uid in koda.yaml"},
	{"host or service not provided",
		"PostgreSQL network resolution failure",
		"Run: koda doctor"},
	{"connection to server failed",
		"PostgreSQL startup timeout",
		"Increase runtime.health_timeout: 180s"},
	{"no such image",
		"Image not found",
		"Check network / run koda doctor"},
}

// ClassifyError checks err against known patterns and logs a suggestion.
func ClassifyError(err error) {
	if err == nil {
		return
	}
	msg := strings.ToLower(err.Error())
	for _, ke := range knownErrors {
		if strings.Contains(msg, strings.ToLower(ke.pattern)) {
			logger.Warn("Possible cause: "+ke.category, "suggestion", ke.suggestion)
			return
		}
	}
}

// ── Matrix summary ─────────────────────────────────────────────────────────

type MatrixResult struct {
	Version string
	DB      string
	Passed  int
	Failed  int
	Elapsed time.Duration
	Err     error
}

func PrintMatrixSummary(results []MatrixResult) {
	fmt.Fprintln(os.Stderr)
	Divider()
	fmt.Fprintf(os.Stderr, "  %-12s %-10s %-10s %6s %6s %8s\n",
		"Version", "DB", "Status", "Pass", "Fail", "Time")
	Divider()
	failed := 0
	for _, r := range results {
		status := "✓ passed"
		if r.Err != nil || r.Failed > 0 {
			status = "✗ failed"
			failed++
		}
		fmt.Fprintf(os.Stderr, "  %-12s %-10s %-10s %6d %6d %7.1fs\n",
			r.Version, r.DB, status, r.Passed, r.Failed, r.Elapsed.Seconds())
	}
	Divider()
	if failed == 0 {
		fmt.Fprintf(os.Stderr, "  Total: %d variants · all passed\n\n", len(results))
	} else {
		fmt.Fprintf(os.Stderr, "  Total: %d variants · %d failed\n\n", len(results), failed)
	}
}

// ServiceColor returns a consistent ANSI colour for a service name (for koda tail).
func ServiceColor(name string, noColor bool) string {
	if noColor {
		return ""
	}
	h := 0
	for _, c := range name {
		h = (h*31 + int(c)) % len(serviceColors)
	}
	return serviceColors[h]
}

func ServiceReset(noColor bool) string {
	if noColor {
		return ""
	}
	return colorReset
}
