package flp

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/flmpst/pkgbuilder/internal/recipe"
)

const (
	MetaEntryPath       = ".FLP/meta.json"
	FilesEntryPath      = ".FLP/files.tsv"
	PostCommitEntryPath = ".FLP/post_commit"
)

// Meta is the canonical .FLP/meta.json schema (meta_version = 2).
type Meta struct {
	MetaVersion int                `json:"meta_version"`
	Name        string             `json:"name"`
	Version     string             `json:"version"`
	Release     int                `json:"release"`
	Arch        string             `json:"arch"`
	Description string             `json:"description,omitempty"`
	Homepage    string             `json:"homepage,omitempty"`
	Licenses    []string           `json:"licenses"`
	Tags        []string           `json:"tags"`
	Builder     string             `json:"builder,omitempty"`
	BuildTime   int64              `json:"build_time"`
	InstallSize int64              `json:"install_size"`
	Essential   bool               `json:"essential"`
	MultiArch   string             `json:"multi_arch"`
	Impact      string             `json:"impact"`
	Depends     []string           `json:"depends"`
	OptDepends  []recipe.OptDepend `json:"optdepends,omitempty"`
	Provides    []string           `json:"provides"`
	Conflicts   []string           `json:"conflicts"`
	Replaces    []string           `json:"replaces"`
	Backup      []string           `json:"backup"`
	Notices     []string           `json:"notices,omitempty"`
}

type FileEntry struct {
	RelPath    string // without leading slash, e.g. usr/lib/libz.so.1
	FullPath   string
	Type       string // reg, dir, sym, lnk
	Mode       os.FileMode
	TarMode    int64
	UID        int
	GID        int
	Size       int64
	SHA256     string
	LinkTarget string
	ModTime    time.Time
}

type devIno struct {
	dev uint64
	ino uint64
}

// Pack walks pkgDir, computes install_size and .FLP/files.tsv, and writes a standard .flp v2 (tar.zst)
// with .FLP/meta.json and .FLP/files.tsv strictly placed at the beginning of the archive.
func Pack(pkgDir string, meta *Meta, postCommitScript string, outPath string) (int, error) {
	return PackWithCompression(pkgDir, meta, postCommitScript, outPath, CompZstd)
}

func PackWithCompression(pkgDir string, meta *Meta, postCommitScript string, outPath string, compression string) (int, error) {
	entries, installSize, err := scanPkgDir(pkgDir)
	if err != nil {
		return 0, err
	}

	meta.MetaVersion = recipe.CurrentMetaVersion
	meta.InstallSize = installSize
	if meta.BuildTime == 0 {
		meta.BuildTime = time.Now().Unix()
	}
	normalizeSlices(meta)

	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return 0, err
	}
	metaBytes = append(metaBytes, '\n')

	tsvBytes := renderFilesTSV(entries)

	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return 0, err
	}
	outFile, err := os.Create(outPath)
	if err != nil {
		return 0, err
	}
	defer outFile.Close()

	zw, err := NewCompressor(outFile, compression)
	if err != nil {
		return 0, err
	}
	tw := tar.NewWriter(zw)

	now := time.Unix(meta.BuildTime, 0)
	// 1. Write .FLP/meta.json FIRST
	if err := writeMemEntry(tw, MetaEntryPath, metaBytes, 0644, now); err != nil {
		return 0, err
	}
	// 2. Write .FLP/files.tsv SECOND
	if err := writeMemEntry(tw, FilesEntryPath, tsvBytes, 0644, now); err != nil {
		return 0, err
	}
	// 3. Write optional .FLP/post_commit THIRD
	if strings.TrimSpace(postCommitScript) != "" {
		if err := writeMemEntry(tw, PostCommitEntryPath, []byte(postCommitScript), 0755, now); err != nil {
			return 0, err
		}
	}

	// 4. Write FHS rootfs entries in deterministic sorted order
	for _, e := range entries {
		if err := writeFSEntry(tw, e); err != nil {
			return 0, err
		}
	}

	if err := tw.Close(); err != nil {
		return 0, err
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	if err := outFile.Sync(); err != nil {
		return 0, err
	}
	return len(entries), nil
}

// Inspect reads only the leading .FLP/meta.json (and optionally .FLP/files.tsv) from a .flp archive
// without decompressing the entire package payload.
func Inspect(flpPath string) (*Meta, int, error) {
	f, err := os.Open(flpPath)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	zr, _, err := OpenDecompressor(f)
	if err != nil {
		return nil, 0, err
	}
	defer zr.Close()

	tr := tar.NewReader(zr)
	var meta *Meta
	fileCount := 0

	for i := 0; i < 4; i++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		switch hdr.Name {
		case MetaEntryPath:
			raw, err := io.ReadAll(tr)
			if err != nil {
				return nil, 0, err
			}
			var m Meta
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, 0, fmt.Errorf("parse %s: %w", MetaEntryPath, err)
			}
			meta = &m
		case FilesEntryPath:
			raw, err := io.ReadAll(tr)
			if err != nil {
				return nil, 0, err
			}
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				if line != "" {
					fileCount++
				}
			}
		default:
			if meta != nil {
				return meta, fileCount, nil
			}
		}
		if meta != nil && fileCount > 0 {
			return meta, fileCount, nil
		}
	}

	if meta == nil {
		return nil, 0, fmt.Errorf("%s not found in header of %s", MetaEntryPath, flpPath)
	}
	return meta, fileCount, nil
}

