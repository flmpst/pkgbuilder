package elfscan

import (
	"debug/elf"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Result holds automatically discovered ELF SONAME provides and symbol-versioned depends.
type Result struct {
	Provides []string
	Depends  []string
}

// ScanDir walks pkgDir and inspects every regular ELF binary or shared object using Go's stdlib debug/elf.
func ScanDir(pkgDir string) (*Result, error) {
	providesSet := make(map[string]struct{})
	dependsSet := make(map[string]struct{})
	selfSONAMEs := make(map[string]struct{})

	err := filepath.Walk(pkgDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() < 16 {
			return nil
		}
		if !hasELFMagic(path) {
			return nil
		}

		ef, err := elf.Open(path)
		if err != nil {
			return nil
		}
		defer ef.Close()

		archTag := elfArchTag(ef.Machine, ef.Class)
		if archTag == "" {
			return nil
		}

		// Record DT_SONAME as a provided capability (only for shared libs in standard lib dirs).
		relPath, _ := filepath.Rel(pkgDir, path)
		relDir := filepath.ToSlash(filepath.Dir(relPath))
		inStdLibDir := relDir == "lib" || relDir == "lib32" || relDir == "lib64" ||
			relDir == "usr/lib" || relDir == "usr/lib32" || relDir == "usr/lib64"
		baseName := filepath.Base(path)
		if strings.HasSuffix(baseName, ".so") || strings.Contains(baseName, ".so.") {
			selfSONAMEs[fmt.Sprintf("%s(%s)", baseName, archTag)] = struct{}{}
		}
		if sonames, err := ef.DynString(elf.DT_SONAME); err == nil {
			for _, so := range sonames {
				if so == "" {
					continue
				}
				capStr := fmt.Sprintf("%s(%s)", so, archTag)
				selfSONAMEs[capStr] = struct{}{}
				if inStdLibDir {
					providesSet[capStr] = struct{}{}
					for _, symVer := range parseVerDef(ef) {
						if symVer != "" && symVer != so {
							providesSet[fmt.Sprintf("%s(%s)(%s)", so, symVer, archTag)] = struct{}{}
						}
					}
				}
			}
		}

		// Collect highest GNU symbol version required per library from .gnu.version_r.
		verNeeds := parseVerNeed(ef)

		// Collect DT_NEEDED dependencies.
		if needed, err := ef.DynString(elf.DT_NEEDED); err == nil {
			for _, lib := range needed {
				if lib == "" {
					continue
				}
				if vers, ok := verNeeds[lib]; ok && len(vers) > 0 {
					highest := pickHighestSymVersion(vers)
					dependsSet[fmt.Sprintf("%s(%s)(%s)", lib, highest, archTag)] = struct{}{}
				} else {
					dependsSet[fmt.Sprintf("%s(%s)", lib, archTag)] = struct{}{}
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Filter out self-satisfied dependencies (when a package ships both a lib and a binary using it).
	var provides, depends []string
	for p := range providesSet {
		provides = append(provides, p)
	}
	for d := range dependsSet {
		// Check both exact SONAME match and versioned SONAME match against selfSONAMEs.
		base := stripSymVersion(d)
		if _, self := selfSONAMEs[base]; self {
			continue
		}
		depends = append(depends, d)
	}

	sort.Strings(provides)
	sort.Strings(depends)
	return &Result{Provides: provides, Depends: depends}, nil
}

func hasELFMagic(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var buf [4]byte
	if _, err := io.ReadFull(f, buf[:]); err != nil {
		return false
	}
	return buf[0] == 0x7f && buf[1] == 'E' && buf[2] == 'L' && buf[3] == 'F'
}

func elfArchTag(m elf.Machine, c elf.Class) string {
	switch m {
	case elf.EM_X86_64:
		return "x86_64"
	case elf.EM_386:
		return "i386"
	case elf.EM_AARCH64:
		return "aarch64"
	case elf.EM_RISCV:
		if c == elf.ELFCLASS64 {
			return "riscv64"
		}
		return "riscv32"
	default:
		return ""
	}
}

// parseVerNeed reads SHT_GNU_VERNEED (.gnu.version_r) to extract required symbol versions per library.
// Struct layout (same for ELF32 and ELF64):
//
//	Elf_Verneed (16 bytes): vn_version(u16), vn_cnt(u16), vn_file(u32), vn_aux(u32), vn_next(u32)
//	Elf_Vernaux (16 bytes): vna_hash(u32), vna_flags(u16), vna_other(u16), vna_name(u32), vna_next(u32)
func parseVerNeed(ef *elf.File) map[string][]string {
	out := make(map[string][]string)

	var sec *elf.Section
	for _, s := range ef.Sections {
		if s.Type == elf.SHT_GNU_VERNEED {
			sec = s
			break
		}
	}
	if sec == nil || int(sec.Link) >= len(ef.Sections) {
		return out
	}

	strData, err := ef.Sections[sec.Link].Data()
	if err != nil {
		return out
	}
	data, err := sec.Data()
	if err != nil {
		return out
	}

	bo := ef.ByteOrder
	offset := uint64(0)
	maxEntries := len(data)/16 + 1
	for iter := 0; iter < maxEntries && offset+16 <= uint64(len(data)); iter++ {
		vnCnt := bo.Uint16(data[offset+2 : offset+4])
		vnFile := bo.Uint32(data[offset+4 : offset+8])
		vnAux := uint64(bo.Uint32(data[offset+8 : offset+12]))
		vnNext := uint64(bo.Uint32(data[offset+12 : offset+16]))

		libName := readCString(strData, vnFile)
		auxOff := offset + vnAux
		for i := uint16(0); i < vnCnt && auxOff+16 <= uint64(len(data)); i++ {
			vnaName := bo.Uint32(data[auxOff+8 : auxOff+12])
			vnaNext := uint64(bo.Uint32(data[auxOff+12 : auxOff+16]))
			if symVer := readCString(strData, vnaName); symVer != "" && libName != "" {
				out[libName] = append(out[libName], symVer)
			}
			if vnaNext == 0 {
				break
			}
			auxOff += vnaNext
		}

		if vnNext == 0 {
			break
		}
		offset += vnNext
	}
	return out
}

// parseVerDef reads SHT_GNU_VERDEF (.gnu.version_d) to extract defined symbol versions
// (e.g. GLIBC_2.38, GLIBCXX_3.4.30) exported by a shared library.
// Struct layout (same for ELF32 and ELF64):
//
//	Elf_Verdef  (20 bytes): vd_version(u16), vd_flags(u16), vd_ndx(u16), vd_cnt(u16), vd_hash(u32), vd_aux(u32), vd_next(u32)
//	Elf_Verdaux (8 bytes):  vda_name(u32), vda_next(u32)
func parseVerDef(ef *elf.File) []string {
	var out []string

	var sec *elf.Section
	for _, s := range ef.Sections {
		if s.Type == elf.SHT_GNU_VERDEF {
			sec = s
			break
		}
	}
	if sec == nil || int(sec.Link) >= len(ef.Sections) {
		return out
	}

	strData, err := ef.Sections[sec.Link].Data()
	if err != nil {
		return out
	}
	data, err := sec.Data()
	if err != nil {
		return out
	}

	const verFlgBase = 0x1
	bo := ef.ByteOrder
	offset := uint64(0)
	maxEntries := len(data)/20 + 1
	for iter := 0; iter < maxEntries && offset+20 <= uint64(len(data)); iter++ {
		vdFlags := bo.Uint16(data[offset+2 : offset+4])
		vdCnt := bo.Uint16(data[offset+6 : offset+8])
		vdAux := uint64(bo.Uint32(data[offset+12 : offset+16]))
		vdNext := uint64(bo.Uint32(data[offset+16 : offset+20]))

		if vdFlags&verFlgBase == 0 && vdCnt > 0 {
			auxOff := offset + vdAux
			if auxOff+8 <= uint64(len(data)) {
				vdaName := bo.Uint32(data[auxOff : auxOff+4])
				if symVer := readCString(strData, vdaName); symVer != "" {
					out = append(out, symVer)
				}
			}
		}

		if vdNext == 0 {
			break
		}
		offset += vdNext
	}
	return out
}

func readCString(data []byte, off uint32) string {
	if int(off) >= len(data) {
		return ""
	}
	end := int(off)
	for end < len(data) && data[end] != 0 {
		end++
	}
	return string(data[off:end])
}

// pickHighestSymVersion picks the highest dotted numeric suffix (e.g. GLIBC_2.44 > GLIBC_2.38).
func pickHighestSymVersion(vers []string) string {
	best := vers[0]
	for _, v := range vers[1:] {
		if compareSymVersion(v, best) > 0 {
			best = v
		}
	}
	return best
}

func compareSymVersion(a, b string) int {
	pa := extractVersionNums(a)
	pb := extractVersionNums(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va != vb {
			if va > vb {
				return 1
			}
			return -1
		}
	}
	return strings.Compare(a, b)
}

func extractVersionNums(s string) []int {
	idx := strings.LastIndex(s, "_")
	if idx >= 0 {
		s = s[idx+1:]
	}
	parts := strings.Split(s, ".")
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		if v, err := strconv.Atoi(p); err == nil {
			nums = append(nums, v)
		}
	}
	return nums
}

// stripSymVersion turns "libc.so.6(GLIBC_2.44)(x86_64)" into "libc.so.6(x86_64)".
func stripSymVersion(capStr string) string {
	first := strings.IndexByte(capStr, '(')
	last := strings.LastIndexByte(capStr, '(')
	if first > 0 && last > first {
		return capStr[:first] + capStr[last:]
	}
	return capStr
}

// Ensure binary package is referenced for byte order decoding.
var _ binary.ByteOrder = binary.LittleEndian
