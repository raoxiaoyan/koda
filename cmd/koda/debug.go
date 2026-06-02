package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/versions"
)

func newShellCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "exec",
		Aliases: []string{"shell"},
		Short:   "Open an interactive bash shell inside the Kong container",
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := setup()
			if err != nil {
				return err
			}
			kv, err := e.resolveVersion()
			if err != nil {
				return err
			}
			env, err := e.makeEnv(kv)
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()
			return env.Shell(ctx, e.projectPath)
		},
	}
}

const defaultTailFile = "/kong/servroot/logs/error.log"

func newTailCmd() *cobra.Command {
	var lines int
	var follow bool
	var service string
	var filePath string

	cmd := &cobra.Command{
		Use:   "tail [file-or-dir-or-glob]",
		Short: "Show Kong error.log or another file, directory, or glob through a temporary Kong helper container",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := setup()
			if err != nil {
				return err
			}
			kv, err := e.resolveVersion()
			if err != nil {
				return err
			}
			env, err := e.makeEnv(kv)
			if err != nil {
				return err
			}
			ctx, cancel := sigctx()
			defer cancel()

			if !cmd.Flags().Changed("lines") && e.cfg.Output.ErrorLogTail > 0 {
				lines = e.cfg.Output.ErrorLogTail
			}

			if service != "" {
				log.Warnf("--service is ignored; koda tail always uses a temporary Kong helper container")
			}

			if len(args) == 1 {
				if cmd.Flags().Changed("file") {
					return fmt.Errorf("specify the tail file either as a positional argument or with --file, not both")
				}
				filePath = args[0]
			}

			content, err := env.TailFile(ctx, e.projectPath, filePath, lines, follow)
			if err != nil {
				log.Warnf("Tail failed: %v", err)
				log.Infof("Run 'koda run' first, or use 'koda tail -f' while tests are starting")
				return nil
			}

			if !follow {
				fmt.Print(content)
			}
			return nil
		},
	}
	cmd.Flags().IntVarP(&lines, "lines", "n", 50, "Number of log lines to show (0 = all)")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Follow file output in real time")
	cmd.Flags().StringVarP(&service, "service", "s", "", "Deprecated: ignored; tail always reads through a temporary Kong helper container")
	cmd.Flags().StringVar(&filePath, "file", defaultTailFile, "Absolute file path, directory, or quoted glob pattern inside the container")
	return cmd
}

func newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check that your environment is correctly set up for Koda",
		RunE: func(cmd *cobra.Command, _ []string) error {
			log.Init(flagVerbose, flagNoColor)
			log.Info("Running environment checks")
			log.Divider()

			allOK := true
			e, setupErr := setup()
			var resolvedKV *versions.KongVersion
			var licenseStatus gatewayLicenseStatus
			var licenseErr error

			// 1. Docker
			if setupErr == nil {
				info, err := e.cli.Info(context.Background())
				if err != nil {
					log.Error("Docker daemon not reachable", "err", err)
					allOK = false
				} else {
					host := os.Getenv("DOCKER_HOST")
					if host == "" {
						host = "/var/run/docker.sock"
					}
					log.Success("Docker daemon running", "server", info.ServerVersion, "socket", host)
				}
			} else {
				log.Error("Docker daemon: could not connect", "err", setupErr)
				allOK = false
			}

			// 2. UID
			if setupErr == nil {
				uid := runtime.ResolveUID(&e.cfg.Runtime)
				log.Success("Host UID/GID detected", "uid", uid)
			}

			// 3. Version registry
			if setupErr == nil {
				all := e.registry.All()
				vers := make([]string, len(all))
				for i, kv := range all {
					vers[i] = kv.Version
				}
				log.Success("Version registry loaded", "count", len(all), "versions", strings.Join(vers, ", "))
			}

			// 4. Kong license
			if setupErr == nil {
				licenseStatus, licenseErr = inspectGatewayLicense(e.cfg)
				switch {
				case licenseErr != nil:
					log.Error("Gateway license invalid", "err", licenseErr)
					allOK = false
				case licenseStatus.Source != "":
					log.Success("Gateway license resolved", "source", licenseStatus.Source, "bytes", licenseStatus.Bytes)
				default:
					log.Warn("Gateway license not configured (OSS mode only)")
				}
			}

			// 5. Config file
			if setupErr == nil {
				if e.configMeta.ConfigFileFound {
					log.Success("Config file found", "path", e.configMeta.ConfigFilePath)
				} else {
					log.Warn("No koda.yaml found — using defaults", "path", config.ConfigPath(e.projectPath))
					log.Infof("Run 'koda init' to create one")
				}
				log.Info("Active config", "version", e.cfg.Gateway.Version, "edition", e.cfg.Gateway.Edition, "image", e.cfg.Gateway.Image)
			}

			// 6. Custom CA certificate
			if setupErr == nil {
				if strings.TrimSpace(e.cfg.Runtime.CustomCACert) == "" {
					log.Info("Custom CA certificate not configured")
				} else if resolvedCACert, err := cacert.ResolveOptional(e.cfg.Runtime.CustomCACert); err != nil {
					log.Error("Custom CA certificate invalid", "err", err)
					allOK = false
				} else {
					fingerprint := resolvedCACert.SHA256
					if len(fingerprint) > 12 {
						fingerprint = fingerprint[:12]
					}
					log.Success("Custom CA certificate valid", "path", resolvedCACert.HostPath, "sha256", fingerprint)
				}
			}

			// 7. Assets
			if setupErr == nil {
				resolved, resolvedErr := e.resolveVersion()
				resolvedKV = resolved
				if resolvedErr != nil {
					log.Error("Could not resolve Kong version", "err", resolvedErr)
					allOK = false
				} else {
					edition := assets.EditionOSS
					if strings.EqualFold(strings.TrimSpace(e.cfg.Gateway.Edition), "enterprise") {
						edition = assets.EditionEnterprise
					}
					det := assets.DetectSource(assets.DetectInput{
						Source:      strings.ToLower(strings.TrimSpace(e.cfg.Assets.Source)),
						Ref:         strings.TrimSpace(e.cfg.Assets.Ref),
						Path:        strings.TrimSpace(e.cfg.Assets.Path),
						IsDevEE:     resolvedKV.Version == versions.DevelopmentEEVersionAlias,
						IsDevAlias:  resolvedKV.IsDevelopmentAlias(),
						Edition:     edition,
						ProjectPath: e.projectPath,
					})
					sourceSuffix := ""
					if det.Source == assets.SourceLocal {
						sourceSuffix = ":" + det.Mode.String()
					}
					log.Info("Assets source", "source", string(det.Source)+sourceSuffix, "reason", det.Reason)

					runtimeEnv, envErr := e.makeEnv(resolvedKV)
					if envErr != nil {
						log.Error("Could not prepare runtime environment", "err", envErr)
						allOK = false
					} else if err := validateAssetsForBuild(context.Background(), runtimeEnv); err != nil {
						log.Error("Configured test assets invalid", "err", err)
						allOK = false
					} else {
						log.Success("Configured test assets validated")
					}
				}
			}

			// 8. EE checks
			if setupErr == nil && e.cfg.Gateway.Edition == "enterprise" {
				var resolvedErr error
				if resolvedKV == nil {
					resolvedKV, resolvedErr = e.resolveVersion()
				}
				if resolvedErr == nil && resolvedKV != nil {
					eeImg := e.cfg.Gateway.Image
					if eeImg == "" {
						eeImg = resolvedKV.ImageRef("enterprise")
					}
					if eeImg != ":" {
						log.Success("EE image configured", "image", eeImg)
					} else {
						log.Error("EE image not configured", "version", resolvedKV.Version)
						allOK = false
					}
				} else {
					log.Error("Could not resolve Kong version from configured image", "err", resolvedErr)
					allOK = false
				}
				if licenseStatus.Source == "" {
					log.Error("Enterprise edition selected but no gateway license is configured")
					allOK = false
				}
				if licenseErr != nil {
					log.Error("Enterprise edition selected but the configured gateway license is invalid")
					allOK = false
				}
			}

			log.Divider()
			if allOK {
				log.Success("All checks passed — you're ready to run koda!")
			} else {
				log.Error("Some checks failed — see above for details")
				return fmt.Errorf("doctor found issues")
			}
			return nil
		},
	}
}
