package server

import (
	"bytes"
	"io"
	"net/http"
	"time"
)

const mutationBodyLimit = 1 << 20

func bodyReadDeadline(w http.ResponseWriter, timeout time.Duration) func() {
	rc := http.NewResponseController(w)
	if rc.SetReadDeadline(time.Now().Add(timeout)) != nil {
		return func() {}
	}
	return func() { _ = rc.SetReadDeadline(time.Time{}) }
}

func readMutationBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	clearDeadline := bodyReadDeadline(w, 15*time.Second)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		clearDeadline()
	}
	return body, err
}

func bufferMutationBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	if r.Body == http.NoBody {
		return nil, nil
	}
	body, err := readMutationBody(w, r, limit)
	if err == nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	return body, err
}

func decodeMutationBody(w http.ResponseWriter, r *http.Request, v any) error {
	if _, err := bufferMutationBody(w, r, mutationBodyLimit); err != nil {
		return err
	}
	return decode(w, r, v)
}
