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
		destDir = cacheDir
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
	resp, err := http.Get(src.URL) //nolint:gosec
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

	type dirTime struct {
		path  string
		mtime time.Time
	}
	var dirTimes []dirTime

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
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)&0777); err != nil {
				return err
			}
			if !hdr.ModTime.IsZero() {
				dirTimes = append(dirTimes, dirTime{path: target, mtime: hdr.ModTime})
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0777)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
			if !hdr.ModTime.IsZero() {
				_ = os.Chtimes(target, hdr.ModTime, hdr.ModTime)
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			linkTarget, err := safeJoin(absDest, hdr.Linkname)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				return err
			}
		}
	}
	for i := len(dirTimes) - 1; i >= 0; i-- {
		dt := dirTimes[i]
		_ = os.Chtimes(dt.path, dt.mtime, dt.mtime)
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
