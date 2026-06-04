package matrix

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunResultsInOrder(t *testing.T) {
	versions := []string{"3.7.0", "3.8.0", "3.9.0"}
	fns := make([]RunFunc, len(versions))
	for i, v := range versions {
		fns[i] = func(_ context.Context) Result {
			return Result{Version: v, Passed: 1}
		}
	}
	results := Run(context.Background(), 2, fns)
	if len(results) != 3 {
		t.Fatalf("got %d results, want 3", len(results))
	}
	for i, v := range versions {
		if results[i].Version != v {
			t.Errorf("results[%d].Version = %q, want %q", i, results[i].Version, v)
		}
	}
}

func TestRunConcurrencyLimit(t *testing.T) {
	var active, maxActive int64
	n := 10
	fns := make([]RunFunc, n)
	for i := range n {
		fns[i] = func(_ context.Context) Result {
			cur := atomic.AddInt64(&active, 1)
			for {
				m := atomic.LoadInt64(&maxActive)
				if cur <= m || atomic.CompareAndSwapInt64(&maxActive, m, cur) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			atomic.AddInt64(&active, -1)
			return Result{Passed: 1}
		}
	}
	Run(context.Background(), 3, fns)
	if maxActive > 3 {
		t.Errorf("maxActive = %d, want <= 3", maxActive)
	}
}

func TestAnyFailed(t *testing.T) {
	if AnyFailed(nil) {
		t.Error("nil results: want false")
	}
	if AnyFailed([]Result{{Passed: 1}, {Passed: 1}}) {
		t.Error("all passed: want false")
	}
	if !AnyFailed([]Result{{Passed: 1}, {Err: errors.New("oops")}}) {
		t.Error("one error: want true")
	}
	if !AnyFailed([]Result{{Passed: 1}, {Failed: 1}}) {
		t.Error("one failed: want true")
	}
}

func TestRunEmpty(t *testing.T) {
	results := Run(context.Background(), 4, nil)
	if len(results) != 0 {
		t.Errorf("empty fns: got %d results, want 0", len(results))
	}
}

func TestRunDefaultConcurrency(t *testing.T) {
	fns := []RunFunc{
		func(_ context.Context) Result { return Result{Passed: 1} },
	}
	results := Run(context.Background(), 0, fns)
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1", len(results))
	}
	if results[0].Passed != 1 {
		t.Errorf("Passed = %d, want 1", results[0].Passed)
	}
}
