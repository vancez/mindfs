package api

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gunzipBody(t *testing.T, data []byte) string {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gr.Close()
	raw, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	return string(raw)
}

func TestStaticGzipDisabledByDefault(t *testing.T) {
	staticDir := t.TempDir()
	js := strings.Repeat("console.log('hello mindfs');\n", 100)
	if err := os.WriteFile(filepath.Join(staticDir, "app.js"), []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	handler := &HTTPHandler{StaticDir: staticDir, GzipStatic: false}
	req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	resp := httptest.NewRecorder()

	if !handler.serveStaticAsset(resp, req) {
		t.Fatal("expected static asset to be served")
	}
	if resp.Header().Get("Content-Encoding") != "" {
		t.Fatalf("unexpected Content-Encoding: %q", resp.Header().Get("Content-Encoding"))
	}
	if resp.Body.String() != js {
		t.Fatalf("body mismatch: len=%d want=%d", resp.Body.Len(), len(js))
	}
}

func TestStaticGzipCompressesAndCachesAssets(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(staticDir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	jsPath := filepath.Join(staticDir, "assets", "bundle.js")
	js := strings.Repeat("export const mindfs = 'compressed';\n", 200)
	if err := os.WriteFile(jsPath, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	handler := &HTTPHandler{StaticDir: staticDir, GzipStatic: true}

	req := httptest.NewRequest(http.MethodGet, "/assets/bundle.js", nil)
	req.Header.Set("Accept-Encoding", "br, gzip;q=0.8")
	resp := httptest.NewRecorder()
	if !handler.serveStaticAsset(resp, req) {
		t.Fatal("expected static asset to be served")
	}
	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.Code)
	}
	if got := resp.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := resp.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", got)
	}
	if got := resp.Header().Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Fatalf("Content-Type = %q, want javascript", got)
	}
	if resp.Body.Len() >= len(js)/4 {
		t.Fatalf("expected strong gzip compression: wire=%d raw=%d", resp.Body.Len(), len(js))
	}
	if got := gunzipBody(t, resp.Body.Bytes()); got != js {
		t.Fatalf("gunzipped body mismatch")
	}
	etag := resp.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header on gzipped static asset")
	}

	// Conditional request with matching ETag returns 304.
	condReq := httptest.NewRequest(http.MethodGet, "/assets/bundle.js", nil)
	condReq.Header.Set("Accept-Encoding", "gzip")
	condReq.Header.Set("If-None-Match", etag)
	condResp := httptest.NewRecorder()
	handler.serveStaticAsset(condResp, condReq)
	if condResp.Code != http.StatusNotModified {
		t.Fatalf("conditional status = %d, want 304", condResp.Code)
	}
	if condResp.Body.Len() != 0 {
		t.Fatalf("304 response should have empty body, got %d bytes", condResp.Body.Len())
	}

	// Updating the file invalidates the cache.
	updatedJS := strings.Repeat("export const mindfs = 'v2-updated';\n", 220)
	if err := os.WriteFile(jsPath, []byte(updatedJS), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(jsPath, future, future); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/assets/bundle.js", nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	resp2 := httptest.NewRecorder()
	handler.serveStaticAsset(resp2, req2)
	if got := gunzipBody(t, resp2.Body.Bytes()); got != updatedJS {
		t.Fatal("expected updated file content after cache invalidation")
	}
	if resp2.Header().Get("ETag") == etag {
		t.Fatal("expected new ETag after file update")
	}
}

func TestStaticGzipSkipsIncompatibleCases(t *testing.T) {
	staticDir := t.TempDir()
	js := strings.Repeat("console.log('mindfs');\n", 100)
	if err := os.WriteFile(filepath.Join(staticDir, "app.js"), []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "tiny.js"), []byte("var x=1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "logo.png"), bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 200), 0o644); err != nil {
		t.Fatal(err)
	}
	handler := &HTTPHandler{StaticDir: staticDir, GzipStatic: true}

	t.Run("q_zero_rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
		req.Header.Set("Accept-Encoding", "gzip;q=0, identity")
		resp := httptest.NewRecorder()
		handler.serveStaticAsset(resp, req)
		if resp.Header().Get("Content-Encoding") != "" {
			t.Fatalf("unexpected gzip for q=0: %q", resp.Header().Get("Content-Encoding"))
		}
		if !strings.Contains(resp.Header().Get("Vary"), "Accept-Encoding") {
			t.Fatalf("expected Vary: Accept-Encoding")
		}
		if resp.Body.String() != js {
			t.Fatal("body mismatch")
		}
	})

	t.Run("range_request_bypassed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("Range", "bytes=0-15")
		resp := httptest.NewRecorder()
		handler.serveStaticAsset(resp, req)
		if resp.Code != http.StatusPartialContent {
			t.Fatalf("range status = %d, want 206", resp.Code)
		}
		if resp.Header().Get("Content-Encoding") != "" {
			t.Fatalf("unexpected gzip on range response")
		}
		if resp.Body.String() != js[:16] {
			t.Fatalf("range body = %q, want %q", resp.Body.String(), js[:16])
		}
	})

	t.Run("tiny_file_skipped", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/tiny.js", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		resp := httptest.NewRecorder()
		handler.serveStaticAsset(resp, req)
		if resp.Header().Get("Content-Encoding") != "" {
			t.Fatalf("tiny file should not be gzipped")
		}
		if resp.Body.String() != "var x=1;" {
			t.Fatalf("body = %q", resp.Body.String())
		}
	})

	t.Run("precompressed_png_skipped", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/logo.png", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		resp := httptest.NewRecorder()
		handler.serveStaticAsset(resp, req)
		if resp.Header().Get("Content-Encoding") != "" {
			t.Fatalf("png should not be gzipped")
		}
	})
}

func TestStaticGzipCompressesIndexHTMLAndHeadRequest(t *testing.T) {
	staticDir := t.TempDir()
	html := `<!doctype html><html><head><title>MindFS</title></head><body>` + strings.Repeat("<p>MindFS Workspace</p>", 50) + `</body></html>`
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte(html), 0o644); err != nil {
		t.Fatal(err)
	}
	handler := &HTTPHandler{StaticDir: staticDir, GzipStatic: true, UITitle: "MindFS-Lab"}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp := httptest.NewRecorder()
	if !handler.serveStaticAsset(resp, req) {
		t.Fatal("expected index.html to be served")
	}
	if resp.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", resp.Header().Get("Content-Encoding"))
	}
	got := gunzipBody(t, resp.Body.Bytes())
	if !strings.Contains(got, "<title>MindFS-Lab</title>") {
		t.Fatalf("expected rewritten title in gzipped index.html: %s", got[:120])
	}

	headReq := httptest.NewRequest(http.MethodHead, "/", nil)
	headReq.Header.Set("Accept-Encoding", "gzip")
	headResp := httptest.NewRecorder()
	handler.serveStaticAsset(headResp, headReq)
	if headResp.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("HEAD Content-Encoding = %q, want gzip", headResp.Header().Get("Content-Encoding"))
	}
	if headResp.Body.Len() != 0 {
		t.Fatalf("HEAD response should not write body, got %d bytes", headResp.Body.Len())
	}
}
