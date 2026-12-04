package backup

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// Limits bound what an archive may expand to.
type Limits struct {
	MaxBytes   int64
	MaxEntries int64
}

var DefaultLimits = Limits{MaxBytes: 1 << 40, MaxEntries: 10_000_000}

// Stats describe an archive's contents.
type Stats struct {
	Entries           int64
	UncompressedBytes int64
}

var ErrUnsafeArchive = errors.New("unsafe archive")

func unsafe(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsafeArchive, fmt.Sprintf(format, args...))
}

// entryName returns the cleaned, root-relative name of an archive entry.
func entryName(name string) (string, error) {
	if strings.ContainsRune(name, 0) || strings.Contains(name, "\\") {
		return "", unsafe("invalid entry name %q", name)
	}
	if strings.HasPrefix(name, "/") {
		return "", unsafe("absolute entry %q", name)
	}
	clean := path.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", unsafe("entry %q escapes the archive root", name)
	}
	return clean, nil
}

func checkEntry(h *tar.Header) (string, error) {
	name, err := entryName(h.Name)
	if err != nil {
		return "", err
	}
	switch h.Typeflag {
	case tar.TypeReg, tar.TypeDir:
	case tar.TypeSymlink:
		if h.Linkname == "" || strings.HasPrefix(h.Linkname, "/") {
			return "", unsafe("symlink %q has an absolute or empty target", h.Name)
		}
		if target := path.Clean(path.Join(path.Dir(name), h.Linkname)); target == ".." || strings.HasPrefix(target, "../") {
			return "", unsafe("symlink %q escapes the archive root", h.Name)
		}
	case tar.TypeLink:
		if _, err := entryName(h.Linkname); err != nil || h.Linkname == "" {
			return "", unsafe("hard link %q has an unsafe target", h.Name)
		}
	default:
		return "", unsafe("entry %q has unsupported type %q", h.Name, string(h.Typeflag))
	}
	if h.Size < 0 {
		return "", unsafe("entry %q has a negative size", h.Name)
	}
	return name, nil
}

func (l Limits) orDefault() Limits {
	if l == (Limits{}) {
		return DefaultLimits
	}
	return l
}

func (l Limits) add(s *Stats, size int64) error {
	s.Entries++
	s.UncompressedBytes += size
	if s.Entries > l.MaxEntries {
		return unsafe("archive has more than %d entries", l.MaxEntries)
	}
	if s.UncompressedBytes > l.MaxBytes {
		return unsafe("archive expands beyond %d bytes", l.MaxBytes)
	}
	return nil
}

// Compress reads an uncompressed tar stream, rejects unsafe entries and
// writes it gzip-compressed to w.
func Compress(w io.Writer, tarStream io.Reader, limits Limits) (Stats, error) {
	var stats Stats
	limits = limits.orDefault()
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	tr := tar.NewReader(tarStream)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return stats, fmt.Errorf("read capture stream: %w", err)
		}
		if _, err := checkEntry(h); err != nil {
			return stats, err
		}
		if err := limits.add(&stats, h.Size); err != nil {
			return stats, err
		}
		h.Format = tar.FormatPAX
		if err := tw.WriteHeader(h); err != nil {
			return stats, err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := io.Copy(tw, tr); err != nil {
				return stats, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return stats, err
	}
	return stats, gz.Close()
}

// Scan walks a gzip-compressed archive, checking every entry, without writing anything.
func Scan(archive io.Reader, limits Limits) (Stats, error) {
	return walk(archive, limits.orDefault(), func(string, *tar.Header, io.Reader) error { return nil })
}

