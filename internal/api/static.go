package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

var mimeOverrides = map[string]string{
	".html":        "text/html; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".js":          "application/javascript; charset=utf-8",
	".mjs":         "application/javascript; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".webmanifest": "application/manifest+json; charset=utf-8",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".webp":        "image/webp",
	".ico":         "image/x-icon",
	".wasm":        "application/wasm",
}

var blockedStaticExt = map[string]bool{
	".map": true,
	".ts":  true,
	".go":  true,
	".bak": true,
	".swp": true,
}

var reAssetQueryPlaceholder = regexp.MustCompile(`([./A-Za-z0-9_-]+)\?v=__ASSET_V__`)

type staticAsset struct {
	raw         []byte
	gz          []byte
	etag        string
	contentType string
	version     string
	isNoCache   bool
}

// StaticHandler serves embedded static assets with boot-computed SHA-256 cache busting,
// pre-compressed gzip slices, ETag 304 support, and immutable caching for versioned URLs.
type StaticHandler struct {
	bootVersion string
	basePath    string
	assets      map[string]*staticAsset
	fileHashes  map[string]string
}

// NewStaticHandler walks staticFS once at boot, computes SHA-256 asset hashes,
// rewrites __ASSET_V__ in index.html and sw.js, and pre-compresses assets > 1 KiB.
func NewStaticHandler(staticFS fs.FS, basePath string) (*StaticHandler, error) {
	if staticFS == nil {
		return nil, fmt.Errorf("api: staticFS must not be nil")
	}
	subFS := staticFS
	if _, err := fs.Stat(staticFS, "index.html"); err != nil {
		if _, subErr := fs.Stat(staticFS, "static/index.html"); subErr == nil {
			sub, err := fs.Sub(staticFS, "static")
			if err != nil {
				return nil, fmt.Errorf("api: sub static fs: %w", err)
			}
			subFS = sub
		}
	}

	rawFiles := make(map[string][]byte)
	var paths []string
	err := fs.WalkDir(subFS, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != "." && strings.HasPrefix(path.Base(p), ".") {
				return fs.SkipDir
			}
			return nil
		}
		clean := path.Clean(p)
		for _, seg := range strings.Split(clean, "/") {
			if strings.HasPrefix(seg, ".") {
				return nil
			}
		}
		data, readErr := fs.ReadFile(subFS, clean)
		if readErr != nil {
			return readErr
		}
		rawFiles[clean] = data
		paths = append(paths, clean)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("api: walk static fs: %w", err)
	}
	sort.Strings(paths)

	fileHashes := make(map[string]string, len(paths))
	manifestDigest := sha256.New()
	for _, p := range paths {
		sum := sha256.Sum256(rawFiles[p])
		short := hex.EncodeToString(sum[:])[:8]
		fileHashes[p] = short
		_, _ = fmt.Fprintf(manifestDigest, "%s:%s\n", p, short)
	}
	bootVersion := "00000000"
	if len(paths) > 0 {
		bootVersion = hex.EncodeToString(manifestDigest.Sum(nil))[:8]
	}

	normBase := normalizeBasePath(basePath)
	assets := make(map[string]*staticAsset, len(paths))
	for _, p := range paths {
		content := rawFiles[p]
		switch p {
		case "index.html":
			content = rewriteIndexHTML(content, bootVersion, fileHashes, normBase)
		case "sw.js":
			content = bytes.ReplaceAll(content, []byte("__ASSET_V__"), []byte(bootVersion))
		}

		var gz []byte
		if len(content) > 1024 {
			var buf bytes.Buffer
			zw, zerr := gzip.NewWriterLevel(&buf, 5)
			if zerr == nil {
				_, _ = zw.Write(content)
				_ = zw.Close()
				gz = buf.Bytes()
			}
		}

		sum := sha256.Sum256(content)
		etag := fmt.Sprintf("\"%s\"", hex.EncodeToString(sum[:])[:16])
		assets[p] = &staticAsset{
			raw:         content,
			gz:          gz,
			etag:        etag,
			contentType: mimeForStaticPath(p),
			version:     fileHashes[p],
			isNoCache:   p == "index.html" || p == "sw.js",
		}
	}

	return &StaticHandler{
		bootVersion: bootVersion,
		basePath:    normBase,
		assets:      assets,
		fileHashes:  fileHashes,
	}, nil
}

