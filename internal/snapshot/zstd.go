package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/klauspost/compress/zstd"
)

// DefaultLevel is the zstd level used for snapshot assets (best ratio; decompression
// speed does not depend on it).
const DefaultLevel = zstd.SpeedBestCompression

// hashWriter counts and hashes what passes through.
type hashWriter struct {
	w io.Writer
	h interface {
		io.Writer
		Sum([]byte) []byte
	}
	n int64
}

func newHashWriter(w io.Writer) *hashWriter { return &hashWriter{w: w, h: sha256.New()} }

func (hw *hashWriter) Write(p []byte) (int, error) {
	n, err := hw.w.Write(p)
	hw.h.Write(p[:n])
	hw.n += int64(n)
	return n, err
}

func (hw *hashWriter) sum() string { return hex.EncodeToString(hw.h.Sum(nil)) }

// compressFile writes src zstd-compressed to dst and describes both.
func compressFile(src, dst string, level zstd.EncoderLevel) (File, error) {
	in, err := os.Open(src)
	if err != nil {
		return File{}, err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return File{}, err
	}
	defer os.Remove(tmp)
	outHW := newHashWriter(out)
	enc, err := zstd.NewWriter(outHW, zstd.WithEncoderLevel(level), zstd.WithEncoderConcurrency(runtime.GOMAXPROCS(0)))
	if err != nil {
		out.Close()
		return File{}, err
	}
	rawHW := newHashWriter(enc)
	if _, err := io.Copy(rawHW, in); err != nil {
		enc.Close()
		out.Close()
		return File{}, err
	}
	if err := enc.Close(); err != nil {
		out.Close()
		return File{}, err
	}
	if err := out.Close(); err != nil {
		return File{}, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return File{}, err
	}
	return File{Name: baseName(dst), Size: outHW.n, SHA256: outHW.sum(), RawSize: rawHW.n, RawSHA256: rawHW.sum()}, nil
}

// decompressFile checks src against f (size + sha256 of the compressed file), then
// writes the decompressed bytes to dst and checks their size and sha256 as well.
func decompressFile(src, dst string, f File) error {
	if sum, n, err := fileSHA256(src); err != nil {
		return err
	} else if sum != f.SHA256 || n != f.Size {
		return fmt.Errorf("%s: sha256 %s (%d bytes), manifest says %s (%d bytes)", f.Name, sum, n, f.SHA256, f.Size)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	dec, err := zstd.NewReader(in, zstd.WithDecoderConcurrency(0))
	if err != nil {
		return err
	}
	defer dec.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	hw := newHashWriter(out)
	if _, err := io.Copy(hw, dec); err != nil {
		out.Close()
		return fmt.Errorf("%s: decompress: %w", f.Name, err)
	}
	if err := out.Close(); err != nil {
		return err
	}
	if f.RawSHA256 != "" && (hw.sum() != f.RawSHA256 || hw.n != f.RawSize) {
		return fmt.Errorf("%s: decompressed sha256 %s (%d bytes), manifest says %s (%d bytes)", f.Name, hw.sum(), hw.n, f.RawSHA256, f.RawSize)
	}
	return os.Rename(tmp, dst)
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func baseName(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' || p[i] == os.PathSeparator {
			return p[i+1:]
		}
	}
	return p
}

// Level maps 1..4 to the zstd encoder levels (fastest, default, better, best).
func Level(n int) zstd.EncoderLevel {
	if n < int(zstd.SpeedFastest) {
		n = int(zstd.SpeedFastest)
	}
	if n > int(zstd.SpeedBestCompression) {
		n = int(zstd.SpeedBestCompression)
	}
	return zstd.EncoderLevel(n)
}
