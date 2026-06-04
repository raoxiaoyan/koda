package matrix

import (
	"context"
	"sync"
	"time"
)

// Result holds the outcome of running tests for one matrix version.
type Result struct {
	Version string
	DB      string
	Passed  int
	Failed  int
	Err     error
	Elapsed time.Duration
}

// RunFunc is called once per version. It captures all version-specific state
// in its closure so Run stays agnostic of the app and runtime layers.
type RunFunc func(ctx context.Context) Result

// Run executes each fn concurrently, capped at concurrency goroutines.
// Results are returned in the same order as fns. concurrency <= 0 defaults to 4.
func Run(ctx context.Context, concurrency int, fns []RunFunc) []Result {
	if concurrency <= 0 {
		concurrency = 4
	}
	results := make([]Result, len(fns))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Add(1)
		go func(i int, fn RunFunc) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = fn(ctx)
		}(i, fn)
	}
	wg.Wait()
	return results
}

// AnyFailed returns true when at least one result has a non-nil Err or Failed > 0.
func AnyFailed(results []Result) bool {
	for _, r := range results {
		if r.Err != nil || r.Failed > 0 {
			return true
		}
	}
	return false
}