func walk(archive io.Reader, limits Limits, visit func(string, *tar.Header, io.Reader) error) (Stats, error) {
	var stats Stats
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return stats, fmt.Errorf("%w: not a gzip archive", ErrUnsafeArchive)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return stats, fmt.Errorf("%w: %v", ErrUnsafeArchive, err)
		}
		name, err := checkEntry(h)
		if err != nil {
			return stats, err
		}
		if err := limits.add(&stats, h.Size); err != nil {
			return stats, err
		}
		if err := visit(name, h, tr); err != nil {
			return stats, err
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return stats, fmt.Errorf("%w: %v", ErrUnsafeArchive, err)
		}
	}
	// Drain trailing gzip data so the digest covers the whole object.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return stats, fmt.Errorf("%w: %v", ErrUnsafeArchive, err)
	}
	return stats, nil
}

type countingHash struct {
	hash.Hash
	n int64
}

func (c *countingHash) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return c.Hash.Write(p)
}

func newDigest() *countingHash { return &countingHash{Hash: sha256.New()} }

func (c *countingHash) digest() string { return "sha256:" + hex.EncodeToString(c.Sum(nil)) }

// manifestLimits caps expansion at what the manifest recorded.
func manifestLimits(m Manifest, limits Limits) Limits {
	limits = limits.orDefault()
	if m.Archive.UncompressedBytes < limits.MaxBytes {
		limits.MaxBytes = m.Archive.UncompressedBytes
	}
	if m.Archive.Entries < limits.MaxEntries {
		limits.MaxEntries = m.Archive.Entries
	}
	return limits
}

// VerifyArchive checks an archive's bytes, digest and entries against its manifest.
func VerifyArchive(m Manifest, archive io.Reader, limits Limits) (Stats, error) {
	if err := m.Validate(); err != nil {
		return Stats{}, err
	}
	d := newDigest()
	stats, err := walk(io.TeeReader(io.LimitReader(archive, m.Archive.SizeBytes+1), d), manifestLimits(m, limits), func(string, *tar.Header, io.Reader) error { return nil })
	if err != nil {
		return stats, err
	}
	if _, err := io.Copy(d, io.LimitReader(archive, m.Archive.SizeBytes+1-d.n)); err != nil {
		return stats, err
	}
	switch {
	case d.n != m.Archive.SizeBytes:
		return stats, fmt.Errorf("archive is %d bytes, manifest records %d", d.n, m.Archive.SizeBytes)
	case d.digest() != m.Archive.Digest:
		return stats, errors.New("archive digest does not match the manifest")
	case stats.Entries != m.Archive.Entries || stats.UncompressedBytes != m.Archive.UncompressedBytes:
		return stats, errors.New("archive contents do not match the manifest")
	}
	return stats, nil
}

// Unpack verifies and extracts an archive into an empty directory. Every path
// is resolved inside dir, so entries cannot write outside it.
func Unpack(m Manifest, archive io.Reader, dir string, limits Limits) (Stats, error) {
	if err := m.Validate(); err != nil {
		return Stats{}, err
	}
	if entries, err := os.ReadDir(dir); err != nil {
		return Stats{}, err
	} else if len(entries) > 0 {
		return Stats{}, fmt.Errorf("%s is not empty", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Stats{}, err
	}
	defer root.Close()
	d := newDigest()
	stats, err := walk(io.TeeReader(io.LimitReader(archive, m.Archive.SizeBytes+1), d), manifestLimits(m, limits), func(name string, h *tar.Header, r io.Reader) error {
		if name == "." {
			return nil
		}
		if parent := path.Dir(name); parent != "." {
			if err := root.MkdirAll(parent, 0o755); err != nil {
				return err
			}
		}
		mode := fs.FileMode(h.Mode) & fs.ModePerm
		switch h.Typeflag {
		case tar.TypeDir:
			return root.MkdirAll(name, mode|0o700)
		case tar.TypeSymlink:
			return root.Symlink(h.Linkname, name)
		case tar.TypeLink:
			target, _ := entryName(h.Linkname)
			return root.Link(target, name)
		}
		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode|0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, r)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		return err
	})
	if err != nil {
		return stats, err
	}
	if d.n != m.Archive.SizeBytes || d.digest() != m.Archive.Digest {
		return stats, errors.New("archive digest does not match the manifest; discard the extracted files")
	}
	return stats, nil
}
