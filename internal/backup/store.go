package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Store is an object store a backup destination writes to. Put must be
// atomic: a key is either absent or holds the complete object.
type Store interface {
	Put(ctx context.Context, key string, r io.Reader) (int64, error)
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Stat(ctx context.Context, key string) (int64, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]string, error)
	// Abort discards staged or incomplete uploads for a key.
	Abort(ctx context.Context, key string) error
}

var ErrNotFound = errors.New("object not found")

// TransientError marks a failure worth retrying.
type TransientError struct{ Err error }

func (e TransientError) Error() string { return e.Err.Error() }
func (e TransientError) Unwrap() error { return e.Err }

func IsTransient(err error) bool {
	var t TransientError
	return errors.As(err, &t) || errors.Is(err, context.DeadlineExceeded)
}

func validKey(key string) error {
	if key == "" || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") || path.Clean(key) != key || key == ".." || strings.HasPrefix(key, "../") {
		return fmt.Errorf("invalid object key %q", key)
	}
	return nil
}

const stagingMarker = ".part-"

// Local stores objects under a directory. Writes go to a staging file in the
// same directory and are renamed into place once synced. It is not disaster
// recovery unless the directory is a mount that survives the host.
type Local struct{ Dir string }

func (l Local) root() (*os.Root, error) {
	if !filepath.IsAbs(l.Dir) {
		return nil, errors.New("local destination path must be absolute")
	}
	return os.OpenRoot(l.Dir)
}

func (l Local) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	if err := validKey(key); err != nil {
		return 0, err
	}
	root, err := l.root()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	if err := root.MkdirAll(path.Dir(key), 0o750); err != nil {
		return 0, err
	}
	suffix := make([]byte, 6)
	rand.Read(suffix)
	staging := key + stagingMarker + hex.EncodeToString(suffix)
	f, err := root.OpenFile(staging, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, contextReader{ctx, r})
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = root.Rename(staging, key)
	}
	if err != nil {
		root.Remove(staging)
		return n, err
	}
	if dir, err := root.Open(path.Dir(key)); err == nil {
		dir.Sync()
		dir.Close()
	}
	return n, nil
}

func (l Local) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if err := validKey(key); err != nil {
		return nil, err
	}
	root, err := l.root()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(key)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return f, err
}

func (l Local) Stat(_ context.Context, key string) (int64, error) {
	if err := validKey(key); err != nil {
		return 0, err
	}
	root, err := l.root()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	info, err := root.Stat(key)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, ErrNotFound
	}
	return info.Size(), nil
}

func (l Local) Delete(_ context.Context, key string) error {
	if err := validKey(key); err != nil {
		return err
	}
	root, err := l.root()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(key); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	root.Remove(path.Dir(key)) // only succeeds once the directory is empty
	return nil
}

func (l Local) List(_ context.Context, prefix string) ([]string, error) {
	root, err := l.root()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	start := "."
	if prefix != "" {
		if err := validKey(prefix); err != nil {
			return nil, err
		}
		start = prefix
	}
	out := []string{}
	err = fs.WalkDir(root.FS(), start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fs.SkipDir
			}
			return err
		}
		if d.Type().IsRegular() && !strings.Contains(path.Base(p), stagingMarker) {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

func (l Local) Abort(_ context.Context, key string) error {
	if err := validKey(key); err != nil {
		return err
	}
	root, err := l.root()
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), path.Dir(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), path.Base(key)+stagingMarker) {
			if err := root.Remove(path.Join(path.Dir(key), e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// StaleStaging removes staging files older than age under prefix.
func (l Local) StaleStaging(prefix string, age time.Duration) (int, error) {
	root, err := l.root()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	start, removed := ".", 0
	if prefix != "" {
		start = prefix
	}
	err = fs.WalkDir(root.FS(), start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fs.SkipDir
		}
		if info, e := d.Info(); e == nil && d.Type().IsRegular() && strings.Contains(path.Base(p), stagingMarker) && time.Since(info.ModTime()) > age {
			if root.Remove(p) == nil {
				removed++
			}
		}
		return nil
	})
	return removed, err
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
