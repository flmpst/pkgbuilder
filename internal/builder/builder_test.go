package builder

import (
	"os"
	"path/filepath"
	"testing"

	"codeberg.org/flmp/pkgbuilder/internal/flp"
	"codeberg.org/flmp/pkgbuilder/internal/recipe"
)

func TestSplitPackagesAndMultiArch(t *testing.T) {
	tmp := t.TempDir()
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}

	recipePath := filepath.Join(tmp, "recipe.toml")
	recipeContent := `
[package]
name = "demo"
version = "1.2.3"
release = 2
arch = "x86_64"
description = "Demo package with splits"
multi_arch = "same"

[build]
system = "custom"
auto_elf_deps = false
strip = false
install = """
mkdir -p "$PKGDIR/usr/bin" "$PKGDIR$LIBDIR/pkgconfig" "$PKGDIR/usr/include/demo" "$PKGDIR/usr/share/doc/demo"
printf '#!/bin/sh\necho hi\n' > "$PKGDIR/usr/bin/demo"
chmod 755 "$PKGDIR/usr/bin/demo"
printf 'libdata' > "$PKGDIR$LIBDIR/libdemo.so.1"
ln -s libdemo.so.1 "$PKGDIR$LIBDIR/libdemo.so"
printf 'Name: demo\n' > "$PKGDIR$LIBDIR/pkgconfig/demo.pc"
printf '#define DEMO 1\n' > "$PKGDIR/usr/include/demo/demo.h"
printf 'Demo manual\n' > "$PKGDIR/usr/share/doc/demo/README"
"""

[arch.i386]
libdir = "/usr/lib32"
strip_non_lib = true

[split.demo-dev]
description = "Demo development files"
depends = ["$PKGNAME=$PKGVER-$PKGREL"]
files = [
  "/usr/include/**",
  "$LIBDIR/pkgconfig/**",
  "$LIBDIR/*.so",
]

[split.demo-doc]
description = "Demo documentation"
multi_arch = "foreign"
files = [
  "/usr/share/doc/**",
]
`
	if err := os.WriteFile(recipePath, []byte(recipeContent), 0644); err != nil {
		t.Fatal(err)
	}

	r, err := recipe.Load(recipePath)
	if err != nil {
		t.Fatalf("load recipe: %v", err)
	}

	res64, err := Build(r, Options{
		Arch:        "x86_64",
		OutDir:      outDir,
		Compression: "zstd",
	})
	if err != nil {
		t.Fatalf("build x86_64: %v", err)
	}

	if len(res64.Subpackages) != 2 {
		t.Fatalf("expected 2 subpackages on x86_64, got %d", len(res64.Subpackages))
	}

	// Main package: usr, usr/bin, usr/bin/demo, usr/lib, usr/lib/libdemo.so.1 (5 entries)
	mainMeta, mainCount, err := flp.Inspect(res64.OutputPath)
	if err != nil {
		t.Fatalf("inspect main: %v", err)
	}
	if mainMeta.Name != "demo" || mainCount != 5 {
		t.Fatalf("unexpected main pkg: name=%s count=%d", mainMeta.Name, mainCount)
	}

	// demo-dev: usr, usr/include, usr/include/demo, usr/include/demo/demo.h, usr/lib, usr/lib/libdemo.so, usr/lib/pkgconfig, usr/lib/pkgconfig/demo.pc (8 entries)
	devMeta, devCount, err := flp.Inspect(res64.Subpackages[0].OutputPath)
	if err != nil {
		t.Fatalf("inspect demo-dev: %v", err)
	}
	if devMeta.Name != "demo-dev" || devCount != 8 {
		t.Fatalf("unexpected demo-dev: name=%s count=%d", devMeta.Name, devCount)
	}
	if len(devMeta.Depends) != 1 || devMeta.Depends[0] != "demo=1.2.3-2" {
		t.Fatalf("expected expanded depends [demo=1.2.3-2], got %v", devMeta.Depends)
	}

	// demo-doc: usr, usr/share, usr/share/doc, usr/share/doc/demo, usr/share/doc/demo/README (5 entries)
	docMeta, docCount, err := flp.Inspect(res64.Subpackages[1].OutputPath)
	if err != nil {
		t.Fatalf("inspect demo-doc: %v", err)
	}
	if docMeta.Name != "demo-doc" || docCount != 5 || docMeta.MultiArch != "foreign" {
		t.Fatalf("unexpected demo-doc: %+v count=%d", docMeta, docCount)
	}

	// i386 build: StripNonLib removes /usr/bin, /usr/include, /usr/share/doc
	// so demo-doc should be skipped cleanly while demo and demo-dev still build!
	res32, err := Build(r, Options{
		Arch:        "i386",
		OutDir:      outDir,
		Compression: "zstd",
	})
	if err != nil {
		t.Fatalf("build i386: %v", err)
	}
	if len(res32.Subpackages) != 1 {
		t.Fatalf("expected 1 subpackage (demo-dev) on i386, got %d", len(res32.Subpackages))
	}
	// i386 demo-dev: usr, usr/lib32, usr/lib32/libdemo.so, usr/lib32/pkgconfig, usr/lib32/pkgconfig/demo.pc (5 entries)
	dev32Meta, dev32Count, err := flp.Inspect(res32.Subpackages[0].OutputPath)
	if err != nil {
		t.Fatalf("inspect demo-dev i386: %v", err)
	}
	if dev32Meta.Arch != "i386" || dev32Count != 5 {
		t.Fatalf("unexpected i386 demo-dev: arch=%s count=%d", dev32Meta.Arch, dev32Count)
	}
}

func TestSplitConflictError(t *testing.T) {
	tmp := t.TempDir()
	recipePath := filepath.Join(tmp, "recipe.toml")
	recipeContent := `
[package]
name = "dup"
version = "1.0"
arch = "x86_64"

[build]
system = "custom"
auto_elf_deps = false
strip = false
install = """
mkdir -p "$PKGDIR/usr/include" "$PKGDIR/usr/lib"
touch "$PKGDIR/usr/include/a.h" "$PKGDIR/usr/lib/liba.so"
"""

[split.dup-a]
files = ["/usr/include/**"]

[split.dup-b]
files = ["/usr/include/a.h"]
`
	if err := os.WriteFile(recipePath, []byte(recipeContent), 0644); err != nil {
		t.Fatal(err)
	}
	r, err := recipe.Load(recipePath)
	if err != nil {
		t.Fatalf("load recipe: %v", err)
	}
	if _, err := Build(r, Options{OutDir: tmp}); err == nil {
		t.Fatalf("expected split conflict error, got nil")
	}
}
