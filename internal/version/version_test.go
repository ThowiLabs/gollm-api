package version

import "testing"

func TestString(t *testing.T) {
	old := Version
	defer func() { Version = old }()
	Version = "dev"
	if String() != "dev" {
		t.Fatalf("dev: %q", String())
	}
	Version = "0.1.0"
	if String() != "v0.1.0" {
		t.Fatalf("release: %q", String())
	}
}
