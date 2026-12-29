package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/johannesboyne/gofakes3"
	"github.com/potibm/s3hog/internal/events"
	"github.com/potibm/s3hog/internal/model"
	"github.com/potibm/s3hog/internal/storage"
)

// previewMaxSize is the maximum object size (in bytes) that the web UI
// will load into a plain-text preview.
const previewMaxSize int64 = 50 * 1024

// previewExtensions is an allow-list of file extensions that may be previewed
// as plain text. Active content types (html, svg, js, ...) are intentionally
// excluded. Keep in sync with PREVIEW_EXTENSIONS in web/app.js.
var previewExtensions = map[string]struct{}{
	".txt":  {},
	".json": {},
	".xml":  {},
	".atom": {},
	".yaml": {},
	".yml":  {},
	".csv":  {},
	".md":   {},
	".log":  {},
	".ini":  {},
	".toml": {},
	".conf": {},
}

// UIHandler serves the web UI, REST API and SSE.
type UIHandler struct {
	backend *storage.Backend
	broker  *events.Broker
	webFS   http.FileSystem
}

func NewUIHandler(backend *storage.Backend, broker *events.Broker, webFS http.FileSystem) *UIHandler {
	return &UIHandler{backend: backend, broker: broker, webFS: webFS}
}

func (h *UIHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().
		Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'")

	p := r.URL.Path
	switch p {
	case "/api/buckets":
		h.handleBuckets(w, r)
	case "/api/objects":
		h.handleObjects(w, r)
	case "/download":
		h.handleDownload(w, r)
	case "/api/preview":
		h.handlePreview(w, r)
	case "/events":
		h.handleSSE(w, r)
	default:
		// static files
		http.FileServer(h.webFS).ServeHTTP(w, r)
	}
}

func (h *UIHandler) handleBuckets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)

		return
	}

	buckets, err := h.backend.ListBuckets()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)

		return
	}

	type b struct {
		Name         string `json:"name"`
		CreationDate string `json:"creationDate"`
	}

	out := make([]b, 0, len(buckets))
	for _, bb := range buckets {
		out = append(out, b{Name: bb.Name, CreationDate: bb.CreationDate.Time.UTC().Format(time.RFC3339)})
	}

	writeJSON(w, out)
}

func (h *UIHandler) handleObjects(w http.ResponseWriter, r *http.Request) {
	// Read-only: ignore any mutating methods.
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)

		return
	}

	bucketFilter := r.URL.Query().Get("bucket")

	const maxObjects = 10000

	buckets, err := h.backend.ListBuckets()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)

		return
	}

	objs := h.collectObjects(buckets, bucketFilter, maxObjects)

	if objs == nil {
		objs = []model.Object{}
	}

	sort.Slice(objs, func(i, j int) bool {
		if objs[i].Bucket != objs[j].Bucket {
			return objs[i].Bucket < objs[j].Bucket
		}

		return objs[i].Key < objs[j].Key
	})
	writeJSON(w, objs)
}

func (h *UIHandler) collectObjects(buckets []gofakes3.BucketInfo, bucketFilter string, maxObjects int) []model.Object {
	var objs []model.Object

	for _, bb := range buckets {
		if bucketFilter != "" && bb.Name != bucketFilter {
			continue
		}

		if len(objs) >= maxObjects {
			break
		}

		objs = appendBucketObjects(h, objs, bb.Name, maxObjects)
	}

	return objs
}

func appendBucketObjects(h *UIHandler, objs []model.Object, bucket string, maxObjects int) []model.Object {
	page := gofakes3.ListBucketPage{}
	for {
		ol, err := h.backend.ListBucket(bucket, nil, page)
		if err != nil {
			break
		}

		for _, c := range ol.Contents {
			if len(objs) >= maxObjects {
				break
			}

			objs = append(objs, model.Object{
				Bucket:       bucket,
				Key:          c.Key,
				Size:         c.Size,
				LastModified: c.LastModified.Time,
				ETag:         c.ETag,
			})
		}

		if !ol.IsTruncated {
			break
		}

		if ol.NextMarker == "" {
			break
		}

		page.Marker = ol.NextMarker
		page.HasMarker = true
	}

	return objs
}

func (h *UIHandler) handleDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)

		return
	}

	bucket := r.URL.Query().Get("bucket")

	key := r.URL.Query().Get("key")
	if bucket == "" || key == "" {
		http.Error(w, "missing bucket/key", http.StatusBadRequest)

		return
	}

	obj, err := h.backend.GetObject(bucket, key, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)

		return
	}
	defer obj.Contents.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", path.Base(key)))

	if obj.Size > 0 {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", obj.Size))
	}

	_, _ = io.Copy(w, obj.Contents)
}

func (h *UIHandler) handlePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)

		return
	}

	bucket := r.URL.Query().Get("bucket")

	key := r.URL.Query().Get("key")
	if bucket == "" || key == "" {
		http.Error(w, "missing bucket/key", http.StatusBadRequest)

		return
	}

	// Always serve previews as inert plain text: never reflect stored content
	// as an active content type, and block sniffing/rendering entirely.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")

	ext := strings.ToLower(path.Ext(key))
	if _, ok := previewExtensions[ext]; !ok {
		http.Error(w, "preview not supported for this file type", http.StatusUnsupportedMediaType)

		return
	}

	obj, err := h.backend.GetObject(bucket, key, nil)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)

		return
	}
	defer obj.Contents.Close()

	if obj.Size > previewMaxSize {
		http.Error(w, "file too large for preview", http.StatusRequestEntityTooLarge)

		return
	}

	// Read at most previewMaxSize+1 bytes so we never buffer more than the
	// limit, even if the reported size is missing or stale.
	data, err := io.ReadAll(io.LimitReader(obj.Contents, previewMaxSize+1))
	if err != nil {
		http.Error(w, "failed to read object", http.StatusInternalServerError)

		return
	}

	if int64(len(data)) > previewMaxSize {
		http.Error(w, "file too large for preview", http.StatusRequestEntityTooLarge)

		return
	}

	if !utf8.Valid(data) {
		http.Error(w, "file is not valid UTF-8 text", http.StatusUnsupportedMediaType)

		return
	}

	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (h *UIHandler) handleSSE(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)

		return
	}

	ch := h.broker.Subscribe()
	defer h.broker.Unsubscribe(ch)
	// initial ping
	fmt.Fprintf(w, "event: ping\ndata: {}\n\n")
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case e, ok := <-ch:
			if !ok {
				return
			}

			data := events.Marshal(e)
			fmt.Fprintf(w, "event: change\ndata: %s\n\n", data)
			flusher.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// ensure path import used.
var _ = path.Base
