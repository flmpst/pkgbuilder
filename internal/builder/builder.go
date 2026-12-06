package builder

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"codeberg.org/flmp/pkgbuilder/internal/elfscan"
	"codeberg.org/flmp/pkgbuilder/internal/fetch"
	"codeberg.org/flmp/pkgbuilder/internal/flp"
	"codeberg.org/flmp/pkgbuilder/internal/recipe"
)

type Options struct {
	Arch        string
	OutDir      string
	WorkDir     string
	CacheDir    string
	Jobs        int
	Compression string
	NoStrip     bool
	RunCheck    bool
	KeepWorkDir bool
}

type BuildResult struct {
	OutputPath  string
	Arch        string
	FileCount   int
	InstallSize int64
	Warnings    []string
}

var allowedTopLevel = map[string]bool{
	"bin": true, "boot": true, "etc": true, "lib": true, "lib32": true,
	"lib64": true, "opt": true, "sbin": true, "srv": true, "usr": true, "var": true,
}

func Build(r *recipe.Recipe, opts Options) (*BuildResult, error) {
	target := r.ResolveTarget(opts.Arch)
	if opts.Jobs <= 0 {
		opts.Jobs = runtime.NumCPU()
	}
	if opts.OutDir == "" {
		opts.OutDir = "."
	}

	workRoot := opts.WorkDir
	tempWork := false
	if workRoot == "" {
		var err error
		workRoot, err = os.MkdirTemp("", fmt.Sprintf("pkgbuilder-%s-%s-*", r.Package.Name, target.Arch))
		if err != nil {
			return nil, err
		}
		tempWork = true
	}
	if tempWork && !opts.KeepWorkDir {
		defer os.RemoveAll(workRoot)
	}

	srcRoot := filepath.Join(workRoot, "src")
	pkgDir := filepath.Join(workRoot, "pkg")
	if err := os.MkdirAll(srcRoot, 0755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		return nil, err
	}

	fmt.Printf("==> Fetching sources for %s:%s...\n", r.Package.Name, target.Arch)
	if err := fetch.FetchAll(r, srcRoot, opts.CacheDir); err != nil {
		return nil, fmt.Errorf("fetch sources: %w", err)
	}

	srcDir := detectSourceDir(srcRoot, r.Build.Subdir)
	buildDir := srcDir
	if target.OutOfTree {
		buildDir = filepath.Join(workRoot, "build")
		if err := os.MkdirAll(buildDir, 0755); err != nil {
			return nil, err
		}
	}

	env := buildEnv(r, target, srcDir, buildDir, pkgDir, opts.Jobs)

	if err := runPhase("prepare", target.Prepare, srcDir, env); err != nil {
		return nil, err
	}
	if err := runPhase("configure", target.Configure, buildDir, env); err != nil {
		return nil, err
	}
	if err := runPhase("compile", target.Compile, buildDir, env); err != nil {
		return nil, err
	}
	if opts.RunCheck && strings.TrimSpace(target.Check) != "" {
		if err := runPhase("check", target.Check, buildDir, env); err != nil {
			return nil, err
		}
	}
	if err := runPhase("install", target.Install, buildDir, env); err != nil {
		return nil, err
	}

	if target.StripNonLib {
		fmt.Printf("==> Stripping non-library paths for %s multiarch variant...\n", target.Arch)
		for _, rel := range []string{"usr/bin", "usr/sbin", "usr/include", "usr/share", "bin", "sbin"} {
			_ = os.RemoveAll(filepath.Join(pkgDir, rel))
		}
	}

	if target.Strip && !opts.NoStrip {
		stripBinaries(pkgDir)
	}

	depends := append([]string{}, r.Depends.Run...)
	provides := append([]string{}, r.Depends.Provides...)

	if target.AutoELFDeps {
		fmt.Printf("==> Scanning ELF SONAME & symbol versions...\n")
		scanRes, err := elfscan.ScanDir(pkgDir)
		if err != nil {
			return nil, fmt.Errorf("elf scan: %w", err)
		}
		provides = mergeUnique(provides, scanRes.Provides)
		depends = mergeUnique(depends, scanRes.Depends)
	}

	warnings, err := lintPkgDir(pkgDir, r.Package.Backup)
	if err != nil {
		return nil, err
	}

	meta := &flp.Meta{
		MetaVersion: recipe.CurrentMetaVersion,
		Name:        r.Package.Name,
		Version:     r.Package.Version,
		Release:     r.Package.Release,
		Arch:        target.Arch,
		Description: r.Package.Description,
		Homepage:    r.Package.Homepage,
		Licenses:    r.Package.Licenses,
		Tags:        r.Package.Tags,
		Builder:     r.Package.Builder,
		Essential:   r.Package.Essential,
		MultiArch:   r.Package.MultiArch,
		Impact:      r.Package.Impact,
		Depends:     depends,
		OptDepends:  r.Depends.Opt,
		Provides:    provides,
		Conflicts:   r.Depends.Conflicts,
		Replaces:    r.Depends.Replaces,
		Backup:      r.Package.Backup,
		Notices:     r.Package.Notices,
	}

	outName := fmt.Sprintf("%s-%s-%d-%s.flp", r.Package.Name, r.Package.Version, r.Package.Release, target.Arch)
	outPath := filepath.Join(opts.OutDir, outName)

	fmt.Printf("==> Packing %s...\n", outPath)
	fileCount, err := flp.PackWithCompression(pkgDir, meta, r.PostCommit, outPath, opts.Compression)
	if err != nil {
		return nil, fmt.Errorf("pack flp: %w", err)
	}

	return &BuildResult{
		OutputPath:  outPath,
		Arch:        target.Arch,
		FileCount:   fileCount,
		InstallSize: meta.InstallSize,
		Warnings:    warnings,
	}, nil
}

