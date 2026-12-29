package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/potibm/s3hog/internal/storage"
)

func newPreviewTestHandler(t *testing.T) *UIHandler {
	t.Helper()

	backend, err := storage.New(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}

	if err := backend.CreateBucket("b"); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	return NewUIHandler(backend, nil, nil)
}

func putPreviewObject(t *testing.T, h *UIHandler, key string, data []byte) {
	t.Helper()

	if _, err := h.backend.PutObject("b", key, nil, bytes.NewReader(data), int64(len(data)), nil); err != nil {
		t.Fatalf("PutObject(%q): %v", key, err)
	}
}

func previewRequest(t *testing.T, h *UIHandler, bucket, key, method string) *httptest.ResponseRecorder {
	t.Helper()

	q := url.Values{}

	if bucket != "" {
		q.Set("bucket", bucket)
	}

	if key != "" {
		q.Set("key", key)
	}

	req := httptest.NewRequest(method, "/api/preview?"+q.Encode(), http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func TestPreviewPlainTextHeadersAndBody(t *testing.T) {
	h := newPreviewTestHandler(t)
	putPreviewObject(t, h, "dir/hello.txt", []byte("hello world"))

	rec := previewRequest(t, h, "b", "dir/hello.txt", http.MethodGet)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/plain; charset=utf-8", got)
	}

	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}

	if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "default-src 'none'") {
		t.Errorf("Content-Security-Policy = %q, want default-src 'none'", got)
	}

	if got := rec.Body.String(); got != "hello world" {
		t.Errorf("body = %q, want %q", got, "hello world")
	}
}

func TestPreviewRejectsActiveAndUnknownExtensions(t *testing.T) {
	h := newPreviewTestHandler(t)

	keys := []string{"page.html", "page.htm", "image.svg", "script.js", "style.css", "noext", "data.bin"}
	for _, key := range keys {
		putPreviewObject(t, h, key, []byte("<script>alert(1)</script>"))

		rec := previewRequest(t, h, "b", key, http.MethodGet)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s: status = %d, want %d", key, rec.Code, http.StatusUnsupportedMediaType)
		}

		if strings.Contains(rec.Body.String(), "<script>") {
			t.Errorf("%s: response leaked file content", key)
		}
	}
}

func TestPreviewExtensionIsCaseInsensitive(t *testing.T) {
	h := newPreviewTestHandler(t)
	putPreviewObject(t, h, "README.TXT", []byte("ok"))

	rec := previewRequest(t, h, "b", "README.TXT", http.MethodGet)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestPreviewRejectsTooLargeObjects(t *testing.T) {
	h := newPreviewTestHandler(t)
	putPreviewObject(t, h, "big.txt", bytes.Repeat([]byte("a"), int(previewMaxSize)+1))

	rec := previewRequest(t, h, "b", "big.txt", http.MethodGet)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
	}
}

func TestPreviewAllowsExactLimit(t *testing.T) {
	h := newPreviewTestHandler(t)
	putPreviewObject(t, h, "limit.txt", bytes.Repeat([]byte("a"), int(previewMaxSize)))

	rec := previewRequest(t, h, "b", "limit.txt", http.MethodGet)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	if int64(rec.Body.Len()) != previewMaxSize {
		t.Fatalf("body length = %d, want %d", rec.Body.Len(), previewMaxSize)
	}
}

func TestPreviewRejectsNonUTF8Content(t *testing.T) {
	h := newPreviewTestHandler(t)
	putPreviewObject(t, h, "binary.txt", []byte{0xff, 0xfe, 0x00, 0x01})

	rec := previewRequest(t, h, "b", "binary.txt", http.MethodGet)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnsupportedMediaType)
	}
}

func TestPreviewMethodAndParameterValidation(t *testing.T) {
	h := newPreviewTestHandler(t)
	putPreviewObject(t, h, "a.txt", []byte("x"))

	if rec := previewRequest(t, h, "b", "a.txt", http.MethodPost); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}

	if rec := previewRequest(t, h, "", "a.txt", http.MethodGet); rec.Code != http.StatusBadRequest {
		t.Errorf("missing bucket status = %d, want %d", rec.Code, http.StatusBadRequest)
	}

	if rec := previewRequest(t, h, "b", "", http.MethodGet); rec.Code != http.StatusBadRequest {
		t.Errorf("missing key status = %d, want %d", rec.Code, http.StatusBadRequest)
	}

	if rec := previewRequest(t, h, "b", "missing.txt", http.MethodGet); rec.Code != http.StatusNotFound {
		t.Errorf("missing object status = %d, want %d", rec.Code, http.StatusNotFound)
	}
}
