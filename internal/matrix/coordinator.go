package matrix

import (
	"context"
	"sync"
	"time"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

type VersionRegistry interface {
	Resolve(spec string) (*versions.KongVersion, error)
	InRange(minVersion, maxVersion string) []*versions.KongVersion
	All() []*versions.KongVersion
}

type Result struct {
	Version string
	DB      string
	Passed  int
	Failed  int
	Elapsed time.Duration
	Err     error
}

type Runner interface {
	RunVersion(ctx context.Context, version *versions.KongVersion) Result
}

type Coordinator struct {
	Concurrency int
	Runner      Runner
}

func ResolveVersions(cfg *config.ProjectConfig, registry VersionRegistry) ([]*versions.KongVersion, error) {
	if len(cfg.Matrix.GatewayVersions) > 0 {
		resolved := make([]*versions.KongVersion, 0, len(cfg.Matrix.GatewayVersions))
		for _, version := range cfg.Matrix.GatewayVersions {
			kv, err := registry.Resolve(version)
			if err != nil {
				return nil, err
			}
			resolved = append(resolved, kv)
		}
		return resolved, nil
	}

	resolved := registry.InRange(cfg.Compatibility.MinVersion, cfg.Compatibility.MaxVersion)
	if len(resolved) > 0 {
		return resolved, nil
	}
	return registry.All(), nil
}

func (c Coordinator) Run(ctx context.Context, versions []*versions.KongVersion) []Result {
	concurrency := c.Concurrency
	if concurrency <= 0 {
		concurrency = 4
	}

	results := make([]Result, len(versions))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	for i, version := range versions {
		i, version := i, version
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = c.Runner.RunVersion(ctx, version)
		}()
	}

	wg.Wait()
	return results
}

func HasFailures(results []Result) bool {
	for _, result := range results {
		if result.Err != nil || result.Failed > 0 {
			return true
		}
	}
	return false
}
