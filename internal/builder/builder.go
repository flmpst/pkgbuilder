package builder

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/flmpst/pkgbuilder/internal/elfscan"
	"github.com/flmpst/pkgbuilder/internal/fetch"
	"github.com/flmpst/pkgbuilder/internal/flp"
	"github.com/flmpst/pkgbuilder/internal/recipe"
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
	Subpackages []BuildResult
}

var allowedTopLevel = map[string]bool{
	"bin": true, "boot": true, "etc": true, "lib": true, "lib32": true,
	"lib64": true, "opt": true, "sbin": true, "srv": true, "usr": true, "var": true,
}

var filesystemExtraTopLevel = map[string]bool{
	"dev": true, "home": true, "media": true, "mnt": true,
	"proc": true, "root": true, "run": true, "sys": true, "tmp": true,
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

	return packPkgDir(r, pkgDir, workRoot, target, opts)
}

// PackOnly packages an already-installed pkgDir into .flp v2 archive(s)
// using the metadata, splits, ELF scanning, and lint rules from r.
func PackOnly(r *recipe.Recipe, pkgDir string, opts Options) (*BuildResult, error) {
	if opts.OutDir == "" {
		opts.OutDir = "."
	}
	if opts.Compression == "" {
		opts.Compression = flp.CompZstd
	}
	target, err := r.ResolveTarget(opts.Arch)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.OutDir, 0755); err != nil {
		return nil, err
	}
	info, err := os.Stat(pkgDir)
	if err != nil {
		return nil, fmt.Errorf("pkgdir %q: %w", pkgDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("pkgdir %q is not a directory", pkgDir)
	}
	workRoot, err := os.MkdirTemp("", fmt.Sprintf("pkgbuilder-pack-%s-%s-*", r.Package.Name, target.Arch))
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workRoot)
	return packPkgDir(r, pkgDir, workRoot, target, opts)
}

func packPkgDir(r *recipe.Recipe, pkgDir, workRoot string, target recipe.ResolvedTarget, opts Options) (*BuildResult, error) {
	// Remove global Texinfo dir index so GNU packages never conflict in fmpm.
	_ = os.Remove(filepath.Join(pkgDir, "usr/share/info/dir"))

	if target.Strip && !opts.NoStrip {
		stripBinaries(pkgDir)
	}

	var subResults []BuildResult
	if len(r.Splits) > 0 {
		splitsRoot := filepath.Join(workRoot, "splits")
		splitDirs, err := partitionSplits(pkgDir, splitsRoot, r, target)
		if err != nil {
			return nil, err
		}
		for _, splitName := range r.SplitNames() {
			splitDir, ok := splitDirs[splitName]
			if !ok {
				continue
			}
			sp := r.Splits[splitName]
			res, err := packSplit(r, target, splitName, sp, splitDir, opts)
			if err != nil {
				return nil, err
			}
			subResults = append(subResults, *res)
		}
	}

	mainMeta := &flp.Meta{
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
		Depends:     append([]string{}, r.Depends.Run...),
		OptDepends:  r.Depends.Opt,
		Provides:    append([]string{}, r.Depends.Provides...),
		Conflicts:   r.Depends.Conflicts,
		Replaces:    r.Depends.Replaces,
		Backup:      r.Package.Backup,
		Notices:     r.Package.Notices,
	}

	mainRes, err := packDir(pkgDir, mainMeta, r.PostCommit, target.AutoELFDeps, opts)
	if err != nil {
		return nil, err
	}
	mainRes.Subpackages = subResults
	return mainRes, nil
}

