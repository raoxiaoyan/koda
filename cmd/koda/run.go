package main

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/app"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/matrix"
	"github.com/kong/koda/internal/versions"
)

type matrixRunner struct {
	env  *env
	args []string
}

func (r matrixRunner) RunVersion(ctx context.Context, kv *versions.KongVersion) matrix.Result {
	start := time.Now()
	result := matrix.Result{Version: kv.Version, DB: "postgres"}

	env, err := r.env.makeEnv(kv)
	if err != nil {
		result.Err = err
		return result
	}
	if err := env.Up(ctx, r.env.projectPath); err != nil {
		result.Err = err
		return result
	}
	defer env.Down(context.Background()) //nolint:errcheck

	if err := env.Operations().RunTests(ctx, r.env.projectPath, r.args); err != nil {
		result.Err = err
		result.Failed = 1
	} else {
		result.Passed = 1
	}
	result.Elapsed = time.Since(start)
	return result
}

func toLogMatrixResults(results []matrix.Result) []log.MatrixResult {
	converted := make([]log.MatrixResult, len(results))
	for i, result := range results {
		converted[i] = log.MatrixResult{
			Version: result.Version,
			DB:      result.DB,
			Passed:  result.Passed,
			Failed:  result.Failed,
			Elapsed: result.Elapsed,
			Err:     result.Err,
		}
	}
	return converted
}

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
				if _, err := env.Images().EnsureTestImage(ctx); err != nil {
					log.ClassifyError(err)
					return err
				}
			}

			if err := env.Operations().RunTests(ctx, plan.Runtime.ProjectRoot, plan.BustedArgs); err != nil {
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
	matrixCmd := &cobra.Command{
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
				return env.Operations().RunTests(ctx, e.projectPath, bustedArgs)
			}

			// Matrix run
			kvs, err := matrix.ResolveVersions(e.cfg, e.registry)
			if err != nil {
				return err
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

			coordinator := matrix.Coordinator{Concurrency: concurrency, Runner: matrixRunner{env: e, args: bustedArgs}}
			results := coordinator.Run(ctx, kvs)
			log.PrintMatrixSummary(toLogMatrixResults(results))

			if matrix.HasFailures(results) {
				os.Exit(1)
			}
			return nil
		},
	}
	run.Flags().BoolVar(&matrixMode, "matrix", false, "Run concurrently across all compatible Kong versions")
	run.Flags().StringVar(&mode, "mode", "parallel", "parallel or serial")
	matrixCmd.AddCommand(run)
	return matrixCmd
}
