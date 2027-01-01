package recipe

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

const CurrentMetaVersion = 2

var (
	ValidMultiArch = []string{"none", "same", "foreign"}
	ValidImpact    = []string{"none", "session", "reboot", "critical_runtime"}
	ValidSystems   = []string{"autotools", "cmake", "meson", "go", "cargo", "custom"}
)

type Recipe struct {
	Package    PackageSpec             `toml:"package"`
	Sources    []SourceSpec            `toml:"sources"`
	Depends    DependsSpec             `toml:"depends"`
	Build      BuildSpec               `toml:"build"`
	Arch       map[string]ArchOverride `toml:"arch"`
	Splits     map[string]SplitSpec    `toml:"split"`
	PostCommit string                  `toml:"post_commit"`
	RecipeDir  string                  `toml:"-"`
}

type SplitSpec struct {
	Description string      `toml:"description"`
	Files       []string    `toml:"files"`
	Tags        []string    `toml:"tags"`
	Essential   *bool       `toml:"essential"`
	MultiArch   string      `toml:"multi_arch"`
	Impact      string      `toml:"impact"`
	AutoELFDeps *bool       `toml:"auto_elf_deps"`
	Depends     []string    `toml:"depends"`
	OptDepends  []OptDepend `toml:"opt"`
	Provides    []string    `toml:"provides"`
	Conflicts   []string    `toml:"conflicts"`
	Replaces    []string    `toml:"replaces"`
	Backup      []string    `toml:"backup"`
	Notices     []string    `toml:"notices"`
	PostCommit  string      `toml:"post_commit"`
}

type PackageSpec struct {
	Name        string   `toml:"name"`
	Version     string   `toml:"version"`
	Release     int      `toml:"release"`
	Arch        string   `toml:"arch"`
	Description string   `toml:"description"`
	Homepage    string   `toml:"homepage"`
	Licenses    []string `toml:"licenses"`
	Tags        []string `toml:"tags"`
	Builder     string   `toml:"builder"`
	Essential   bool     `toml:"essential"`
	MultiArch   string   `toml:"multi_arch"`
	Impact      string   `toml:"impact"`
	Provides    []string `toml:"provides"`
	Conflicts   []string `toml:"conflicts"`
	Replaces    []string `toml:"replaces"`
	Backup      []string `toml:"backup"`
	Notices     []string `toml:"notices"`
}

type SourceSpec struct {
	URL        string `toml:"url"`
	SHA256     string `toml:"sha256"`
	Ref        string `toml:"ref"`
	Filename   string `toml:"filename"`
	NoExtract  bool   `toml:"no_extract"`
	SkipVerify bool   `toml:"skip_verify"`
}

type OptDepend struct {
	Pkg    string `toml:"pkg" json:"pkg"`
	Reason string `toml:"reason" json:"reason"`
}

type DependsSpec struct {
	Build     []string    `toml:"build"`
	Run       []string    `toml:"run"`
	Opt       []OptDepend `toml:"opt"`
	Provides  []string    `toml:"provides"`
	Conflicts []string    `toml:"conflicts"`
	Replaces  []string    `toml:"replaces"`
}

type BuildSpec struct {
	System      string            `toml:"system"`
	OutOfTree   bool              `toml:"out_of_tree"`
	Subdir      string            `toml:"subdir"`
	Strip       *bool             `toml:"strip"`
	StripNonLib *bool             `toml:"strip_non_lib"`
	AutoELFDeps *bool             `toml:"auto_elf_deps"`
	LibDir      string            `toml:"libdir"`
	Env         map[string]string `toml:"env"`
	Prepare     string            `toml:"prepare"`
	Configure   string            `toml:"configure"`
	Compile     string            `toml:"compile"`
	Check       string            `toml:"check"`
	Install     string            `toml:"install"`
}

type ArchOverride struct {
	LibDir      string            `toml:"libdir"`
	StripNonLib *bool             `toml:"strip_non_lib"`
	Env         map[string]string `toml:"env"`
	Prepare     string            `toml:"prepare"`
	Configure   string            `toml:"configure"`
	Compile     string            `toml:"compile"`
	Install     string            `toml:"install"`
}

type ResolvedTarget struct {
	Arch        string
	LibDir      string
	StripNonLib bool
	Strip       bool
	AutoELFDeps bool
	OutOfTree   bool
	Env         map[string]string
	Prepare     string
	Configure   string
	Compile     string
	Check       string
	Install     string
}

func DefaultHostArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "386":
		return "i386"
	case "arm64":
		return "aarch64"
	default:
		return runtime.GOARCH
	}
}