func packSplit(r *recipe.Recipe, target recipe.ResolvedTarget, splitName string, sp recipe.SplitSpec, splitDir string, opts Options) (*BuildResult, error) {
	desc := sp.Description
	if desc == "" {
		desc = r.Package.Description
	}
	multiArch := sp.MultiArch
	if multiArch == "" {
		multiArch = r.Package.MultiArch
	}
	impact := sp.Impact
	if impact == "" {
		impact = r.Package.Impact
	}
	essential := r.Package.Essential
	if sp.Essential != nil {
		essential = *sp.Essential
	}
	autoELF := target.AutoELFDeps
	if sp.AutoELFDeps != nil {
		autoELF = *sp.AutoELFDeps
	}
	tags := sp.Tags
	if len(tags) == 0 {
		tags = r.Package.Tags
	}

	deps := make([]string, 0, len(sp.Depends))
	for _, d := range sp.Depends {
		deps = append(deps, expandVars(d, r, target))
	}

	meta := &flp.Meta{
		MetaVersion: recipe.CurrentMetaVersion,
		Name:        splitName,
		Version:     r.Package.Version,
		Release:     r.Package.Release,
		Arch:        target.Arch,
		Description: desc,
		Homepage:    r.Package.Homepage,
		Licenses:    r.Package.Licenses,
		Tags:        tags,
		Builder:     r.Package.Builder,
		Essential:   essential,
		MultiArch:   multiArch,
		Impact:      impact,
		Depends:     deps,
		OptDepends:  sp.OptDepends,
		Provides:    append([]string{}, sp.Provides...),
		Conflicts:   sp.Conflicts,
		Replaces:    sp.Replaces,
		Backup:      sp.Backup,
		Notices:     sp.Notices,
	}

	return packDir(splitDir, meta, sp.PostCommit, autoELF, opts)
}

func packDir(rootDir string, meta *flp.Meta, postCommit string, autoELF bool, opts Options) (*BuildResult, error) {
	if autoELF {
		fmt.Printf("==> Scanning ELF SONAME & symbol versions for %s...\n", meta.Name)
		scanRes, err := elfscan.ScanDir(rootDir)
		if err != nil {
			return nil, fmt.Errorf("elf scan (%s): %w", meta.Name, err)
		}
		meta.Provides = mergeUnique(meta.Provides, scanRes.Provides)
		meta.Depends = mergeUnique(meta.Depends, scanRes.Depends)
	}

	warnings, err := lintPkgDir(meta.Name, rootDir, meta.Backup)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", meta.Name, err)
	}

	outName := fmt.Sprintf("%s-%s-%d-%s.flp", meta.Name, meta.Version, meta.Release, meta.Arch)
	outPath := filepath.Join(opts.OutDir, outName)

	fmt.Printf("==> Packing %s...\n", outPath)
	fileCount, err := flp.PackWithCompression(rootDir, meta, postCommit, outPath, opts.Compression)
	if err != nil {
		return nil, fmt.Errorf("pack flp (%s): %w", meta.Name, err)
	}

	return &BuildResult{
		OutputPath:  outPath,
		Arch:        meta.Arch,
		FileCount:   fileCount,
		InstallSize: meta.InstallSize,
		Warnings:    warnings,
	}, nil
}

func partitionSplits(pkgDir, splitsRoot string, r *recipe.Recipe, target recipe.ResolvedTarget) (map[string]string, error) {
	var allFiles []string
	if err := filepath.Walk(pkgDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if path == pkgDir || info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(pkgDir, path)
		if err != nil {
			return err
		}
		allFiles = append(allFiles, filepath.ToSlash(rel))
		return nil
	}); err != nil {
		return nil, err
	}

	claimedBy := make(map[string]string)
	splitFiles := make(map[string][]string)

	for _, splitName := range r.SplitNames() {
		sp := r.Splits[splitName]
		patterns := make([]string, 0, len(sp.Files))
		for _, p := range sp.Files {
			patterns = append(patterns, normalizeSplitPattern(expandVars(p, r, target)))
		}

		for _, rel := range allFiles {
			if matchAnySplitPattern(rel, patterns) {
				if prev, ok := claimedBy[rel]; ok {
					return nil, fmt.Errorf("split conflict: /%s matched by both %s and %s", rel, prev, splitName)
				}
				claimedBy[rel] = splitName
				splitFiles[splitName] = append(splitFiles[splitName], rel)
			}
		}
	}

	splitDirs := make(map[string]string)
	for _, splitName := range r.SplitNames() {
		files := splitFiles[splitName]
		if len(files) == 0 {
			if target.StripNonLib {
				fmt.Printf("==> Skipping empty split %s:%s (non-lib paths stripped)\n", splitName, target.Arch)
				continue
			}
			return nil, fmt.Errorf("split.%s matched 0 files", splitName)
		}

		dstRoot := filepath.Join(splitsRoot, splitName)
		if err := os.MkdirAll(dstRoot, 0755); err != nil {
			return nil, err
		}
		for _, rel := range files {
			srcPath := filepath.Join(pkgDir, filepath.FromSlash(rel))
			dstPath := filepath.Join(dstRoot, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dstPath), 0755); err != nil {
				return nil, err
			}
			if err := os.Rename(srcPath, dstPath); err != nil {
				return nil, fmt.Errorf("move split file %s -> %s: %w", rel, splitName, err)
			}
		}
		splitDirs[splitName] = dstRoot
	}

	pruneEmptyDirs(pkgDir)
	return splitDirs, nil
}

