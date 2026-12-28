package api

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	staticGzipMinBytes        = 256
	staticGzipMaxFileBytes    = 16 << 20
	staticGzipMaxCacheBytes   = 32 << 20
)

type staticGzipEntry struct {
	modTime  time.Time
	origSize int64
	mimeType string
	etag     string
	gzBytes  []byte
}

type staticGzipCache struct {
	mu         sync.RWMutex
	entries    map[string]*staticGzipEntry
	totalBytes int64
}

func (c *staticGzipCache) get(path string, modTime time.Time, origSize int64) *staticGzipEntry {
	c.mu.RLock()
	entry := c.entries[path]
	c.mu.RUnlock()
	if entry == nil || !entry.modTime.Equal(modTime) || entry.origSize != origSize {
		return nil
	}
	return entry
}

func (c *staticGzipCache) put(path string, entry *staticGzipEntry) {
	if entry == nil || int64(len(entry.gzBytes)) > staticGzipMaxCacheBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*staticGzipEntry)
	}
	if prev := c.entries[path]; prev != nil {
		c.totalBytes -= int64(len(prev.gzBytes))
		delete(c.entries, path)
	}
	if c.totalBytes+int64(len(entry.gzBytes)) > staticGzipMaxCacheBytes {
		c.entries = make(map[string]*staticGzipEntry)
		c.totalBytes = 0
	}
	c.entries[path] = entry
	c.totalBytes += int64(len(entry.gzBytes))
}

func isCompressibleStaticAsset(cleanPath string) bool {
	switch strings.ToLower(filepath.Ext(cleanPath)) {
	case ".html", ".htm", ".js", ".mjs", ".css", ".svg", ".json", ".webmanifest",
		".map", ".txt", ".xml", ".wasm", ".ttf", ".otf", ".eot":
		return true
	default:
		return false
	}
}

// acceptsGzip reports whether the request's Accept-Encoding header permits gzip.
func acceptsGzip(r *http.Request) bool {
	for _, header := range r.Header.Values("Accept-Encoding") {
		for _, part := range strings.Split(header, ",") {
			token := strings.TrimSpace(part)
			if token == "" {
				continue
			}
			encoding := token
			q := 1.0
			if semi := strings.IndexByte(token, ';'); semi >= 0 {
				encoding = strings.TrimSpace(token[:semi])
				params := token[semi+1:]
				for _, param := range strings.Split(params, ";") {
					kv := strings.SplitN(strings.TrimSpace(param), "=", 2)
					if len(kv) == 2 && strings.EqualFold(strings.TrimSpace(kv[0]), "q") {
						if parsed, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64); err == nil {
							q = parsed
						}
					}
				}
			}
			if strings.EqualFold(encoding, "gzip") {
				return q > 0
			}
		}
	}
	return false
}

func appendVaryAcceptEncoding(w http.ResponseWriter) {
	for _, existing := range w.Header().Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Accept-Encoding") {
				return
			}
		}
	}
	w.Header().Add("Vary", "Accept-Encoding")
}

func gzipBytes(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	if _, err := gw.Write(raw); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (h *HTTPHandler) serveStaticFile(w http.ResponseWriter, r *http.Request, cleanPath, assetPath string, info os.FileInfo) {
	if !h.GzipStatic || !isCompressibleStaticAsset(cleanPath) {
		http.ServeFile(w, r, assetPath)
		return
	}
	appendVaryAcceptEncoding(w)
	if r.Header.Get("Range") != "" || !acceptsGzip(r) || info.Size() < staticGzipMinBytes || info.Size() > staticGzipMaxFileBytes {
		http.ServeFile(w, r, assetPath)
		return
	}

	entry := h.staticGzip.get(assetPath, info.ModTime(), info.Size())
	if entry == nil {
		raw, err := os.ReadFile(assetPath)
		if err != nil {
			http.ServeFile(w, r, assetPath)
			return
		}
		compressed, err := gzipBytes(raw)
		if err != nil || len(compressed) >= len(raw) {
			http.ServeFile(w, r, assetPath)
			return
		}
		mimeType := mime.TypeByExtension(filepath.Ext(assetPath))
		if mimeType == "" {
			mimeType = http.DetectContentType(raw)
		}
		entry = &staticGzipEntry{
			modTime:  info.ModTime(),
			origSize: info.Size(),
			mimeType: mimeType,
			etag:     fmt.Sprintf(`W/"%x-%x-gz"`, info.Size(), info.ModTime().UnixNano()),
			gzBytes:  compressed,
		}
		h.staticGzip.put(assetPath, entry)
	}

	w.Header().Set("Content-Type", entry.mimeType)
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("ETag", entry.etag)
	http.ServeContent(w, r, filepath.Base(assetPath), entry.modTime, bytes.NewReader(entry.gzBytes))
}

func (h *HTTPHandler) writeStaticBytes(w http.ResponseWriter, r *http.Request, contentType string, content []byte) {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if h.GzipStatic {
		appendVaryAcceptEncoding(w)
		if acceptsGzip(r) && len(content) >= staticGzipMinBytes {
			if compressed, err := gzipBytes(content); err == nil && len(compressed) < len(content) {
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Length", strconv.Itoa(len(compressed)))
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(compressed)
				}
				return
			}
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(content)
	}
}