func Load(path string) (*Recipe, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("read recipe: %w", err)
	}

	var r Recipe
	md, err := toml.Decode(string(data), &r)
	if err != nil {
		return nil, fmt.Errorf("parse recipe.toml: %w", err)
	}
	if undec := md.Undecoded(); len(undec) > 0 {
		keys := make([]string, len(undec))
		for i, k := range undec {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("unknown fields in recipe.toml: %s", strings.Join(keys, ", "))
	}

	r.RecipeDir = filepath.Dir(absPath)
	r.applyDefaults()
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

func (r *Recipe) applyDefaults() {
	if r.Package.Release <= 0 {
		r.Package.Release = 1
	}
	if r.Package.Arch == "" {
		r.Package.Arch = DefaultHostArch()
	}
	if r.Package.MultiArch == "" {
		r.Package.MultiArch = "none"
	}
	if r.Package.Impact == "" {
		r.Package.Impact = "none"
	}
	if r.Build.System == "" {
		r.Build.System = "custom"
	}
	if r.Build.LibDir == "" {
		r.Build.LibDir = "/usr/lib"
	}
	r.Depends.Provides = mergeUniqueStrings(r.Depends.Provides, r.Package.Provides)
	r.Depends.Conflicts = mergeUniqueStrings(r.Depends.Conflicts, r.Package.Conflicts)
	r.Depends.Replaces = mergeUniqueStrings(r.Depends.Replaces, r.Package.Replaces)
}

func mergeUniqueStrings(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range b {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func (r *Recipe) Validate() error {
	if strings.TrimSpace(r.Package.Name) == "" {
		return fmt.Errorf("package.name is required")
	}
	if strings.ContainsAny(r.Package.Name, " \t/:") {
		return fmt.Errorf("package.name %q contains invalid characters", r.Package.Name)
	}
	if strings.TrimSpace(r.Package.Version) == "" {
		return fmt.Errorf("package.version is required")
	}
	if strings.ContainsAny(r.Package.Version, " \t/\\:\x00") || strings.Contains(r.Package.Version, "..") {
		return fmt.Errorf("package.version %q contains invalid characters", r.Package.Version)
	}
	if strings.ContainsAny(r.Package.Arch, " \t/\\:\x00") || strings.Contains(r.Package.Arch, "..") {
		return fmt.Errorf("package.arch %q contains invalid characters", r.Package.Arch)
	}
	if r.Build.Subdir != "" {
		cleanSub := filepath.Clean(r.Build.Subdir)
		if filepath.IsAbs(r.Build.Subdir) || cleanSub == ".." || strings.HasPrefix(cleanSub, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("build.subdir %q escapes source directory", r.Build.Subdir)
		}
	}
	if !containsStr(ValidMultiArch, r.Package.MultiArch) {
		return fmt.Errorf("invalid package.multi_arch %q (allowed: %s)",
			r.Package.MultiArch, strings.Join(ValidMultiArch, ", "))
	}
	if !containsStr(ValidImpact, r.Package.Impact) {
		return fmt.Errorf("invalid package.impact %q (allowed: %s)",
			r.Package.Impact, strings.Join(ValidImpact, ", "))
	}
	if !containsStr(ValidSystems, r.Build.System) {
		return fmt.Errorf("invalid build.system %q (allowed: %s)",
			r.Build.System, strings.Join(ValidSystems, ", "))
	}
	for i, s := range r.Sources {
		if strings.TrimSpace(s.URL) == "" {
			return fmt.Errorf("sources[%d].url is required", i)
		}
		isHTTP := strings.HasPrefix(s.URL, "http://") || strings.HasPrefix(s.URL, "https://")
		if isHTTP && !s.SkipVerify && strings.TrimSpace(s.SHA256) == "" {
			return fmt.Errorf("sources[%d] (%s): sha256 is required for HTTP/HTTPS sources (or set skip_verify = true)", i, s.URL)
		}
		if s.Filename != "" && (strings.ContainsAny(s.Filename, "/\\\x00") || s.Filename == "." || s.Filename == ".." || strings.Contains(s.Filename, "..")) {
			return fmt.Errorf("sources[%d].filename %q contains invalid path characters", i, s.Filename)
		}
	}
	for splitName, sp := range r.Splits {
		if strings.TrimSpace(splitName) == "" || strings.ContainsAny(splitName, " \t/:") {
			return fmt.Errorf("split.%q contains invalid characters", splitName)
		}
		if splitName == r.Package.Name {
			return fmt.Errorf("split.%s cannot have the same name as package.name", splitName)
		}
		if len(sp.Files) == 0 {
			return fmt.Errorf("split.%s.files must specify at least one file pattern", splitName)
		}
		if sp.MultiArch != "" && !containsStr(ValidMultiArch, sp.MultiArch) {
			return fmt.Errorf("split.%s: invalid multi_arch %q (allowed: %s)",
				splitName, sp.MultiArch, strings.Join(ValidMultiArch, ", "))
		}
		if sp.Impact != "" && !containsStr(ValidImpact, sp.Impact) {
			return fmt.Errorf("split.%s: invalid impact %q (allowed: %s)",
				splitName, sp.Impact, strings.Join(ValidImpact, ", "))
		}
	}
	return nil
}

// SplitNames returns sorted subpackage names declared under [split.*].
func (r *Recipe) SplitNames() []string {
	if len(r.Splits) == 0 {
		return nil
	}
	names := make([]string, 0, len(r.Splits))
	for name := range r.Splits {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// TargetArches returns all architectures declared for this recipe.
func (r *Recipe) TargetArches() []string {
	arches := []string{r.Package.Arch}
	for arch := range r.Arch {
		if !containsStr(arches, arch) {
			arches = append(arches, arch)
		}
	}
	sort.Strings(arches)
	return arches
}

// ResolveTarget merges base build spec with optional [arch.<arch>] overrides and system presets.
func (r *Recipe) ResolveTarget(arch string) ResolvedTarget {
	if arch == "" {
		arch = r.Package.Arch
	}

	strip := true
	if r.Build.Strip != nil {
		strip = *r.Build.Strip
	}
	autoELF := true
	if r.Build.AutoELFDeps != nil {
		autoELF = *r.Build.AutoELFDeps
	}
	stripNonLib := false
	if r.Build.StripNonLib != nil {
		stripNonLib = *r.Build.StripNonLib
	}

	env := make(map[string]string, len(r.Build.Env))
	for k, v := range r.Build.Env {
		env[k] = v
	}

	configure, compile, install := presetCommands(r.Build.System, r.Build.OutOfTree)
	if r.Build.Configure != "" {
		configure = r.Build.Configure
	}
	if r.Build.Compile != "" {
		compile = r.Build.Compile
	}
	if r.Build.Install != "" {
		install = r.Build.Install
	}

	t := ResolvedTarget{
		Arch:        arch,
		LibDir:      r.Build.LibDir,
		StripNonLib: stripNonLib,
		Strip:       strip,
		AutoELFDeps: autoELF,
		OutOfTree:   r.Build.OutOfTree,
		Env:         env,
		Prepare:     r.Build.Prepare,
		Configure:   configure,
		Compile:     compile,
		Check:       r.Build.Check,
		Install:     install,
	}

	if arch == "i386" {
		if t.LibDir == "/usr/lib" {
			t.LibDir = "/usr/lib32"
		}
		if r.Build.StripNonLib == nil {
			t.StripNonLib = true
		}
	}

	if ov, ok := r.Arch[arch]; ok {
		if ov.LibDir != "" {
			t.LibDir = ov.LibDir
		}
		if ov.StripNonLib != nil {
			t.StripNonLib = *ov.StripNonLib
		}
		for k, v := range ov.Env {
			t.Env[k] = v
		}
		if ov.Prepare != "" {
			t.Prepare = ov.Prepare
		}
		if ov.Configure != "" {
			t.Configure = ov.Configure
		}
		if ov.Compile != "" {
			t.Compile = ov.Compile
		}
		if ov.Install != "" {
			t.Install = ov.Install
		}
	}

	return t
}

func presetCommands(system string, outOfTree bool) (configure, compile, install string) {
	switch system {
	case "autotools":
		srcPrefix := "."
		if outOfTree {
			srcPrefix = "$SRCDIR"
		}
		return fmt.Sprintf("%s/configure --prefix=/usr --libdir=$LIBDIR", srcPrefix),
			"make -j$JOBS",
			"make DESTDIR=$PKGDIR install"
	case "cmake":
		return "cmake -S $SRCDIR -B $BUILDDIR -DCMAKE_INSTALL_PREFIX=/usr -DCMAKE_INSTALL_LIBDIR=${LIBDIR#/usr/} -DCMAKE_BUILD_TYPE=Release",
			"cmake --build $BUILDDIR -j$JOBS",
			"DESTDIR=$PKGDIR cmake --install $BUILDDIR"
	case "meson":
		return "meson setup $BUILDDIR $SRCDIR --prefix=/usr --libdir=$LIBDIR --buildtype=release",
			"ninja -C $BUILDDIR -j$JOBS",
			"DESTDIR=$PKGDIR ninja -C $BUILDDIR install"
	case "go":
		return "",
			"go build -trimpath -o $BUILDDIR/$PKGNAME .",
			"install -Dm755 $BUILDDIR/$PKGNAME $PKGDIR/usr/bin/$PKGNAME"
	case "cargo":
		return "",
			"cargo build --release --locked",
			"install -Dm755 target/release/$PKGNAME $PKGDIR/usr/bin/$PKGNAME"
	default:
		return "", "", ""
	}
}

func containsStr(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
