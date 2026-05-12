package runtime

import (
	"testing"

	"github.com/kong/koda/internal/buildinfo"
)

func TestIsLegacyKodaImageTag(t *testing.T) {
	current := NamespacePrefix() // e.g. "koda-b1-"
	cases := map[string]bool{
		"koda/kong:3.9.0-test":                                 true,
		"koda/kong-gateway:3.9.0.0-test":                       true,
		"koda-old-ce:3.9.0":                                    true, // unknown legacy spec
		"koda-" + buildinfo.BuildSpec + "-ce:3.9.0":            false,
		"koda-" + buildinfo.BuildSpec + "-ee:3.9.1.0":          false,
		"kong/kong:3.9.0":                                      false,
		"postgres:13":                                          false,
		"koda/something-other":                                 false, // missing -test suffix
		"koda/kong-gateway:3.9.0":                              false, // missing -test suffix
	}
	for tag, want := range cases {
		if got := isLegacyKodaImageTag(tag, current); got != want {
			t.Errorf("isLegacyKodaImageTag(%q) = %v, want %v", tag, got, want)
		}
	}
}
