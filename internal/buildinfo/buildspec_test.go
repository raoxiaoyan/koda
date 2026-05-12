package buildinfo

import "testing"

func TestBuildSpecIsNonEmpty(t *testing.T) {
	if BuildSpec == "" {
		t.Fatal("BuildSpec must not be empty — it is part of the image/container naming scheme")
	}
}

func TestEditionTagMapsEnterpriseToEE(t *testing.T) {
	cases := map[string]string{
		"enterprise": "ee",
		"Enterprise": "ee",
		"ee":         "ee",
		"oss":        "ce",
		"":           "ce",
		"unknown":    "ce",
	}
	for in, want := range cases {
		if got := EditionTag(in); got != want {
			t.Errorf("EditionTag(%q) = %q, want %q", in, got, want)
		}
	}
}
