package httpx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestForbiddenJSON(t *testing.T) {
	w := httptest.NewRecorder()
	Forbidden(w)
	if w.Code != http.StatusForbidden || w.Header().Get("Content-Type") != "application/json" ||
		w.Body.String() != "{\"error\":\"you do not have permission to do that\"}\n" {
		t.Fatalf("unexpected response: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
}

func TestDecodeBodyLimit(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("\""+strings.Repeat("x", 1<<20)+"\""))
	var value string
	var size *http.MaxBytesError
	if err := Decode(httptest.NewRecorder(), r, &value); !errors.As(err, &size) || size.Limit != 1<<20 {
		t.Fatalf("expected a 1 MiB body limit, got %v", err)
	}
}
