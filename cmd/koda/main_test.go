package main

import "testing"

func TestInferEditionFromVersionSpec(t *testing.T) {
	tests := []struct {
		name    string
		spec    string
		edition string
	}{
		{name: "three-part exact is oss", spec: "3.9.0", edition: "oss"},
		{name: "three-part wildcard is oss", spec: "3.9.x", edition: "oss"},
		{name: "four-part exact is enterprise", spec: "3.9.1.2", edition: "enterprise"},
		{name: "four-part wildcard is enterprise", spec: "3.9.1.x", edition: "enterprise"},
		{name: "dev is oss", spec: "dev", edition: "oss"},
		{name: "dev-ee is enterprise", spec: "dev-ee", edition: "enterprise"},
		{name: "latest defaults to oss", spec: "latest", edition: "oss"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := inferEditionFromVersionSpec(test.spec); got != test.edition {
				t.Fatalf("expected %q for %q, got %q", test.edition, test.spec, got)
			}
		})
	}
}
