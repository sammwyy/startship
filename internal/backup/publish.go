package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
)

var errUploadStopped = errors.New("upload stopped")

// Publish compresses a tar stream onto st, verifies the stored size and only
// then writes the manifest that makes the backup visible to readers.
func Publish(ctx context.Context, st Store, prefix string, m Manifest, tarStream io.Reader, limits Limits) (Manifest, error) {
	key := ArchiveKey(prefix, m.BackupID)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	var stats Stats
	go func() {
		var err error
		stats, err = Compress(pw, tarStream, limits)
		pw.CloseWithError(err)
		done <- err
	}()
	d := newDigest()
	n, err := st.Put(ctx, key, io.TeeReader(pr, d))
	pr.CloseWithError(errUploadStopped)
	captureErr := <-done
	if err == nil && captureErr != nil {
		err = captureErr
	}
	if err != nil {
		st.Abort(context.WithoutCancel(ctx), key)
		return m, err
	}
	m.Archive = Archive{Object: ArchiveName, Format: "tar", Compression: "gzip", Digest: d.digest(), SizeBytes: d.n, UncompressedBytes: stats.UncompressedBytes, Entries: stats.Entries}
	if n != d.n {
		return m, TransientError{fmt.Errorf("stored %d of %d bytes", n, d.n)}
	}
	if size, err := st.Stat(ctx, key); err != nil || size != d.n {
		if err == nil {
			err = TransientError{fmt.Errorf("stored object is %d bytes, expected %d", size, d.n)}
		}
		return m, err
	}
	m.CompletedAt = time.Now().UTC()
	return m, nil
}

// Commit writes the manifest that publishes a verified archive.
func Commit(ctx context.Context, st Store, prefix string, m Manifest) error {
	b, err := m.Marshal()
	if err != nil {
		return err
	}
	_, err = st.Put(ctx, ManifestKey(prefix, m.BackupID), strings.NewReader(string(b)))
	return err
}

// Verify checks a stored archive. A quick check compares sizes; a full check
// downloads the archive and checks its digest and every entry.
func Verify(ctx context.Context, st Store, prefix string, m Manifest, full bool, limits Limits) error {
	key := ArchiveKey(prefix, m.BackupID)
	size, err := st.Stat(ctx, key)
	if err != nil {
		return err
	}
	if size != m.Archive.SizeBytes {
		return fmt.Errorf("stored archive is %d bytes, manifest records %d", size, m.Archive.SizeBytes)
	}
	if !full {
		return nil
	}
	r, err := st.Get(ctx, key)
	if err != nil {
		return err
	}
	defer r.Close()
	_, err = VerifyArchive(m, contextReader{ctx, r}, limits)
	return err
}

// ReadManifest loads and validates a stored manifest.
func ReadManifest(ctx context.Context, st Store, prefix, id string) (Manifest, error) {
	r, err := st.Get(ctx, ManifestKey(prefix, id))
	if err != nil {
		return Manifest{}, err
	}
	defer r.Close()
	m, err := ParseManifest(r)
	if err == nil && m.BackupID != id {
		err = errors.New("manifest backup id does not match its location")
	}
	return m, err
}

// Discover lists the ids of completed backups under prefix: only those with
// a manifest, never partial uploads.
func Discover(ctx context.Context, st Store, prefix string) ([]string, error) {
	keys, err := st.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, key := range keys {
		rel := strings.TrimPrefix(key, prefix)
		rel = strings.TrimPrefix(rel, "/")
		if dir, name := path.Split(rel); name == ManifestName && ValidID(strings.TrimSuffix(dir, "/")) && !strings.Contains(strings.TrimSuffix(dir, "/"), "/") {
			out = append(out, strings.TrimSuffix(dir, "/"))
		}
	}
	return out, nil
}

// Remove deletes a backup, manifest first so readers never see a manifest
// without its archive.
func Remove(ctx context.Context, st Store, prefix, id string) error {
	if err := st.Delete(ctx, ManifestKey(prefix, id)); err != nil {
		return err
	}
	if err := st.Abort(ctx, ArchiveKey(prefix, id)); err != nil {
		return err
	}
	return st.Delete(ctx, ArchiveKey(prefix, id))
}
