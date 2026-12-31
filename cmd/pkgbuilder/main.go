package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/flmpst/pkgbuilder/internal/builder"
	"github.com/flmpst/pkgbuilder/internal/flp"
	"github.com/flmpst/pkgbuilder/internal/recipe"
)

const version = "2.0.0"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "build", "b":
		os.Exit(cmdBuild(os.Args[2:]))
	case "pack":
		os.Exit(cmdPack(os.Args[2:]))
	case "lint":
		os.Exit(cmdLint(os.Args[2:]))
	case "inspect":
		os.Exit(cmdInspect(os.Args[2:]))
	case "migrate":
		os.Exit(cmdMigrate(os.Args[2:]))
	case "init":
		os.Exit(cmdInit(os.Args[2:]))
	case "-v", "--version", "version":
		fmt.Printf("pkgbuilder %s (FMPM v2)\n", version)
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", os.Args[1])
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `pkgbuilder - FMPM v2 Package Builder (FlmpLinux)

Usage:
  pkgbuilder <command> [options] [args]

Commands:
  build, b   Build .flp v2 package(s) from recipe.toml
  pack       Pack an existing staged pkgdir into .flp v2 archive(s)
  lint       Validate recipe.toml without building
  inspect    Read .FLP/meta.json from an existing .flp archive
  migrate    Convert legacy Python-style PKGMETA to recipe.toml
  init       Generate a starter recipe.toml template
  version    Show version

Run 'pkgbuilder <command> -h' for command-specific options.`)
}

func cmdBuild(args []string) int {
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	arch := fs.String("arch", "", "Target architecture (default: package.arch)")
	allArch := fs.Bool("all-arch", false, "Build all architectures declared in recipe.toml")
	outDir := fs.String("o", ".", "Output directory for .flp packages")
	cacheDir := fs.String("cache", defaultCacheDir(), "Source download cache directory")
	jobs := fs.Int("j", 0, "Parallel build jobs (default: CPU count)")
	compression := fs.String("compression", "zstd", "Archive compression: zstd, gzip, xz, none")
	noStrip := fs.Bool("no-strip", false, "Disable binary stripping")
	runCheck := fs.Bool("check", false, "Run optional [build].check phase")
	keepWork := fs.Bool("keep-work", false, "Keep temporary work directory for debugging")
	allowRoot := fs.Bool("allow-root", false, "Allow running pkgbuilder as root (not recommended)")
	_ = fs.Parse(args)

	if os.Geteuid() == 0 && !*allowRoot {
		fmt.Fprintln(os.Stderr, "error: refusing to run pkgbuilder as root (use a normal user or pass --allow-root)")
		return 1
	}

	recipePath := "recipe.toml"
	if fs.NArg() > 0 {
		recipePath = fs.Arg(0)
	}

	r, err := recipe.Load(recipePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	arches := []string{*arch}
	if *allArch {
		arches = r.TargetArches()
	}

	for _, a := range arches {
		res, err := builder.Build(r, builder.Options{
			Arch:        a,
			OutDir:      *outDir,
			CacheDir:    *cacheDir,
			Jobs:        *jobs,
			Compression: *compression,
			NoStrip:     *noStrip,
			RunCheck:    *runCheck,
			KeepWorkDir: *keepWork,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "build failed (%s): %v\n", a, err)
			return 1
		}
		for _, w := range res.Warnings {
			fmt.Fprintf(os.Stderr, "warning: %s\n", w)
		}
		fmt.Printf("==> Created %s (%d files, install_size=%d bytes)\n",
			res.OutputPath, res.FileCount, res.InstallSize)
		for _, sub := range res.Subpackages {
			for _, w := range sub.Warnings {
				fmt.Fprintf(os.Stderr, "warning: %s\n", w)
			}
			fmt.Printf("==> Created %s (%d files, install_size=%d bytes)\n",
				sub.OutputPath, sub.FileCount, sub.InstallSize)
		}
	}
	return 0
}

func cmdLint(args []string) int {
	fs := flag.NewFlagSet("lint", flag.ExitOnError)
	_ = fs.Parse(args)
	recipePath := "recipe.toml"
	if fs.NArg() > 0 {
		recipePath = fs.Arg(0)
	}
	r, err := recipe.Load(recipePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lint failed: %v\n", err)
		return 1
	}
	fmt.Printf("OK: %s %s-%d (arches: %v, splits: %v, multi_arch=%s, impact=%s)\n",
		r.Package.Name, r.Package.Version, r.Package.Release,
		r.TargetArches(), r.SplitNames(), r.Package.MultiArch, r.Package.Impact)
	return 0
}

func cmdInspect(args []string) int {
	fs := flag.NewFlagSet("inspect", flag.ExitOnError)
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: pkgbuilder inspect <file.flp>")
		return 1
	}
	meta, fileCount, err := flp.Inspect(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	raw, _ := json.MarshalIndent(meta, "", "  ")
	fmt.Println(string(raw))
	fmt.Printf("# files in manifest: %d\n", fileCount)
	return 0
}

func cmdMigrate(args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	outPath := fs.String("o", "recipe.toml", "Output recipe.toml path (use '-' for stdout)")
	_ = fs.Parse(args)
	inPath := "PKGMETA"
	if fs.NArg() > 0 {
		inPath = fs.Arg(0)
	}

	r, warnings, err := recipe.MigrateLegacyPKGMETA(inPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate failed: %v\n", err)
		return 1
	}
	out, err := recipe.RenderTOML(r)
	if err != nil {
		fmt.Fprintf(os.Stderr, "render toml failed: %v\n", err)
		return 1
	}

	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}

	if *outPath == "-" {
		fmt.Print(out)
		return 0
	}
	if err := os.WriteFile(*outPath, []byte(out), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "write %s: %v\n", *outPath, err)
		return 1
	}
	fmt.Printf("migrated %s -> %s\n", inPath, *outPath)
	return 0
}

