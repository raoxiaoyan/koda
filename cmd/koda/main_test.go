package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type stubBuildAssetsValidator struct {
	called bool
	err    error
}

func (s *stubBuildAssetsValidator) PrepareAssets(_ context.Context) error {
	s.called = true
	return s.err
}

func TestValidateAssetsForBuildCallsPrepareAssets(t *testing.T) {
	stub := &stubBuildAssetsValidator{}
	if err := validateAssetsForBuild(context.Background(), stub); err != nil {
		t.Fatalf("validateAssetsForBuild: %v", err)
	}
	if !stub.called {
		t.Fatal("expected PrepareAssets to be called")
	}
}

func TestValidateAssetsForBuildWrapsError(t *testing.T) {
	stub := &stubBuildAssetsValidator{err: errors.New("download kong-pongo 3.9.1.x: status 404 Not Found")}
	err := validateAssetsForBuild(context.Background(), stub)
	if err == nil {
		t.Fatal("expected validateAssetsForBuild to fail")
	}
	if !strings.Contains(err.Error(), "validating test assets") {
		t.Fatalf("expected wrapped error, got %v", err)
	}
}
