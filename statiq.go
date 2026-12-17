// Package v3 serves static files from inside Traefik.
//
// It is a Traefik v3 middleware plugin. The handler answers every request it
// can from the configured root directory and never calls the next handler,
// which is what makes it a file server rather than a proxy. Because the
// request never reaches a service, CORS preflight, method handling, caching
// and conditional requests all have to be answered here.
package v3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

const allowedMethods = "GET, HEAD, OPTIONS"

// Config is the plugin configuration decoded from Traefik's dynamic
// configuration.
type Config struct {
	// Root is the required content directory. It must exist at startup.
	Root string `json:"root,omitempty"`

	// EnableDirectoryListing renders an HTML index for directories that hold
	// no index file.
	EnableDirectoryListing bool `json:"enableDirectoryListing,omitempty"`

	// IndexFiles are the file names tried, in order, for a directory request.
	IndexFiles []string `json:"indexFiles,omitempty"`

	// SPAMode serves SPAIndex for navigational requests that match no file.
	SPAMode bool `json:"spaMode,omitempty"`

	// SPAIndex is the file served by SPAMode, relative to Root.
	SPAIndex string `json:"spaIndex,omitempty"`

	// SPAExclude lists path prefixes that must still return 404 in SPA mode,
	// so missing assets fail loudly instead of returning the HTML shell.
	SPAExclude []string `json:"spaExclude,omitempty"`

	// ErrorPage404 is a file, relative to Root, served for missing paths.
	ErrorPage404 string `json:"errorPage404,omitempty"`

	// CacheControl maps a file extension, or "*", to a Cache-Control value.
	CacheControl map[string]string `json:"cacheControl,omitempty"`

	// DefaultCacheControl is used when CacheControl holds no match.
	DefaultCacheControl string `json:"defaultCacheControl,omitempty"`

	// DisableSymlinks also refuses symlinks below Root that lead to in-site files.
	DisableSymlinks bool `json:"disableSymlinks,omitempty"`

	// CORS answers cross-origin requests from this middleware.
	CORS *CORS `json:"cors,omitempty"`
}

// CORS configures cross-origin access to the served files. Field names mirror
// Traefik's headers middleware so an existing configuration can be moved over.
type CORS struct {
	AllowOrigins        []string `json:"allowOrigins,omitempty"`
	AllowOriginRegex    []string `json:"allowOriginRegex,omitempty"`
	AllowMethods        []string `json:"allowMethods,omitempty"`
	AllowHeaders        []string `json:"allowHeaders,omitempty"`
	ExposeHeaders       []string `json:"exposeHeaders,omitempty"`
	AllowCredentials    bool     `json:"allowCredentials,omitempty"`
	MaxAge              int      `json:"maxAge,omitempty"`
	AddVaryHeader       bool     `json:"addVaryHeader,omitempty"`
	AllowPrivateNetwork bool     `json:"allowPrivateNetwork,omitempty"`
}

// CreateConfig returns the defaults Traefik starts from.
func CreateConfig() *Config {
	return &Config{
		EnableDirectoryListing: false,
		IndexFiles:             []string{"index.html", "index.htm"},
		SPAMode:                false,
		SPAIndex:               "index.html",
		SPAExclude:             nil,
		ErrorPage404:           "",
		CacheControl:           map[string]string{},
		DefaultCacheControl:    "",
		DisableSymlinks:        false,
		CORS:                   nil,
	}
}

type handler struct {
	root       string
	indexFiles []string
	listing    bool
	spa        bool
	spaIndex   string
	spaExclude []string
	errorPage  string
	cache      map[string]string
	defaultCC  string
	noSymlinks bool
	cors       *corsPolicy
}