func cmdInit(args []string) int {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	name := fs.String("name", "example", "Package name")
	ver := fs.String("version", "1.0.0", "Package version")
	outPath := fs.String("o", "recipe.toml", "Output path")
	_ = fs.Parse(args)

	tmpl := fmt.Sprintf(`[package]
name = %q
version = %q
release = 1
description = ""
homepage = ""
licenses = ["MIT"]
tags = []
multi_arch = "none"
impact = "none"

[[sources]]
url = "https://example.com/%s-%s.tar.xz"
sha256 = ""

[depends]
build = []
run = []

[build]
system = "autotools"
out_of_tree = true
`, *name, *ver, *name, *ver)

	if err := os.WriteFile(*outPath, []byte(tmpl), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	fmt.Printf("created %s\n", *outPath)
	return 0
}

func defaultCacheDir() string {
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" {
		return filepath.Join(xdg, "pkgbuilder")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".cache", "pkgbuilder")
}

func cmdPack(args []string) int {
	fs := flag.NewFlagSet("pack", flag.ExitOnError)
	pkgDir := fs.String("pkgdir", "", "Staged package root directory (required)")
	arch := fs.String("arch", "", "Target architecture (default: package.arch)")
	outDir := fs.String("o", ".", "Output directory for .flp packages")
	compression := fs.String("compression", "zstd", "Archive compression: zstd, gzip, xz, none")
	noStrip := fs.Bool("no-strip", false, "Disable binary stripping")
	allowRoot := fs.Bool("allow-root", false, "Allow running pkgbuilder pack as root")
	_ = fs.Parse(args)

	if os.Geteuid() == 0 && !*allowRoot {
		fmt.Fprintln(os.Stderr, "error: refusing to run pkgbuilder pack as root (pass --allow-root inside CI/containers)")
		return 1
	}
	if *pkgDir == "" {
		fmt.Fprintln(os.Stderr, "error: --pkgdir is required")
		return 1
	}

	recipePath := "recipe.toml"
	if fs.NArg() > 0 {
		recipePath = fs.Arg(0)
	}
	r, err := recipe.Load(recipePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	res, err := builder.PackOnly(r, *pkgDir, builder.Options{
		Arch:        *arch,
		OutDir:      *outDir,
		Compression: *compression,
		NoStrip:     *noStrip,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "pack failed: %v\n", err)
		return 1
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	fmt.Printf("==> Created %s (%d files, install_size=%d bytes)\n",
		res.OutputPath, res.FileCount, res.InstallSize)
	for _, sub := range res.Subpackages {
		for _, w := range sub.Warnings {
			fmt.Fprintf(os.Stderr, "warning: %s\n", w)
		}
		fmt.Printf("==> Created %s (%d files, install_size=%d bytes)\n",
			sub.OutputPath, sub.FileCount, sub.InstallSize)
	}
	return 0
}