func scanPkgDir(pkgDir string) ([]FileEntry, int64, error) {
	type rawItem struct {
		rel      string
		fullPath string
		info     os.FileInfo
	}
	var rawItems []rawItem

	err := filepath.Walk(pkgDir, func(fullPath string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(pkgDir, fullPath)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == ".FLP" || strings.HasPrefix(rel, ".FLP/") {
			return fmt.Errorf("reserved path %q must not exist in package rootfs", rel)
		}
		rawItems = append(rawItems, rawItem{rel: rel, fullPath: fullPath, info: info})
		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	// Sort by final archive RelPath BEFORE hardlink deduplication so the
	// first emitted entry for each inode is always TypeReg and all later
	// archive entries for the same inode are TypeLink.
	sort.Slice(rawItems, func(i, j int) bool {
		return rawItems[i].rel < rawItems[j].rel
	})

	var entries []FileEntry
	var installSize int64
	seenInodes := make(map[devIno]string)

	for _, item := range rawItems {
		info := item.info
		rel := item.rel
		fullPath := item.fullPath

		uid, gid := 0, 0
		var inodeKey devIno
		hasStat := false
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			uid, gid = normalizeBuildOwnership(int(st.Uid), int(st.Gid), os.Geteuid(), os.Getegid())
			inodeKey = devIno{dev: uint64(st.Dev), ino: uint64(st.Ino)}
			hasStat = true
		}

		tarMode := toTarMode(info.Mode())
		entry := FileEntry{
			RelPath:    rel,
			FullPath:   fullPath,
			Mode:       info.Mode(),
			TarMode:    tarMode,
			UID:        uid,
			GID:        gid,
			SHA256:     "-",
			LinkTarget: "-",
			ModTime:    info.ModTime(),
		}

		switch {
		case info.Mode()&os.ModeSymlink != 0:
			lnk, err := os.Readlink(fullPath)
			if err != nil {
				return nil, 0, err
			}
			entry.Type = "sym"
			entry.LinkTarget = lnk
		case info.IsDir():
			entry.Type = "dir"
		case info.Mode().IsRegular():
			if hasStat {
				if firstPath, exists := seenInodes[inodeKey]; exists {
					entry.Type = "lnk"
					entry.LinkTarget = firstPath
					entries = append(entries, entry)
					continue
				}
				seenInodes[inodeKey] = rel
			}
			hash, err := sha256File(fullPath)
			if err != nil {
				return nil, 0, err
			}
			entry.Type = "reg"
			entry.Size = info.Size()
			entry.SHA256 = hash
			installSize += info.Size()
		default:
			continue
		}

		entries = append(entries, entry)
	}

	return entries, installSize, nil
}

// toTarMode preserves POSIX rwx bits plus setuid, setgid, and sticky bits.
func toTarMode(m os.FileMode) int64 {
	mode := int64(m.Perm())
	if m&os.ModeSetuid != 0 {
		mode |= 04000
	}
	if m&os.ModeSetgid != 0 {
		mode |= 02000
	}
	if m&os.ModeSticky != 0 {
		mode |= 01000
	}
	return mode
}

func renderFilesTSV(entries []FileEntry) []byte {
	var buf bytes.Buffer
	for _, e := range entries {
		fmt.Fprintf(&buf, "/%s\t%s\t%04o\t%d\t%d\t%d\t%s\t%s\n",
			e.RelPath, e.Type, e.TarMode, e.UID, e.GID, e.Size, e.SHA256, e.LinkTarget)
	}
	return buf.Bytes()
}

func writeMemEntry(tw *tar.Writer, name string, data []byte, mode int64, modTime time.Time) error {
	hdr := &tar.Header{
		Name:     name,
		Mode:     mode,
		Size:     int64(len(data)),
		ModTime:  modTime,
		Typeflag: tar.TypeReg,
		Format:   tar.FormatPAX,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func writeFSEntry(tw *tar.Writer, e FileEntry) error {
	hdr := &tar.Header{
		Name:    e.RelPath,
		Mode:    e.TarMode,
		Uid:     e.UID,
		Gid:     e.GID,
		ModTime: e.ModTime,
		Format:  tar.FormatPAX,
	}
	if e.UID == 0 {
		hdr.Uname = "root"
	}
	if e.GID == 0 {
		hdr.Gname = "root"
	}
	switch e.Type {
	case "dir":
		hdr.Name = e.RelPath + "/"
		hdr.Typeflag = tar.TypeDir
		return tw.WriteHeader(hdr)
	case "sym":
		hdr.Typeflag = tar.TypeSymlink
		hdr.Linkname = e.LinkTarget
		return tw.WriteHeader(hdr)
	case "lnk":
		hdr.Typeflag = tar.TypeLink
		hdr.Linkname = e.LinkTarget
		return tw.WriteHeader(hdr)
	case "reg":
		hdr.Typeflag = tar.TypeReg
		hdr.Size = e.Size
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		f, err := os.Open(e.FullPath)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	default:
		return nil
	}
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func normalizeSlices(m *Meta) {
	if m.Licenses == nil {
		m.Licenses = []string{}
	}
	if m.Tags == nil {
		m.Tags = []string{}
	}
	if m.Depends == nil {
		m.Depends = []string{}
	}
	if m.Provides == nil {
		m.Provides = []string{}
	}
	if m.Conflicts == nil {
		m.Conflicts = []string{}
	}
	if m.Replaces == nil {
		m.Replaces = []string{}
	}
	if m.Backup == nil {
		m.Backup = []string{}
	}
}

// normalizeBuildOwnership prevents leaking an unprivileged build user's
// UID/GID into packaged .flp manifests and tar headers. When running as root
// (or fakeroot), intentional non-zero ownership set by a recipe is preserved.
func normalizeBuildOwnership(uid, gid, buildEUID, buildEGID int) (int, int) {
	if buildEUID != 0 {
		if uid == buildEUID {
			uid = 0
		}
		if gid == buildEGID {
			gid = 0
		}
	}
	return uid, gid
}
