package updater

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDownloadTarGzSizeLimit(t *testing.T) {
	origLimit := maxDownloadSize
	maxDownloadSize = 64
	t.Cleanup(func() { maxDownloadSize = origLimit })

	t.Run("rejects_oversized_content_length_without_retry", func(t *testing.T) {
		var attempts atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			payload := bytes.Repeat([]byte("A"), 128)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			_, _ = w.Write(payload)
		}))
		defer ts.Close()

		path, err := DownloadTarGz(context.Background(), ts.URL, "test-app", 3)
		if err == nil || !strings.Contains(err.Error(), "exceeds max download size") {
			t.Fatalf("expected max download size error, got path=%q err=%v", path, err)
		}
		if got := attempts.Load(); got != 1 {
			t.Errorf("expected 1 attempt (no retry), got %d", got)
		}
	})

	t.Run("rejects_oversized_chunked_stream_without_retry", func(t *testing.T) {
		var attempts atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			_, _ = w.Write(bytes.Repeat([]byte("B"), 128))
		}))
		defer ts.Close()

		path, err := DownloadTarGz(context.Background(), ts.URL, "test-app", 3)
		if err == nil || !strings.Contains(err.Error(), "hard limit exceeded") {
			t.Fatalf("expected hard limit exceeded error, got path=%q err=%v", path, err)
		}
		if got := attempts.Load(); got != 1 {
			t.Errorf("expected 1 attempt (no retry), got %d", got)
		}
	})
}
