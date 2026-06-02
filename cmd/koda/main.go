package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/app"
	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
)

// ── Global flags ─────────────────────────────────────────────────────────────

var (
	flagKongVersion  string
	flagKongImage    string
	flagEdition      string
	flagProject      string
	flagVerbose      bool
	flagNoColor      bool
	flagAssets       string // shortcut: <source>[@<ref>]
	flagAssetsPath   string
	flagCustomCACert string
)

func main() {
	root := newRootCmd()

	if err := root.Execute(); err != nil {
		log.Errorf("%v", err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "koda",
		Short: buildinfo.Description,
		Long: `Koda is a modern replacement for kong-pongo.

It fixes all known pongo issues and adds multi-language plugin support,
concurrent matrix testing, and a first-class developer experience.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			log.Init(flagVerbose, flagNoColor)
		},
	}

	root.PersistentFlags().StringVar(&flagKongVersion, "kong-version", "", "Kong version (3.7.1 / 3.7.x / latest / dev / dev-ee)")
	root.PersistentFlags().StringVar(&flagKongImage, "kong-image", "", "Custom Kong base image (equivalent to Pongo's KONG_IMAGE)")
	root.PersistentFlags().StringVar(&flagEdition, "edition", "", "Kong edition: oss or enterprise")
	root.PersistentFlags().StringVarP(&flagProject, "project", "C", "", "Plugin project directory (default: $KODA_PROJECT or CWD)")
	root.PersistentFlags().BoolVarP(&flagVerbose, "verbose", "v", false, "Verbose output (charmbracelet/log debug level)")
	root.PersistentFlags().BoolVar(&flagNoColor, "no-color", false, "Disable ANSI colour output")
	root.PersistentFlags().StringVar(&flagAssets, "assets", "", "Where to materialize /kong spec assets, in shortcut form: <source>[@<ref>] (e.g. pongo, pongo@master, local@release/3.9.1.x).")
	root.PersistentFlags().StringVar(&flagAssetsPath, "assets-path", "", "Local Kong checkout path for the local source")
	root.PersistentFlags().StringVar(&flagCustomCACert, "custom-ca-cert", "", fmt.Sprintf("Path to custom CA certificate in PEM format (default: $%s)", cacert.EnvVar))

	root.AddCommand(
		newUpCmd(),
		newRunCmd(),
		newDownCmd(),
		newShellCmd(),
		newTailCmd(),
		newMatrixCmd(),
		newDoctorCmd(),
		newBuildCmd(),
		newCacheCmd(),
		newInitCmd(),
		newVersionCmd(),
	)

	return root
}

// ── Shared setup ──────────────────────────────────────────────────────────────

func resolveInputFromFlags() app.ResolveInput {
	cwd, cwdErr := os.Getwd()
	return app.ResolveInput{
		FlagProject:       flagProject,
		FlagKongVersion:   flagKongVersion,
		FlagEdition:       flagEdition,
		FlagKongImage:     flagKongImage,
		FlagAssets:        flagAssets,
		FlagAssetsPath:    flagAssetsPath,
		FlagCustomCACert:  flagCustomCACert,
		EnvProject:        os.Getenv("KODA_PROJECT"),
		EnvKongImage:      os.Getenv("KONG_IMAGE"),
		EnvCustomCACert:   os.Getenv(cacert.EnvVar),
		EnvVersionsDir:    os.Getenv("KODA_VERSIONS_DIR"),
		Cwd:               cwd,
		CwdErr:            cwdErr,
		VersionsDirFinder: app.FindVersionsDir,
	}
}

func loadConfigWithFallback(projectPath, cwd string, allowCurrentDirFallback bool) (*config.ProjectConfig, config.LoadMetadata, error) {
	return app.LoadConfigWithFallback(projectPath, cwd, allowCurrentDirFallback)
}

func sigctx() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		<-c
		cancel()
	}()
	return ctx, cancel
}

// ── Shared helpers ────────────────────────────────────────────────────────────

func resolveAssetsFlagInputs(shortcut string) (string, string, error) {
	if strings.TrimSpace(shortcut) == "" {
		return "", "", nil
	}
	source, ref, err := config.ParseAssetsShortcut(shortcut)
	if err != nil {
		return "", "", err
	}
	return source, ref, nil
}

type buildAssetsValidator interface {
	PrepareAssets(ctx context.Context) error
}

func validateAssetsForBuild(ctx context.Context, env buildAssetsValidator) error {
	log.Step("Validating configured test assets")
	if err := env.PrepareAssets(ctx); err != nil {
		return fmt.Errorf("validating test assets: %w", err)
	}
	return nil
}

func warnInvalidAssetsForBuild(ctx context.Context, env buildAssetsValidator) {
	if err := validateAssetsForBuild(ctx, env); err != nil {
		log.Warnf("Configured test assets are not ready: %v", err)
		log.Warnf("koda build will continue, but koda up / koda run may fail until assets are fixed")
	}
}
