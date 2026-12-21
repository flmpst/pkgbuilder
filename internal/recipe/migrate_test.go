package recipe

import (
	"strings"
	"testing"
)

func TestParseLegacyPKGMETA(t *testing.T) {
	legacy := `
NAME = "pkgbuilder"
VERSION = "1.0.0"
ARCH = "x86_64"
DEPEND = {"glibc": ">=2.40"}
BREAK = {}
SOURCE = [
    "git+https://github.com/flmpst/pkgbuilder",
]
PREPARE = [
    "cp main.py src"
]
BUILD = [
    "make -j4",
]
DESCRIPTION = "包构建器"
LICENSE = "MIT, Apache-2.0"
BUILDER = "tzdtwsj"
HOMEPAGE = "https://github.com/flmpst/pkgbuilder"
`
	r, warnings, err := ParseLegacyPKGMETA(legacy)
	if err != nil {
		t.Fatalf("ParseLegacyPKGMETA error: %v", err)
	}
	if r.Package.Name != "pkgbuilder" || r.Package.Version != "1.0.0" || r.Package.Arch != "x86_64" {
		t.Fatalf("unexpected package header: %+v", r.Package)
	}
	if len(r.Package.Licenses) != 2 || r.Package.Licenses[0] != "MIT" {
		t.Fatalf("expected 2 licenses, got %v", r.Package.Licenses)
	}
	if len(r.Depends.Run) != 1 || r.Depends.Run[0] != "glibc>=2.40" {
		t.Fatalf("unexpected depends: %v", r.Depends.Run)
	}
	if len(r.Sources) != 1 || r.Sources[0].URL != "git+https://github.com/flmpst/pkgbuilder" {
		t.Fatalf("unexpected sources: %+v", r.Sources)
	}
	if len(warnings) == 0 {
		t.Fatalf("expected migration warning for legacy BUILD commands")
	}
	tomlOut, err := RenderTOML(r)
	if err != nil {
		t.Fatalf("RenderTOML error: %v", err)
	}
	if !strings.Contains(tomlOut, `name = "pkgbuilder"`) {
		t.Fatalf("rendered TOML missing package name:\n%s", tomlOut)
	}
}