// BootVersion returns the boot-computed 8-hex manifest version.
func (h *StaticHandler) BootVersion() string {
	return h.bootVersion
}

func rewriteIndexHTML(raw []byte, bootVersion string, fileHashes map[string]string, basePath string) []byte {
	text := string(raw)
	text = reAssetQueryPlaceholder.ReplaceAllStringFunc(text, func(match string) string {
		sub := reAssetQueryPlaceholder.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		origURL := sub[1]
		key := strings.TrimPrefix(strings.TrimPrefix(origURL, "./"), "/")
		key = strings.TrimPrefix(key, "static/")
		ver := fileHashes[key]
		if ver == "" {
			ver = bootVersion
		}
		return origURL + "?v=" + ver
	})
	text = strings.ReplaceAll(text, "__ASSET_V__", bootVersion)

	if basePath != "/" && !strings.Contains(text, `name="base-path"`) {
		meta := `<meta name="base-path" content="` + html.EscapeString(basePath) + `">`
		needle := `<meta name="asset-v"`
		if idx := strings.Index(text, needle); idx >= 0 {
			if end := strings.Index(text[idx:], ">"); end >= 0 {
				insertAt := idx + end + 1
				text = text[:insertAt] + "\n  " + meta + text[insertAt:]
			}
		} else if strings.Contains(text, "</head>") {
			text = strings.Replace(text, "</head>", "  "+meta+"\n</head>", 1)
		}
	}
	return []byte(text)
}

func mimeForStaticPath(p string) string {
	ext := strings.ToLower(path.Ext(p))
	if m, ok := mimeOverrides[ext]; ok {
		return m
	}
	if m := mime.TypeByExtension(ext); m != "" {
		return m
	}
	return "application/octet-stream"
}

func (h *StaticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		security.WriteJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	reqPath := r.URL.Path
	if reqPath == "" || reqPath == "/" {
		reqPath = "index.html"
	} else {
		reqPath = strings.TrimPrefix(reqPath, "/")
	}

	if strings.Contains(reqPath, "\\") {
		security.WriteJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	for _, seg := range strings.Split(reqPath, "/") {
		if seg == ".." || strings.HasPrefix(seg, ".") {
			security.WriteJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	clean := path.Clean(reqPath)
	if clean == "." || clean == "" {
		clean = "index.html"
	}
	clean = strings.TrimPrefix(clean, "static/")
	if blockedStaticExt[strings.ToLower(path.Ext(clean))] {
		security.WriteJSONError(w, http.StatusForbidden, "forbidden")
		return
	}

	asset, ok := h.assets[clean]
	if !ok {
		security.WriteJSONError(w, http.StatusNotFound, "not found")
		return
	}

	var cacheControl string
	if asset.isNoCache {
		cacheControl = "no-cache"
	} else {
		reqV := strings.TrimSpace(r.URL.Query().Get("v"))
		if reqV != "" && (reqV == asset.version || reqV == h.bootVersion) {
			cacheControl = "public, max-age=31536000, immutable"
		} else {
			cacheControl = "public, max-age=60"
		}
	}

	hdr := w.Header()
	hdr.Set("Content-Type", asset.contentType)
	hdr.Set("Cache-Control", cacheControl)
	hdr.Set("ETag", asset.etag)
	hdr.Set("Vary", "Accept-Encoding")

	if ifNoneMatch := strings.TrimSpace(r.Header.Get("If-None-Match")); ifNoneMatch != "" {
		if ifNoneMatch == asset.etag || ifNoneMatch == "*" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	body := asset.raw
	if len(asset.gz) > 0 && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		hdr.Set("Content-Encoding", "gzip")
		body = asset.gz
	}

	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		enc := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if strings.EqualFold(enc, "gzip") {
			return true
		}
	}
	return false
}

func normalizeBasePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "/"
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." {
		return "/"
	}
	return cleaned
}