func pruneEmptyDirs(root string) {
	var dirs []string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() && path != root {
			dirs = append(dirs, path)
		}
		return nil
	})
	// Walk deepest directories first
	sort.Slice(dirs, func(i, j int) bool {
		return len(dirs[i]) > len(dirs[j])
	})
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err == nil && len(entries) == 0 {
			_ = os.Remove(d)
		}
	}
}

func expandVars(s string, r *recipe.Recipe, target recipe.ResolvedTarget) string {
	repl := strings.NewReplacer(
		"$PKGNAME", r.Package.Name,
		"$PKGVER", r.Package.Version,
		"$PKGREL", strconv.Itoa(r.Package.Release),
		"$PKGARCH", target.Arch,
		"$LIBDIR", target.LibDir,
	)
	return repl.Replace(s)
}

func normalizeSplitPattern(p string) string {
	p = strings.TrimSpace(filepath.ToSlash(p))
	p = strings.TrimPrefix(p, "/")
	return strings.TrimSuffix(p, "/")
}

func matchAnySplitPattern(rel string, patterns []string) bool {
	for _, pat := range patterns {
		if pat == "" {
			continue
		}
		if matchSplitPattern(rel, pat) {
			return true
		}
	}
	return false
}

func matchSplitPattern(rel, pat string) bool {
	if strings.HasSuffix(pat, "/**") {
		prefix := strings.TrimSuffix(pat, "/**")
		return rel == prefix || strings.HasPrefix(rel, prefix+"/")
	}
	if strings.Contains(pat, "**") {
		parts := strings.Split(pat, "**")
		if len(parts) == 2 {
			prefix := strings.TrimSuffix(parts[0], "/")
			suffix := strings.TrimPrefix(parts[1], "/")
			if prefix != "" && !strings.HasPrefix(rel, prefix+"/") && rel != prefix {
				return false
			}
			if suffix == "" {
				return true
			}
			base := filepath.Base(rel)
			if ok, _ := filepath.Match(suffix, base); ok {
				return true
			}
			return strings.HasSuffix(rel, suffix)
		}
	}
	if ok, _ := filepath.Match(pat, rel); ok {
		return true
	}
	// Directory prefix shorthand: "/usr/include" matches "/usr/include/foo.h"
	if !strings.ContainsAny(pat, "*?[") && strings.HasPrefix(rel, pat+"/") {
		return true
	}
	return false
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

func isELFFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	return magic[0] == 0x7f && magic[1] == 'E' && magic[2] == 'L' && magic[3] == 'F'
}

func stripBinaries(pkgDir string) {
	if _, err := exec.LookPath("strip"); err != nil {
		return
	}
	type devIno struct{ dev, ino uint64 }
	seen := make(map[devIno]struct{})
	_ = filepath.Walk(pkgDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if !isELFFile(path) {
			return nil
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			k := devIno{dev: uint64(st.Dev), ino: uint64(st.Ino)}
			if _, dup := seen[k]; dup {
				return nil
			}
			seen[k] = struct{}{}
		}
		origMode := info.Mode()
		if strings.HasSuffix(path, ".so") || strings.Contains(filepath.Base(path), ".so.") {
			_ = exec.Command("strip", "--strip-unneeded", path).Run()
		} else if origMode.Perm()&0111 != 0 {
			_ = exec.Command("strip", "--strip-all", path).Run()
		}
		if origMode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			_ = os.Chmod(path, origMode)
		}
		return nil
	})
}

func lintPkgDir(pkgName, pkgDir string, backup []string) ([]string, error) {
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("lint error: package rootfs is empty")
	}

	var warnings []string
	for _, e := range entries {
		if !allowedTopLevel[e.Name()] && !(pkgName == "filesystem" && filesystemExtraTopLevel[e.Name()]) {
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
