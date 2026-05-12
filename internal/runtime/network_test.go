package runtime

import (
	"strings"
	"testing"

	"github.com/kong/koda/internal/buildinfo"
)

func TestNewNamespaceEmbedsBuildSpecEditionAndHash(t *testing.T) {
	ns := NewNamespace("/tmp/plugin", "oss", "3.9.0")
	want := "koda-" + buildinfo.BuildSpec + "-b1e11c1f-ce-3.9.0"
	if ns.Base != want {
		t.Errorf("namespace base = %q, want %q", ns.Base, want)
	}
}

func TestNewNamespaceDistinguishesEditions(t *testing.T) {
	oss := NewNamespace("/tmp/plugin", "oss", "3.9.0")
	ee := NewNamespace("/tmp/plugin", "enterprise", "3.9.0.0")
	if oss.Base == ee.Base {
		t.Fatalf("OSS and EE namespaces collided: %q", oss.Base)
	}
	if !strings.Contains(oss.Base, "-ce-") {
		t.Errorf("OSS namespace missing -ce- segment: %q", oss.Base)
	}
	if !strings.Contains(ee.Base, "-ee-") {
		t.Errorf("EE namespace missing -ee- segment: %q", ee.Base)
	}
}

func TestNewNamespaceDistinguishesProjects(t *testing.T) {
	a := NewNamespace("/tmp/plugin-a", "oss", "3.9.0")
	b := NewNamespace("/tmp/plugin-b", "oss", "3.9.0")
	if a.Base == b.Base {
		t.Fatalf("namespaces for different projects collided: %q", a.Base)
	}
}

func TestNewNamespaceStartsWithBuildSpecPrefix(t *testing.T) {
	ns := NewNamespace("/tmp/plugin", "oss", "3.9.0")
	if !strings.HasPrefix(ns.Base, NamespacePrefix()) {
		t.Errorf("namespace %q does not start with %q", ns.Base, NamespacePrefix())
	}
}

func TestNewNamespaceSanitisesKongVersion(t *testing.T) {
	ns := NewNamespace("/tmp/plugin", "oss", "3.9.0+nightly/foo")
	if strings.ContainsAny(ns.Base, "+/") {
		t.Errorf("namespace %q must not contain docker-invalid chars", ns.Base)
	}
}
