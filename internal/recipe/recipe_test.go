package recipe

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadPackageRelationsMergedIntoDepends(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "recipe.toml")
	content := `
[package]
name = "ca-certificates"
version = "1.16.1"
provides = ["make-ca", "ssl-certs"]
conflicts = ["old-ca"]
replaces = ["legacy-ca"]

[depends]
run = ["openssl"]
provides = ["ssl-certs", "ca-bundle"]
conflicts = ["other-ca"]
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if want := []string{"ssl-certs", "ca-bundle", "make-ca"}; !reflect.DeepEqual(r.Depends.Provides, want) {
		t.Fatalf("Provides = %v, want %v", r.Depends.Provides, want)
	}
	if want := []string{"other-ca", "old-ca"}; !reflect.DeepEqual(r.Depends.Conflicts, want) {
		t.Fatalf("Conflicts = %v, want %v", r.Depends.Conflicts, want)
	}
	if want := []string{"legacy-ca"}; !reflect.DeepEqual(r.Depends.Replaces, want) {
		t.Fatalf("Replaces = %v, want %v", r.Depends.Replaces, want)
	}
}
