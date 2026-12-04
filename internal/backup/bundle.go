package backup

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// WriteBundle writes a downloadable bundle: a tar holding the manifest and
// then the archive, verifiable offline without the original database.
func WriteBundle(w io.Writer, m Manifest, archive io.Reader) error {
	b, err := m.Marshal()
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	if err := tw.WriteHeader(&tar.Header{Name: ManifestName, Mode: 0o644, Size: int64(len(b)), ModTime: m.CompletedAt, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := tw.Write(b); err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: ArchiveName, Mode: 0o644, Size: m.Archive.SizeBytes, ModTime: m.CompletedAt, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if n, err := io.Copy(tw, io.LimitReader(archive, m.Archive.SizeBytes)); err != nil {
		return err
	} else if n != m.Archive.SizeBytes {
		return fmt.Errorf("archive ended after %d of %d bytes", n, m.Archive.SizeBytes)
	}
	return tw.Close()
}

// OpenBundle reads a bundle's manifest and returns a reader positioned at its archive.
func OpenBundle(r io.Reader) (Manifest, io.Reader, error) {
	tr := tar.NewReader(r)
	h, err := tr.Next()
	if err != nil || h.Name != ManifestName || h.Typeflag != tar.TypeReg {
		return Manifest{}, nil, errors.New("not a Startship backup bundle")
	}
	m, err := ParseManifest(tr)
	if err != nil {
		return m, nil, err
	}
	h, err = tr.Next()
	if err != nil || h.Name != ArchiveName || h.Typeflag != tar.TypeReg || h.Size != m.Archive.SizeBytes {
		return m, nil, errors.New("bundle archive is missing or does not match the manifest")
	}
	return m, tr, nil
}

// OpenArtifact opens a downloaded bundle file, or a directory copied from a
// destination that holds manifest.json and data.tar.gz.
func OpenArtifact(p string) (Manifest, io.Reader, io.Closer, error) {
	info, err := os.Stat(p)
	if err != nil {
		return Manifest{}, nil, nil, err
	}
	if info.IsDir() {
		mf, err := os.Open(filepath.Join(p, ManifestName))
		if err != nil {
			return Manifest{}, nil, nil, err
		}
		m, err := ParseManifest(mf)
		mf.Close()
		if err != nil {
			return m, nil, nil, err
		}
		f, err := os.Open(filepath.Join(p, ArchiveName))
		return m, f, f, err
	}
	f, err := os.Open(p)
	if err != nil {
		return Manifest{}, nil, nil, err
	}
	m, r, err := OpenBundle(f)
	if err != nil {
		f.Close()
		return m, nil, nil, err
	}
	return m, r, f, nil
}

// BundleName is the download file name for a backup.
func BundleName(m Manifest) string {
	name := m.Target.Name
	if name == "" {
		name = "backup"
	}
	return fmt.Sprintf("%s-%s.startship-backup", name, m.CompletedAt.UTC().Format("20060102-150405"))
}
