package app

import (
	"context"
	"fmt"
	"time"

	"github.com/kong/koda/internal/matrix"
	"github.com/kong/koda/internal/versions"
)

// MatrixExecutionPlan holds the pre-resolved version list for a concurrent
// multi-version test run.
type MatrixExecutionPlan struct {
	Config   ResolvedConfig
	Versions []*versions.KongVersion
	appCtx   *Context
}

// PrepareMatrix resolves the version list from config (explicit list or
// compatibility range) and returns a plan ready to execute.
func (c *Context) PrepareMatrix(ctx context.Context) (MatrixExecutionPlan, error) {
	plan := MatrixExecutionPlan{
		Config: c.Config,
		appCtx: c,
	}

	if len(c.Config.Matrix.GatewayVersions) > 0 {
		for _, v := range c.Config.Matrix.GatewayVersions {
			kv, err := c.Registry().Resolve(v)
			if err != nil {
				return plan, fmt.Errorf("resolving matrix version %q: %w", v, err)
			}
			plan.Versions = append(plan.Versions, kv)
		}
		return plan, nil
	}

	kvs := c.Registry().InRange(c.Config.Compatibility.MinVersion, c.Config.Compatibility.MaxVersion)
	if len(kvs) == 0 {
		kvs = c.Registry().All()
	}
	plan.Versions = kvs
	return plan, nil
}

// Execute runs Up → RunTests → Down concurrently for each version.
// Results are returned in the same order as Versions.
func (p MatrixExecutionPlan) Execute(ctx context.Context, bustedArgs []string) []matrix.Result {
	concurrency := p.Config.Matrix.Concurrency
	if concurrency <= 0 {
		concurrency = 4
	}

	fns := make([]matrix.RunFunc, len(p.Versions))
	for i, kv := range p.Versions {
		fns[i] = func(ctx context.Context) matrix.Result {
			start := time.Now()
			res := matrix.Result{Version: kv.Version, DB: "postgres"}

			plan, err := p.appCtx.PrepareRun(ctx, kv)
			if err != nil {
				res.Err = err
				return res
			}
			if err := plan.Up(ctx); err != nil {
				res.Err = err
				return res
			}
			defer plan.Down(context.Background()) //nolint:errcheck

			if err := plan.RunTests(ctx, bustedArgs); err != nil {
				res.Err = err
				res.Failed = 1
			} else {
				res.Passed = 1
			}
			res.Elapsed = time.Since(start)
			return res
		}
	}

	return matrix.Run(ctx, concurrency, fns)
}