// New builds the middleware. Traefik calls it once per configuration.
func New(_ context.Context, _ http.Handler, config *Config, _ string) (http.Handler, error) {
	if config == nil {
		return nil, errors.New("statiq: configuration is required")
	}

	if strings.TrimSpace(config.Root) == "" {
		return nil, errors.New("statiq: root is required")
	}
	root, err := filepath.Abs(config.Root)
	if err != nil {
		return nil, fmt.Errorf("statiq: resolve root %q: %w", config.Root, err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("statiq: root %q is not usable: %w", root, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("statiq: root %q is not a directory", root)
	}
	// Compare against the real path so the symlink check below is meaningful
	// when the root itself is reached through a link.
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("statiq: resolve canonical root: %w", err)
	}
	if filepath.Dir(root) == root {
		return nil, errors.New("statiq: root must not be a filesystem root")
	}

	h := &handler{
		root:       root,
		listing:    config.EnableDirectoryListing,
		spa:        config.SPAMode,
		defaultCC:  config.DefaultCacheControl,
		noSymlinks: config.DisableSymlinks,
	}

	h.cache = make(map[string]string, len(config.CacheControl))
	for key, value := range config.CacheControl {
		key = strings.ToLower(key)
		if _, duplicate := h.cache[key]; duplicate {
			return nil, fmt.Errorf("statiq: duplicate cacheControl key %q", key)
		}
		if !validFieldValue(value) {
			return nil, errors.New("statiq: invalid cacheControl header")
		}
		h.cache[key] = value
	}
	if !validFieldValue(h.defaultCC) {
		return nil, errors.New("statiq: invalid defaultCacheControl header")
	}
	h.indexFiles = append([]string(nil), config.IndexFiles...)
	if len(h.indexFiles) == 0 {
		h.indexFiles = []string{"index.html", "index.htm"}
	}
	for _, name := range h.indexFiles {
		if name == "" || name == "." || name == ".." || strings.Contains(name, "/") || !validServedName(name) {
			return nil, fmt.Errorf("statiq: indexFiles entry %q must be a plain file name", name)
		}
	}

	if h.spa {
		h.spaIndex, err = relativePath(config.SPAIndex)
		if err != nil {
			return nil, fmt.Errorf("statiq: spaIndex: %w", err)
		}
		if h.spaIndex == "" {
			h.spaIndex = "/index.html"
		}
		if err = h.checkPage(h.spaIndex); err != nil {
			return nil, fmt.Errorf("statiq: spaIndex: %w", err)
		}
		for _, prefix := range config.SPAExclude {
			prefix, err = relativePath(strings.TrimPrefix(strings.TrimSpace(prefix), "/"))
			if err != nil || prefix == "" {
				return nil, errors.New("statiq: spaExclude requires a nonempty path prefix")
			}
			h.spaExclude = append(h.spaExclude, prefix)
		}
	}

	if config.ErrorPage404 != "" {
		h.errorPage, err = relativePath(config.ErrorPage404)
		if err != nil {
			return nil, fmt.Errorf("statiq: errorPage404: %w", err)
		}
		if err = h.checkPage(h.errorPage); err != nil {
			return nil, fmt.Errorf("statiq: errorPage404: %w", err)
		}
	}

	if config.CORS != nil {
		h.cors, err = newCORSPolicy(config.CORS)
		if err != nil {
			return nil, err
		}
	}

	return h, nil
}

// ServeHTTP answers the request from disk. It never delegates to the next
// handler: a path that is not served here is a 404, not a proxied request.
func (h *handler) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	rw.Header().Set("X-Content-Type-Options", "nosniff")
	if h.cors != nil {
		addVary(rw.Header(), "Origin")
		if h.cors.preflight(rw, req) {
			return
		}
		h.cors.decorate(rw.Header(), req)
	}

	if req.Method == http.MethodOptions {
		rw.Header().Set("Allow", allowedMethods)
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		rw.Header().Set("Allow", allowedMethods)
		http.Error(rw, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	upath := path.Clean("/" + req.URL.Path)
	f, info, err := h.open(upath)
	if err != nil {
		h.notFound(rw, req, upath, err)
		return
	}
	defer closeReadFile(f)

	if !info.IsDir() {
		h.serveFile(rw, req, f, info, path.Base(upath), "", http.StatusOK)
		return
	}

	if !strings.HasSuffix(req.URL.Path, "/") && upath != "/" {
		redirect(rw, req, upath+"/")
		return
	}
	if h.serveIndex(rw, req, upath) {
		return
	}
	if h.listing {
		h.serveListing(rw, req, f, strings.TrimSuffix(upath, "/")+"/")
		return
	}
	h.notFound(rw, req, upath, fs.ErrNotExist)
}

// serveIndex serves the first configured index file found in dir.
func (h *handler) serveIndex(rw http.ResponseWriter, req *http.Request, dir string) bool {
	for _, name := range h.indexFiles {
		if h.serveNamed(rw, req, path.Join(dir, name), http.StatusOK, "") {
			return true
		}
	}
	return false
}

// serveFile writes one regular file. An empty cache value means "derive it
// from the configuration"; callers override it for error and fallback pages.
func (h *handler) serveFile(rw http.ResponseWriter, req *http.Request, f http.File, info fs.FileInfo, name, cache string, status int) {
	if cache == "" {
		cache = h.cacheControlFor(name)
	}

	header := rw.Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cache-Control", cache)
	header.Set("Content-Type", contentType(name))

	if status != http.StatusOK {
		// Error and fallback pages keep the status they were chosen for.
		// They do not need range or conditional handling, so a plain copy
		// keeps the code path short.
		header.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		rw.WriteHeader(status)
		if req.Method != http.MethodHead {
			if _, err := io.Copy(rw, f); err != nil {
				slog.Debug("statiq: custom response interrupted")
			}
		}
		return
	}

	header.Set("ETag", etagFor(info))
	http.ServeContent(rw, req, name, info.ModTime(), f)
}

// notFound handles a path that does not resolve to a file.
func (h *handler) notFound(rw http.ResponseWriter, req *http.Request, upath string, cause error) {
	if !errors.Is(cause, fs.ErrNotExist) && !errors.Is(cause, fs.ErrPermission) {
		http.Error(rw, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	// Inaccessible paths must look the same as missing paths, including any
	// configured custom page or SPA fallback.
	if h.spa && h.spaFallback(upath, req) {
		cache := h.cacheOverrideFor(h.spaIndex)
		if cache == "" {
			cache = "private, no-cache"
		}
		if h.serveNamed(rw, req, h.spaIndex, http.StatusOK, cache) {
			return
		}
	}
	if h.errorPage != "" && h.serveNamed(rw, req, h.errorPage, http.StatusNotFound, "no-store") {
		return
	}
	rw.Header().Set("Cache-Control", "no-store")
	http.NotFound(rw, req)
}

// serveNamed serves a file by its root-relative path, forcing status. It
// reports whether the file could be served.
func (h *handler) serveNamed(rw http.ResponseWriter, req *http.Request, name string, status int, cache string) bool {
	f, info, err := h.open(name)
	if err != nil {
		return false
	}
	defer closeReadFile(f)
	if !info.Mode().IsRegular() {
		return false
	}

	h.serveFile(rw, req, f, info, path.Base(name), cache, status)
	return true
}

// spaFallback decides whether a miss should return the SPA shell. Assets and
// API calls must keep their 404 so a broken bundle is visible in the console.
func (h *handler) spaFallback(upath string, req *http.Request) bool {
	if !acceptsHTML(req.Header.Values("Accept")) {
		return false
	}
	for _, prefix := range h.spaExclude {
		if upath == prefix || strings.HasPrefix(upath, prefix+"/") {
			return false
		}
	}
	return !strings.Contains(path.Base(upath), ".")
}

func acceptsHTML(fields []string) bool {
	for _, field := range fields {
		for _, item := range strings.Split(field, ",") {
			media, params, err := mime.ParseMediaType(item)
			if err != nil || media != "text/html" {
				continue
			}
			q, present := params["q"]
			if !present || positiveQValue(q) {
				return true
			}
		}
	}
	return false
}

func positiveQValue(q string) bool {
	if len(q) == 0 || (q[0] != '0' && q[0] != '1') {
		return false
	}
	if len(q) == 1 {
		return q[0] == '1'
	}
	if len(q) > 5 || q[1] != '.' {
		return false
	}
	positive := q[0] == '1'
	for _, digit := range q[2:] {
		if digit < '0' || digit > '9' || (q[0] == '1' && digit != '0') {
			return false
		}
		positive = positive || digit != '0'
	}
	return positive
}

// validServedName keeps the listing and file-open name policies in agreement.
func validServedName(name string) bool {
	return !strings.ContainsAny(name, "\\:\x00")
}

func validFieldValue(value string) bool {
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b < 0x20 && b != '\t') || b == 0x7f {
			return false
		}
	}
	return true
}

// open is the sole file access path. Serve only operator-managed trees that
// cannot be modified by untrusted writers during resolution and opening.
func (h *handler) open(name string) (*os.File, fs.FileInfo, error) {
	relative := strings.TrimPrefix(name, "/")
	if !validServedName(relative) {
		return nil, nil, fs.ErrPermission
	}
	lexical := filepath.Join(h.root, filepath.FromSlash(relative))
	resolved, err := filepath.EvalSymlinks(lexical)
	if err != nil {
		// Broken or unresolvable links are unavailable site content.
		return nil, nil, fs.ErrNotExist
	}
	if !withinRoot(h.root, resolved) {
		return nil, nil, fs.ErrPermission
	}
	if h.noSymlinks && relative != "" {
		if err = requirePlainComponents(h.root, relative); err != nil {
			return nil, nil, err
		}
	}
	info, err := os.Stat(resolved) // #nosec G703 -- canonical path was verified relative to the operator-owned root above.
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, nil, fs.ErrPermission
	}
	file, err := os.Open(resolved) // #nosec G703 -- same canonical, root-confined path used for Stat.
	if err != nil {
		return nil, nil, err
	}
	info, err = file.Stat()
	if err != nil {
		closeReadFile(file)
		return nil, nil, err
	}
	return file, info, nil
}

// Check link metadata rather than path spellings, which can differ even
// for ordinary files on case-insensitive filesystems.
func requirePlainComponents(root, relative string) error {
	full := root
	parts := strings.Split(relative, "/")
	for i, part := range parts {
		full = filepath.Join(full, part)
		info, err := os.Lstat(full) // #nosec G703 -- checks components of a rooted URL path confined before this call.
		if err != nil {
			return err
		}
		if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 || (i < len(parts)-1 && !info.IsDir()) {
			return fs.ErrNotExist
		}
	}
	return nil
}

func withinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && filepath.IsLocal(rel)
}

