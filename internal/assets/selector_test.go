package assets

import "testing"

func TestSelectorKeepsTopLevelEntries(t *testing.T) {
	s := DefaultSelector()
	cases := []struct {
		name string
		keep bool
	}{
		{"Makefile", true},
		{"bin/busted", true},
		{"spec/helpers.lua", true},
		{"spec-ee/helpers_ee.lua", true},
		{"docs/README.md", false},
		{"t/01-foo.t", false},
		{"", false},
	}
	for _, c := range cases {
		if got := s.Keep(c.name); got != c.keep {
			t.Errorf("Keep(%q) = %v, want %v", c.name, got, c.keep)
		}
	}
}

func TestSelectorSkipsNumberedSpecDirs(t *testing.T) {
	s := DefaultSelector()
	skipped := []string{
		"spec/01-unit/foo.lua",
		"spec/02-integration/bar.lua",
		"spec-ee/03-plugins/baz.lua",
	}
	for _, p := range skipped {
		if s.Keep(p) {
			t.Errorf("Keep(%q) = true, want skipped", p)
		}
	}
}

func TestSelectorSkipsKongAPITests(t *testing.T) {
	s := DefaultSelector()
	if s.Keep("spec-ee/kong-api-tests/foo.lua") {
		t.Error("expected spec-ee/kong-api-tests/ to be skipped")
	}
}

func TestSelectorKeepsCuratedSpecHelpers(t *testing.T) {
	s := DefaultSelector()
	wanted := []string{
		"spec/helpers.lua",
		"spec/fixtures/kong.yml",
		"spec/kong_tests.conf",
		"spec-ee/helpers_ee.lua",
		"spec-ee/fixtures/foo.lua",
	}
	for _, p := range wanted {
		if !s.Keep(p) {
			t.Errorf("Keep(%q) = false, want kept", p)
		}
	}
}

func TestSelectorDisabledFiltersKeepNumbered(t *testing.T) {
	s := Selector{}
	if !s.Keep("spec/01-unit/foo.lua") {
		t.Error("plain selector should keep numbered specs")
	}
	if !s.Keep("spec-ee/kong-api-tests/foo.lua") {
		t.Error("plain selector should keep kong-api-tests")
	}
}

func TestNormalizeStripsLeadingMarkers(t *testing.T) {
	if got := Normalize("./spec/helpers.lua"); got != "spec/helpers.lua" {
		t.Errorf("Normalize(./...) = %q", got)
	}
	if got := Normalize("/spec/helpers.lua"); got != "spec/helpers.lua" {
		t.Errorf("Normalize(/...) = %q", got)
	}
}

func TestFirstSegmentUnder(t *testing.T) {
	first, ok := firstSegmentUnder("spec/01-unit/foo.lua", "spec/")
	if !ok || first != "01-unit" {
		t.Errorf("got (%q, %v), want (01-unit, true)", first, ok)
	}
	if _, ok := firstSegmentUnder("docs/", "spec/"); ok {
		t.Error("expected no match")
	}
}
