package main

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/app"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/versions"
)

func newRunCmd() *cobra.Command {
	var autoUp bool
	cmd := &cobra.Command{
		Use:   "run [-- busted-args...]",
		Short: "Run plugin tests (busted via resty) inside the Kong container",
		Long: `Run plugin tests inside the koda test image.

The test image (koda-<buildSpec>-<edition>:<kongVersion>) is built once by
'koda build'. 'koda run' reuses that image directly. If the image is missing
(e.g. you skipped 'koda build'), koda transparently builds it once before
running tests so the happy path always works.`,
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

			bustedArgs := args
			if cmd.ArgsLenAtDash() >= 0 {
				bustedArgs = args[cmd.ArgsLenAtDash():]
			}

			plan, err := app.PrepareRun(ctx, app.RunPrepareInput{
				Config:      e.resolved,
				Version:     kv,
				Planner:     env,
				ProjectPath: e.projectPath,
				AutoUp:      autoUp,
				BustedArgs:  bustedArgs,
			})
			if err != nil {
				return err
			}

			if plan.AutoUp {
				if err := env.Up(ctx, e.projectPath); err != nil {
					log.ClassifyError(err)
					return err
				}
			} else {
				// --auto-up=false skips postgres/migrations but we still need the
				// test image to exist — otherwise RunTests fails opaquely. Build
				// it on the fly when absent so 'koda run' on a cold cache works.
				if _, err := env.EnsureTestImage(ctx); err != nil {
					log.ClassifyError(err)
					return err
				}
			}

			if err := env.RunTests(ctx, plan.Runtime.ProjectRoot, plan.BustedArgs); err != nil {
				log.ClassifyError(err)
				return err
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&autoUp, "auto-up", true, "Automatically start environment if not running")
	return cmd
}

func newMatrixCmd() *cobra.Command {
	matrix := &cobra.Command{
		Use:   "test",
		Short: "Run tests (use --matrix for concurrent multi-version testing)",
	}

	var matrixMode bool
	var mode string

	run := &cobra.Command{
		Use:   "run [-- busted-args...]",
		Short: "Run tests; add --matrix for concurrent multi-version matrix",
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := setup()
			if err != nil {
				return err
			}

			bustedArgs := args
			if cmd.ArgsLenAtDash() >= 0 {
				bustedArgs = args[cmd.ArgsLenAtDash():]
			}

			if !matrixMode {
				// Single version run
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
				if err := env.Up(ctx, e.projectPath); err != nil {
					log.ClassifyError(err)
					return err
				}
				defer env.Down(context.Background()) //nolint:errcheck
				return env.RunTests(ctx, e.projectPath, bustedArgs)
			}

			// Matrix run
			var kvs []*versions.KongVersion
			if len(e.cfg.Matrix.GatewayVersions) > 0 {
				for _, v := range e.cfg.Matrix.GatewayVersions {
					kv, err := e.registry.Resolve(v)
					if err != nil {
						return err
					}
					kvs = append(kvs, kv)
				}
			} else {
				kvs = e.registry.InRange(e.cfg.Compatibility.MinVersion, e.cfg.Compatibility.MaxVersion)
				if len(kvs) == 0 {
					kvs = e.registry.All()
				}
			}

			concurrency := e.cfg.Matrix.Concurrency
			if concurrency <= 0 {
				concurrency = 4
			}

			versionNames := make([]string, len(kvs))
			for i, kv := range kvs {
				versionNames[i] = kv.Version
			}
			log.Info("Matrix test",
				"versions", strings.Join(versionNames, ", "),
				"concurrency", concurrency,
				"mode", mode)

			ctx, cancel := sigctx()
			defer cancel()

			sem := make(chan struct{}, concurrency)
			results := make([]log.MatrixResult, len(kvs))
			var wg sync.WaitGroup

			for i, kv := range kvs {
				i, kv := i, kv
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()

					start := time.Now()
					res := log.MatrixResult{Version: kv.Version, DB: "postgres"}

					env, err := e.makeEnv(kv)
					if err != nil {
						res.Err = err
						results[i] = res
						return
					}
					if err := env.Up(ctx, e.projectPath); err != nil {
						res.Err = err
						results[i] = res
						return
					}
					defer env.Down(context.Background()) //nolint:errcheck

					if err := env.RunTests(ctx, e.projectPath, bustedArgs); err != nil {
						res.Err = err
						res.Failed = 1
					} else {
						res.Passed = 1
					}
					res.Elapsed = time.Since(start)
					results[i] = res
				}()
			}
			log.PrintMatrixSummary(results)

			for _, r := range results {
				if r.Err != nil || r.Failed > 0 {
					os.Exit(1)
				}
			}
			return nil
		},
	}
	run.Flags().BoolVar(&matrixMode, "matrix", false, "Run concurrently across all compatible Kong versions")
	run.Flags().StringVar(&mode, "mode", "parallel", "parallel or serial")
	matrix.AddCommand(run)
	return matrix
}