func closeReadFile(file *os.File) {
	if err := file.Close(); err != nil {
		slog.Debug("statiq: could not close a read-only file")
	}
}

func (h *handler) checkPage(name string) error {
	f, info, err := h.open(name)
	if err != nil {
		return err
	}
	defer closeReadFile(f)
	if !info.Mode().IsRegular() {
		return errors.New("custom page must name a regular file")
	}
	return nil
}

func (h *handler) cacheOverrideFor(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if v, ok := h.cache[ext]; ok && v != "" {
		return v
	}
	if v, ok := h.cache["*"]; ok && v != "" {
		return v
	}
	return h.defaultCC
}

func (h *handler) cacheControlFor(name string) string {
	if policy := h.cacheOverrideFor(name); policy != "" {
		return policy
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".html" || ext == ".htm" {
		return "private, no-cache"
	}
	return "private, max-age=3600"
}

func redirect(rw http.ResponseWriter, req *http.Request, target string) {
	target = (&url.URL{Path: target}).EscapedPath()
	if q := req.URL.RawQuery; q != "" {
		target += "?" + q
	}
	rw.Header().Set("Location", target)
	rw.WriteHeader(http.StatusMovedPermanently)
}

func etagFor(info fs.FileInfo) string {
	return `W/"` + strconv.FormatInt(info.Size(), 16) + "-" +
		strconv.FormatInt(info.ModTime().UnixNano(), 16) + `"`
}

var fallbackTypes = map[string]string{
	".avif":        "image/avif",
	".css":         "text/css; charset=utf-8",
	".gif":         "image/gif",
	".go":          "text/x-go; charset=utf-8",
	".htm":         "text/html; charset=utf-8",
	".html":        "text/html; charset=utf-8",
	".ico":         "image/x-icon",
	".jpeg":        "image/jpeg",
	".jpg":         "image/jpeg",
	".js":          "text/javascript; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".md":          "text/markdown; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".otf":         "font/otf",
	".pdf":         "application/pdf",
	".png":         "image/png",
	".svg":         "image/svg+xml",
	".toml":        "application/toml",
	".ttf":         "font/ttf",
	".txt":         "text/plain; charset=utf-8",
	".wasm":        "application/wasm",
	".webmanifest": "application/manifest+json",
	".webp":        "image/webp",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".xml":         "application/xml",
	".yaml":        "application/yaml",
	".yml":         "application/yaml",
}

// contentType prefers the host MIME table and falls back to a built-in map,
// because a minimal container image often ships no /etc/mime.types.
func contentType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	if ct, ok := fallbackTypes[ext]; ok {
		return ct
	}
	return "application/octet-stream"
}

// relativePath validates a configuration value that names a file inside Root
// and returns it as a rooted URL path for open.
func relativePath(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) || filepath.IsAbs(name) {
		return "", fmt.Errorf("%q must be relative to the root directory", name)
	}
	slash := strings.ReplaceAll(name, `\`, "/")
	if strings.ContainsAny(slash, ":\x00") || path.Clean(slash) == "." {
		return "", errors.New("invalid relative file path")
	}
	for _, part := range strings.Split(slash, "/") {
		if part == ".." {
			return "", fmt.Errorf("%q must not leave the root directory", name)
		}
	}
	return "/" + strings.TrimPrefix(path.Clean("/"+slash), "/"), nil
}
