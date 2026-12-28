package flp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPackAndInspectAllCompressions(t *testing.T) {
	tmp := t.TempDir()
	pkgDir := filepath.Join(tmp, "pkg")
	if err := os.MkdirAll(filepath.Join(pkgDir, "usr", "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pkgDir, "etc", "skel"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "usr", "bin", "hello"), []byte("#!/bin/sh\necho hi\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "etc", "skel", ".bashrc"), []byte("export PATH=/usr/bin\n"), 0644); err != nil {
		t.Fatal(err)
	}

	for _, comp := range []string{CompZstd, CompGzip, CompXZ, CompNone} {
		t.Run(comp, func(t *testing.T) {
			outFlp := filepath.Join(tmp, "hello-"+comp+".flp")
			meta := &Meta{
				Name:      "hello",
				Version:   "1.0.0",
				Release:   1,
				Arch:      "x86_64",
				MultiArch: "none",
				Impact:    "none",
			}
			count, err := PackWithCompression(pkgDir, meta, "", outFlp, comp)
			if err != nil {
				t.Fatalf("Pack (%s) failed: %v", comp, err)
			}
			gotMeta, manifestCount, err := Inspect(outFlp)
			if err != nil {
				t.Fatalf("Inspect (%s) failed: %v", comp, err)
			}
			if gotMeta.MetaVersion != 2 || gotMeta.Name != "hello" || gotMeta.InstallSize == 0 {
				t.Fatalf("unexpected meta (%s): %+v", comp, gotMeta)
			}
			if manifestCount != count {
				t.Fatalf("manifest count mismatch (%s): got %d, want %d", comp, manifestCount, count)
			}
		})
	}
}

func TestNormalizeBuildOwnership(t *testing.T) {
	// Unprivileged build user UID/GID must normalize to root:root (0:0).
	uid, gid := normalizeBuildOwnership(1000, 1000, 1000, 1000)
	if uid != 0 || gid != 0 {
		t.Fatalf("expected 0:0 for unprivileged build user, got %d:%d", uid, gid)
	}
	// Root build preserves intentional non-zero ownership.
	uid, gid = normalizeBuildOwnership(7, 7, 0, 0)
	if uid != 7 || gid != 7 {
		t.Fatalf("expected 7:7 preserved for root build, got %d:%d", uid, gid)
	}
}