func detectSourceDir(srcRoot, subdir string) string {
	if subdir != "" {
		return filepath.Join(srcRoot, subdir)
	}
	entries, err := os.ReadDir(srcRoot)
	if err != nil {
		return srcRoot
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) == 1 {
		return filepath.Join(srcRoot, dirs[0])
	}
	return srcRoot
}

func buildEnv(r *recipe.Recipe, t recipe.ResolvedTarget, srcDir, buildDir, pkgDir string, jobs int) []string {
	envMap := make(map[string]string)
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	envMap["PKGNAME"] = r.Package.Name
	envMap["PKGVER"] = r.Package.Version
	envMap["PKGREL"] = strconv.Itoa(r.Package.Release)
	envMap["PKGARCH"] = t.Arch
	envMap["SRCDIR"] = srcDir
	envMap["BUILDDIR"] = buildDir
	envMap["PKGDIR"] = pkgDir
	envMap["DESTDIR"] = pkgDir
	envMap["LIBDIR"] = t.LibDir
	envMap["JOBS"] = strconv.Itoa(jobs)
	envMap["RECIPEDIR"] = r.RecipeDir

	for k, v := range t.Env {
		envMap[k] = v
	}

	out := make([]string, 0, len(envMap))
	for k, v := range envMap {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func runPhase(name, script, workDir string, env []string) error {
	script = strings.TrimSpace(script)
	if script == "" {
		return nil
	}
	fmt.Printf("==> Phase [%s] in %s\n", name, workDir)
	fullScript := "set -euo pipefail\n" + script
	cmd := exec.Command("bash", "-c", fullScript)
	cmd.Dir = workDir
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("phase %s failed: %w", name, err)
	}
	return nil
}

func stripBinaries(pkgDir string) {
	if _, err := exec.LookPath("strip"); err != nil {
		return
	}
	_ = filepath.Walk(pkgDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if strings.HasSuffix(path, ".so") || strings.Contains(filepath.Base(path), ".so.") {
			_ = exec.Command("strip", "--strip-unneeded", path).Run()
		} else if info.Mode().Perm()&0111 != 0 {
			_ = exec.Command("strip", "--strip-all", path).Run()
		}
		return nil
	})
}

func lintPkgDir(pkgDir string, backup []string) ([]string, error) {
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("lint error: package rootfs is empty")
	}

	var warnings []string
	for _, e := range entries {
		if !allowedTopLevel[e.Name()] {
			return nil, fmt.Errorf("lint error: unexpected top-level path %q in package rootfs", e.Name())
		}
	}

	etcDir := filepath.Join(pkgDir, "etc")
	if _, err := os.Stat(etcDir); err == nil {
		_ = filepath.Walk(etcDir, func(p string, info os.FileInfo, err error) error {
			if err != nil || !info.Mode().IsRegular() {
				return nil
			}
			rel, _ := filepath.Rel(pkgDir, p)
			absLike := "/" + filepath.ToSlash(rel)
			if !containsStr(backup, absLike) {
				warnings = append(warnings, fmt.Sprintf("config file %s is not listed in package.backup", absLike))
			}
			return nil
		})
	}
	return warnings, nil
}

func mergeUnique(base, extra []string) []string {
	seen := make(map[string]struct{}, len(base)+len(extra))
	var out []string
	for _, s := range base {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range extra {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func containsStr(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
