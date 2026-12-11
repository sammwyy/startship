package server

import (
	"archive/zip"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type gatedMutationBody struct {
	started, released chan struct{}
}

func (g gatedMutationBody) Read([]byte) (int, error) {
	close(g.started)
	<-g.released
	return 0, io.EOF
}

func serveMutationRequest(h http.Handler, r *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		done <- w
	}()
	return done
}

func awaitMutationResponse(t *testing.T, done <-chan *httptest.ResponseRecorder, status int) {
	t.Helper()
	select {
	case w := <-done:
		if w.Code != status {
			t.Fatalf("got %d, want %d: %s", w.Code, status, w.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("request blocked")
	}
}

func signedMutationWebhook(project Record, body string, reader io.Reader) *http.Request {
	r := httptest.NewRequest("POST", "/api/webhooks/github/"+project.ID, reader)
	mac := hmac.New(sha256.New, []byte(project.WebhookSecret))
	_, _ = io.WriteString(mac, body)
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	r.Header.Set("X-GitHub-Event", "push")
	return r
}

func TestTransferLockDoesNotCoverRequestReads(t *testing.T) {
	f := newRBACFixture(t)
	hook := f.second
	hook.WebhookSecret = "fixture-webhook-secret"
	if err := f.a.store.Save(hook); err != nil {
		t.Fatal(err)
	}
	const payload = `{"ref":"refs/heads/main"}`
	projectURL := "/api/projects/" + f.project.ID
	mutation := func(path string, reader io.Reader) *http.Request {
		r := httptest.NewRequest("PATCH", path, reader)
		r.AddCookie(f.alice)
		return r
	}

	var data bytes.Buffer
	form := multipart.NewWriter(&data)
	if err := form.WriteField("project", "{}"); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("archive", "website.zip")
	if err != nil {
		t.Fatal(err)
	}
	zipStart := data.Len()
	z := zip.NewWriter(part)
	file, err := z.Create("index.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, "ok"); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		slow func(io.Reader) *http.Request
	}{
		{"project JSON", func(gate io.Reader) *http.Request {
			return mutation(projectURL, io.MultiReader(gate, strings.NewReader(`{"name":"slow JSON"}`)))
		}},
		{"project upload", func(gate io.Reader) *http.Request {
			reader := io.MultiReader(bytes.NewReader(data.Bytes()[:zipStart]), gate, bytes.NewReader(data.Bytes()[zipStart:]))
			r := mutation(projectURL, reader)
			r.Header.Set("Content-Type", form.FormDataContentType())
			return r
		}},
		{"project webhook", func(gate io.Reader) *http.Request {
			return signedMutationWebhook(hook, payload, io.MultiReader(gate, strings.NewReader(payload)))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gate := gatedMutationBody{make(chan struct{}), make(chan struct{})}
			release := sync.OnceFunc(func() { close(gate.released) })
			defer release()
			done := serveMutationRequest(f.h, tc.slow(gate))
			select {
			case <-gate.started:
			case <-time.After(3 * time.Second):
				t.Fatal("request never started reading its body")
			}
			other := mutation("/api/projects/"+hook.ID, strings.NewReader(`{"name":"fast mutation"}`))
			awaitMutationResponse(t, serveMutationRequest(f.h, other), 200)
			awaitMutationResponse(t, serveMutationRequest(f.h, signedMutationWebhook(hook, payload, strings.NewReader(payload))), 200)
			release()
			awaitMutationResponse(t, done, 200)
		})
	}
}

func TestWebhookRejectsInvalidSignatureWithoutTransferLock(t *testing.T) {
	f := newRBACFixture(t)
	project := f.project
	project.WebhookSecret = "fixture-webhook-secret"
	if err := f.a.store.Save(project); err != nil {
		t.Fatal(err)
	}
	const payload = `{"ref":"refs/heads/main"}`
	r := signedMutationWebhook(project, payload, strings.NewReader(payload+" "))
	f.a.transferMu.Lock()
	defer f.a.transferMu.Unlock()
	awaitMutationResponse(t, serveMutationRequest(f.h, r), 401)
}

type shortMutationDeadlineWriter struct {
	http.ResponseWriter
}

func (w shortMutationDeadlineWriter) SetReadDeadline(deadline time.Time) error {
	if maxDeadline := time.Now().Add(100 * time.Millisecond); deadline.After(maxDeadline) {
		deadline = maxDeadline
	}
	return http.NewResponseController(w.ResponseWriter).SetReadDeadline(deadline)
}

func TestMutationBodyReadDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := readMutationBody(shortMutationDeadlineWriter{w}, r, mutationBodyLimit); err != nil {
			fail(w, 400, "invalid JSON")
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	reader, writer := io.Pipe()
	defer writer.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	response, err := client.Post(server.URL, "application/json", reader)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 400 {
		t.Fatal(response.Status)
	}
}
