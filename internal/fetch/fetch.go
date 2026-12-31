package fetch

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/flmpst/pkgbuilder/internal/recipe"
	"github.com/klauspost/compress/zstd"
)

// FetchAll downloads or copies all sources into srcDir and extracts archives unless NoExtract is set.
func FetchAll(r *recipe.Recipe, srcDir, cacheDir string) error {
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		return err
	}
	if cacheDir != "" {
		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			return err
		}
	}

	for _, src := range r.Sources {
		if strings.HasPrefix(src.URL, "git+") {
			if err := fetchGit(src, srcDir); err != nil {
				return err
			}
			continue
		}

		var localFile string
		if strings.HasPrefix(src.URL, "http://") || strings.HasPrefix(src.URL, "https://") {
			var err error
			localFile, err = fetchHTTP(src, srcDir, cacheDir)
			if err != nil {
				return err
			}
		} else {
			var err error
			localFile, err = fetchLocal(src, r.RecipeDir, srcDir)
			if err != nil {
				return err
			}
		}

		if src.NoExtract {
			if err := stageFileIntoSrcDir(localFile, srcDir); err != nil {
				return err
			}
			continue
		}
		if err := maybeExtract(localFile, srcDir); err != nil {
			return err
		}
	}
	return nil
}

func stageFileIntoSrcDir(localFile, srcDir string) error {
	absLocal, err := filepath.Abs(localFile)
	if err != nil {
		return err
	}
	absSrcDir, err := filepath.Abs(srcDir)
	if err != nil {
		return err
	}
	if filepath.Clean(filepath.Dir(absLocal)) == filepath.Clean(absSrcDir) {
		return nil
	}
	dest := filepath.Join(absSrcDir, filepath.Base(absLocal))
	_ = os.Remove(dest)
	if err := os.Symlink(absLocal, dest); err == nil {
		return nil
	}
	info, err := os.Stat(absLocal)
	if err != nil {
		return err
	}
	return copyFile(absLocal, dest, info.Mode())
}

func fetchGit(src recipe.SourceSpec, srcDir string) error {
	rawURL := strings.TrimPrefix(src.URL, "git+")
	name := src.Filename
	if name == "" {
		name = strings.TrimSuffix(path.Base(rawURL), ".git")
	}
	dest := filepath.Join(srcDir, name)

	if _, err := os.Stat(filepath.Join(dest, ".git")); err == nil {
		if err := runCmd(dest, "git", "fetch", "--all", "--tags"); err != nil {
			return fmt.Errorf("git fetch %s: %w", rawURL, err)
		}
	} else {
		args := []string{"clone", "--recursive"}
		if src.Ref == "" {
			args = append(args, "--depth", "1")
		}
		args = append(args, rawURL, dest)
		if err := runCmd(srcDir, "git", args...); err != nil {
			return fmt.Errorf("git clone %s: %w", rawURL, err)
		}
	}

	if src.Ref != "" {
		if err := runCmd(dest, "git", "checkout", src.Ref); err != nil {
			return fmt.Errorf("git checkout %s: %w", src.Ref, err)
		}
	}
	return nil
}

