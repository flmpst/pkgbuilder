package flp

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

const (
	CompZstd = "zstd"
	CompGzip = "gzip"
	CompXZ   = "xz"
	CompNone = "none"
)

var (
	magicZstd = []byte{0x28, 0xb5, 0x2f, 0xfd}
	magicGzip = []byte{0x1f, 0x8b}
	magicXZ   = []byte{0xfd, 0x37, 0x7a, 0x58, 0x5a, 0x00}
)

type nopWriteCloser struct {
	io.Writer
}

func (nopWriteCloser) Close() error { return nil }

// NewCompressor returns a streaming compressor writer for zstd, gzip, xz, or none.
func NewCompressor(w io.Writer, format string) (io.WriteCloser, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", CompZstd:
		return zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	case CompGzip, "gz":
		return gzip.NewWriterLevel(w, gzip.BestCompression)
	case CompXZ:
		return xz.NewWriter(w)
	case CompNone, "tar":
		return nopWriteCloser{Writer: w}, nil
	default:
		return nil, fmt.Errorf("unsupported compression %q (allowed: zstd, gzip, xz, none)", format)
	}
}

// OpenDecompressor sniffs Magic Bytes to transparently decompress zstd, gzip, xz, or raw tar streams.
func OpenDecompressor(r io.Reader) (io.ReadCloser, string, error) {
	br := bufio.NewReader(r)
	head, err := br.Peek(6)
	if err != nil && err != io.EOF {
		return nil, "", err
	}

	switch {
	case len(head) >= 4 && bytes.Equal(head[:4], magicZstd):
		zr, err := zstd.NewReader(br)
		if err != nil {
			return nil, "", err
		}
		return io.NopCloser(zr), CompZstd, nil
	case len(head) >= 2 && bytes.Equal(head[:2], magicGzip):
		gr, err := gzip.NewReader(br)
		if err != nil {
			return nil, "", err
		}
		return gr, CompGzip, nil
	case len(head) >= 6 && bytes.Equal(head[:6], magicXZ):
		xr, err := xz.NewReader(br)
		if err != nil {
			return nil, "", err
		}
		return io.NopCloser(xr), CompXZ, nil
	default:
		return io.NopCloser(br), CompNone, nil
	}
}