func fetchHTTP(src recipe.SourceSpec, srcDir, cacheDir string) (string, error) {
	filename := src.Filename
	if filename == "" {
		filename = path.Base(strings.Split(src.URL, "?")[0])
	}
	destDir := srcDir
	if cacheDir != "" {
		urlSum := sha256.Sum256([]byte(src.URL))
		destDir = filepath.Join(cacheDir, hex.EncodeToString(urlSum[:8]))
		if err := os.MkdirAll(destDir, 0755); err != nil {
			return "", err
		}
	}
	dest := filepath.Join(destDir, filename)

	// Reuse cached file if checksum already matches.
	if _, err := os.Stat(dest); err == nil {
		if src.SkipVerify || (src.SHA256 != "" && verifySHA256(dest, src.SHA256) == nil) {
			return dest, nil
		}
		_ = os.Remove(dest)
	}

	tmpPath := dest + ".part"
	client := &http.Client{Timeout: 10 * time.Minute}
	req, err := http.NewRequest(http.MethodGet, src.URL, nil)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", src.URL, err)
	}
	req.Header.Set("User-Agent", "curl/8.12.1")
	req.Header.Set("Accept", "*/*")
	resp, err := client.Do(req) //nolint:gosec
	if err != nil {
		return "", fmt.Errorf("download %s: %w", src.URL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: unexpected HTTP %d", src.URL, resp.StatusCode)
	}

	f, err := os.Create(tmpPath)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		f.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("download %s: %w", src.URL, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}

	gotHash := hex.EncodeToString(h.Sum(nil))
	if !src.SkipVerify {
		want := strings.ToLower(strings.TrimSpace(src.SHA256))
		if gotHash != want {
			_ = os.Remove(tmpPath)
			return "", fmt.Errorf("sha256 mismatch for %s: got %s, want %s", filename, gotHash, want)
		}
	}

	if err := os.Rename(tmpPath, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func fetchLocal(src recipe.SourceSpec, recipeDir, srcDir string) (string, error) {
	srcPath := src.URL
	if !filepath.IsAbs(srcPath) {
		srcPath = filepath.Join(recipeDir, srcPath)
	}
	info, err := os.Stat(srcPath)
	if err != nil {
		return "", fmt.Errorf("local source %s: %w", srcPath, err)
	}

	name := src.Filename
	if name == "" {
		name = filepath.Base(srcPath)
	}
	dest := filepath.Join(srcDir, name)
	if info.IsDir() {
		return dest, copyDir(srcPath, dest)
	}
	if err := copyFile(srcPath, dest, info.Mode()); err != nil {
		return "", err
	}
	if src.SHA256 != "" && !src.SkipVerify {
		if err := verifySHA256(dest, src.SHA256); err != nil {
			return "", err
		}
	}
	return dest, nil
}

func verifySHA256(filePath, want string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != strings.ToLower(strings.TrimSpace(want)) {
		return fmt.Errorf("sha256 mismatch for %s: got %s, want %s", filepath.Base(filePath), got, want)
	}
	return nil
}

func maybeExtract(filePath, destDir string) error {
	lower := strings.ToLower(filePath)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return extractTar(filePath, destDir, "gz")
	case strings.HasSuffix(lower, ".tar.zst"), strings.HasSuffix(lower, ".tzst"):
		return extractTar(filePath, destDir, "zst")
	case strings.HasSuffix(lower, ".tar.bz2"), strings.HasSuffix(lower, ".tbz2"):
		return extractTar(filePath, destDir, "bz2")
	case strings.HasSuffix(lower, ".tar.xz"), strings.HasSuffix(lower, ".txz"):
		return runCmd(destDir, "tar", "-xf", filePath, "-C", destDir)
	case strings.HasSuffix(lower, ".tar"):
		return extractTar(filePath, destDir, "none")
	case strings.HasSuffix(lower, ".zip"):
		return extractZip(filePath, destDir)
	default:
		return nil
	}
}

func extractTar(filePath, destDir, comp string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	var r io.Reader = f
	switch comp {
	case "gz":
		gr, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gr.Close()
		r = gr
	case "zst":
		zr, err := zstd.NewReader(f)
		if err != nil {
			return err
		}
		defer zr.Close()
		r = zr
	case "bz2":
		r = bzip2.NewReader(f)
	}

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}

	type dirMeta struct {
		path  string
		mode  os.FileMode
		mtime time.Time
	}
	type pendingSymlink struct {
		target   string
		linkname string
	}
	var dirMetas []dirMeta
	var symlinks []pendingSymlink

	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		target, err := safeJoin(absDest, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := ensureNoSymlinkParent(absDest, target); err != nil {
				return err
			}
			// Use writable mode during extraction so read-only (e.g. 0555) dirs allow children.
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			dirMetas = append(dirMetas, dirMeta{
				path:  target,
				mode:  os.FileMode(hdr.Mode) & 0777,
				mtime: hdr.ModTime,
			})
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			if err := ensureNoSymlinkParent(absDest, target); err != nil {
				return err
			}
			_ = os.Remove(target)
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0777)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
			if !hdr.ModTime.IsZero() {
				_ = os.Chtimes(target, hdr.ModTime, hdr.ModTime)
			}
		case tar.TypeSymlink:
			// Defer symlink creation until all regular files/dirs are extracted
			// so earlier symlinks cannot redirect subsequent writes outside absDest.
			symlinks = append(symlinks, pendingSymlink{target: target, linkname: hdr.Linkname})
		case tar.TypeLink:
			linkTarget, err := safeJoin(absDest, hdr.Linkname)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			if err := ensureNoSymlinkParent(absDest, target); err != nil {
				return err
			}
			if err := ensureNoSymlinkParent(absDest, linkTarget); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				return err
			}
		}
	}
	for _, sl := range symlinks {
		if err := os.MkdirAll(filepath.Dir(sl.target), 0755); err != nil {
			return err
		}
		if err := ensureNoSymlinkParent(absDest, sl.target); err != nil {
			return err
		}
		_ = os.Remove(sl.target)
		if err := os.Symlink(sl.linkname, sl.target); err != nil {
			return err
		}
	}
	for i := len(dirMetas) - 1; i >= 0; i-- {
		dm := dirMetas[i]
		if dm.mode != 0 {
			_ = os.Chmod(dm.path, dm.mode)
		}
		if !dm.mtime.IsZero() {
			_ = os.Chtimes(dm.path, dm.mtime, dm.mtime)
		}
	}
	return nil
}

func extractZip(filePath, destDir string) error {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return err
	}
	defer zr.Close()

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}

	for _, f := range zr.File {
		target, err := safeJoin(absDest, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode()&0777)
		if err != nil {
			rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		out.Close()
		rc.Close()
		if copyErr != nil {
			return copyErr
		}
	}
	return nil
}

// safeJoin prevents ZipSlip / tar path traversal outside baseDir.
func safeJoin(baseDir, rel string) (string, error) {
	cleaned := filepath.Clean(filepath.Join(baseDir, rel))
	if cleaned != baseDir && !strings.HasPrefix(cleaned, baseDir+string(os.PathSeparator)) {
		return "", fmt.Errorf("archive path traversal detected: %s", rel)
	}
	return cleaned, nil
}

// ensureNoSymlinkParent verifies that no existing parent directory component
// between baseDir and target is a symlink.
func ensureNoSymlinkParent(baseDir, target string) error {
	rel, err := filepath.Rel(baseDir, filepath.Dir(target))
	if err != nil || rel == "." || rel == "" {
		return nil
	}
	cur := baseDir
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("archive path %q traverses symlink component %q", target, cur)
		}
	}
	return nil
}

func runCmd(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode&0777)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode()&0777)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			lnk, err := os.Readlink(p)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(lnk, target)
		}
		return copyFile(p, target, info.Mode())
	})
}
