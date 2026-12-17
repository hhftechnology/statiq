package v3

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// newHandler builds a handler over a fixture tree and fails the test if the
// configuration is rejected.
func newHandler(t *testing.T, mutate func(*Config)) http.Handler {
	t.Helper()
	cfg := CreateConfig()
	if mutate != nil {
		mutate(cfg)
	}
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler was called; statiq must answer every request itself")
	})
	handler, err := New(context.Background(), next, cfg, "statiq")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return handler
}

// fixture creates a small site and returns its path.
func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"index.html":       "<h1>root</h1>",
		"file.txt":         "hello world\n",
		"404.html":         "<h1>gone</h1>",
		"spa/index.html":   "<h1>shell</h1>",
		"assets/app.css":   "body{}",
		"sub/a.txt":        "a",
		"sub/nested/b.txt": "b",
	}
	for name, body := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	return root
}

func do(handler http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestServesFiles(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) { c.Root = fixture(t) })

	rec := do(handler, http.MethodGet, "http://x/file.txt", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != "hello world\n" {
		t.Errorf("body = %q", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Errorf("Content-Type = %q", got)
	}
	if rec.Header().Get("Etag") == "" {
		t.Error("Etag is missing")
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
}

func TestIndexIsServedInline(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) { c.Root = fixture(t) })

	rec := do(handler, http.MethodGet, "http://x/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != "<h1>root</h1>" {
		t.Errorf("body = %q", rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Errorf("unexpected redirect to %q", loc)
	}
}

func TestDirectoryRedirect(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) { c.Root = fixture(t) })

	rec := do(handler, http.MethodGet, "http://x/sub", nil)
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want 301", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/sub/" {
		t.Errorf("Location = %q, want /sub/", loc)
	}
}

func TestDirectoryListing(t *testing.T) {
	t.Parallel()
	root := fixture(t)

	off := newHandler(t, func(c *Config) { c.Root = root })
	if rec := do(off, http.MethodGet, "http://x/sub/", nil); rec.Code != http.StatusNotFound {
		t.Errorf("listing disabled: status = %d, want 404", rec.Code)
	}

	on := newHandler(t, func(c *Config) {
		c.Root = root
		c.EnableDirectoryListing = true
	})
	rec := do(on, http.MethodGet, "http://x/sub/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("listing enabled: status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"a.txt", "nested/", "Index of", "data-kind=\"dir\""} {
		if !strings.Contains(body, want) {
			t.Errorf("listing body lacks %q", want)
		}
	}
	if strings.Contains(body, "ZgotmplZ") {
		t.Error("template escaping failed")
	}
}

func TestCacheControl(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.CacheControl = map[string]string{".html": "no-store", "*": "public, max-age=600"}
	})

	if got := do(handler, http.MethodGet, "http://x/file.txt", nil).Header().Get("Cache-Control"); got != "public, max-age=600" {
		t.Errorf("wildcard: Cache-Control = %q", got)
	}
	if got := do(handler, http.MethodGet, "http://x/", nil).Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("html: Cache-Control = %q", got)
	}
}

func TestDefaultCacheControl(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.DefaultCacheControl = "no-cache"
	})
	for _, target := range []string{"/", "/file.txt", "/assets/app.css"} {
		if got := do(handler, http.MethodGet, "http://x"+target, nil).Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control = %q", target, got)
		}
	}
}

func TestConditionalAndRange(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) { c.Root = fixture(t) })

	first := do(handler, http.MethodGet, "http://x/file.txt", nil)
	etag := first.Header().Get("Etag")
	if etag == "" {
		t.Fatal("no ETag to revalidate with")
	}

	rec := do(handler, http.MethodGet, "http://x/file.txt", map[string]string{"If-None-Match": etag})
	if rec.Code != http.StatusNotModified {
		t.Errorf("conditional GET: status = %d, want 304", rec.Code)
	}

	rec = do(handler, http.MethodGet, "http://x/file.txt", map[string]string{"Range": "bytes=0-3"})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("range: status = %d, want 206", rec.Code)
	}
	if rec.Body.String() != "hell" {
		t.Errorf("range body = %q", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 0-3/12" {
		t.Errorf("Content-Range = %q", got)
	}
}

func TestMethods(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) { c.Root = fixture(t) })

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		rec := do(handler, method, "http://x/file.txt", nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want 405", method, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != allowedMethods {
			t.Errorf("%s: Allow = %q", method, got)
		}
	}

	if rec := do(handler, http.MethodHead, "http://x/file.txt", nil); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Errorf("HEAD: status = %d, want 200", rec.Code)
	}
	if rec := do(handler, http.MethodOptions, "http://x/file.txt", nil); rec.Code != http.StatusNoContent {
		t.Errorf("OPTIONS: status = %d, want 204", rec.Code)
	}
}

func TestCustomErrorPage(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.ErrorPage404 = "404.html"
	})

	rec := do(handler, http.MethodGet, "http://x/missing", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "gone") {
		t.Errorf("body = %q", rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestSPAFallback(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.SPAMode = true
		c.SPAIndex = "spa/index.html"
		c.SPAExclude = []string{"/assets"}
	})

	rec := do(handler, http.MethodGet, "http://x/dashboard", map[string]string{"Accept": "text/html"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "shell") {
		t.Errorf("navigation: status = %d body = %q", rec.Code, rec.Body.String())
	}

	cases := []struct {
		name    string
		target  string
		headers map[string]string
	}{
		{"asset with extension", "/assets/missing.js", map[string]string{"Accept": "text/html"}},
		{"excluded prefix", "/assets/anything", map[string]string{"Accept": "text/html"}},
		{"not a navigation", "/dashboard2", nil},
	}
	for _, tc := range cases {
		if rec := do(handler, http.MethodGet, "http://x"+tc.target, tc.headers); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", tc.name, rec.Code)
		}
	}
}

func TestCORSPreflight(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.CORS = &CORS{
			AllowOrigins:     []string{"https://app.example.com"},
			AllowMethods:     []string{http.MethodGet, http.MethodHead},
			AllowHeaders:     []string{"Content-Type"},
			ExposeHeaders:    []string{"ETag"},
			AllowCredentials: true,
			MaxAge:           600,
			AddVaryHeader:    true,
		}
	})

	headers := map[string]string{
		"Origin":                        "https://app.example.com",
		"Access-Control-Request-Method": http.MethodGet,
	}
	rec := do(handler, http.MethodOptions, "http://x/does-not-exist", headers)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight: status = %d, want 204", rec.Code)
	}
	want := map[string]string{
		"Access-Control-Allow-Origin":      "https://app.example.com",
		"Access-Control-Allow-Methods":     "GET, HEAD",
		"Access-Control-Allow-Headers":     "Content-Type",
		"Access-Control-Allow-Credentials": "true",
		"Access-Control-Max-Age":           "600",
		"Vary":                             "Origin",
	}
	for key, value := range want {
		if got := rec.Header().Get(key); got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}

	denied := do(handler, http.MethodOptions, "http://x/anything", map[string]string{
		"Origin":                        "https://evil.test",
		"Access-Control-Request-Method": http.MethodGet,
	})
	if denied.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("a disallowed origin was granted access")
	}
}

func TestCORSOnActualRequest(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.CORS = &CORS{AllowOrigins: []string{"https://app.example.com"}, AllowCredentials: true}
	})

	rec := do(handler, http.MethodGet, "http://x/file.txt", map[string]string{"Origin": "https://app.example.com"})
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Errorf("explicit credentialed origin, got %q", got)
	}
	if got := rec.Header().Get("Vary"); got != "Origin" {
		t.Errorf("Vary = %q", got)
	}
	if got := do(handler, http.MethodGet, "http://x/file.txt", nil).Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("same-origin response carries %q", got)
	}
}

func TestCORSOriginRegexIsAnchored(t *testing.T) {
	t.Parallel()
	handler := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.CORS = &CORS{AllowOriginRegex: []string{`https://[a-z]+\.example\.com`}}
	})

	ok := do(handler, http.MethodGet, "http://x/file.txt", map[string]string{"Origin": "https://app.example.com"})
	if ok.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Error("a matching origin was refused")
	}
	bad := do(handler, http.MethodGet, "http://x/file.txt", map[string]string{"Origin": "https://app.example.com.evil.test"})
	if bad.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("an unanchored match leaked access")
	}
}

func TestSymlinkSettingForSiteAlias(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	if err := os.Symlink("file.txt", filepath.Join(root, "alias.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, tc := range []struct {
		strict bool
		status int
	}{{false, 200}, {true, http.StatusNotFound}} {
		h := newHandler(t, func(c *Config) { c.Root = root; c.DisableSymlinks = tc.strict })
		res := do(h, http.MethodGet, "/alias.txt", nil)
		if res.Code != tc.status {
			t.Errorf("strict=%v: status %d, want %d", tc.strict, res.Code, tc.status)
		}
	}
}

func TestConfigValidation(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	file := filepath.Join(root, "file.txt")

	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"missing root", func(c *Config) { c.Root = filepath.Join(root, "absent") }},
		{"root is a file", func(c *Config) { c.Root = file }},
		{"index file with a slash", func(c *Config) { c.Root = root; c.IndexFiles = []string{"sub/index.html"} }},
		{"index file with a parent", func(c *Config) { c.Root = root; c.IndexFiles = []string{".."} }},
		{"absolute spa index", func(c *Config) { c.Root = root; c.SPAMode = true; c.SPAIndex = file }},
		{"missing spa index", func(c *Config) { c.Root = root; c.SPAMode = true; c.SPAIndex = "missing.html" }},
		{"non-file error page", func(c *Config) { c.Root = root; c.ErrorPage404 = "sub" }},
		{"wildcard credential origins", func(c *Config) { c.Root = root; c.CORS = &CORS{AllowOrigins: []string{"*"}, AllowCredentials: true} }},
		{"wildcard private-network origins", func(c *Config) { c.Root = root; c.CORS = &CORS{AllowOrigins: []string{"*"}, AllowPrivateNetwork: true} }},
		{"HTTP origin with path", func(c *Config) { c.Root = root; c.CORS = &CORS{AllowOrigins: []string{"https://site.example/path"}} }},
		{"invalid CORS header", func(c *Config) {
			c.Root = root
			c.CORS = &CORS{AllowOrigins: []string{"https://site.example"}, AllowHeaders: []string{"Not A Header"}}
		}},
		{"unsupported CORS method", func(c *Config) {
			c.Root = root
			c.CORS = &CORS{AllowOrigins: []string{"https://site.example"}, AllowMethods: []string{"POST"}}
		}},
		{"cors without origins", func(c *Config) { c.Root = root; c.CORS = &CORS{} }},
		{"cors with a bad regex", func(c *Config) { c.Root = root; c.CORS = &CORS{AllowOriginRegex: []string{"("}} }},
	}
	for _, tc := range cases {
		cfg := CreateConfig()
		tc.mutate(cfg)
		if _, err := New(context.Background(), nil, cfg, "statiq"); err == nil {
			t.Errorf("%s: New accepted the configuration", tc.name)
		}
	}

	if _, err := New(context.Background(), nil, nil, "statiq"); err == nil {
		t.Error("New accepted a nil configuration")
	}
}

func TestCreateConfigDefaults(t *testing.T) {
	t.Parallel()
	cfg := CreateConfig()
	if cfg.Root != "" {
		t.Errorf("Root = %q", cfg.Root)
	}
	if len(cfg.IndexFiles) != 2 || cfg.IndexFiles[0] != "index.html" {
		t.Errorf("IndexFiles = %v", cfg.IndexFiles)
	}
	if cfg.CacheControl == nil {
		t.Error("CacheControl is nil; writing to it would panic")
	}
}

func TestHelpers(t *testing.T) {
	t.Parallel()

	sizes := map[int64]string{
		0:          "0 B",
		999:        "999 B",
		1024:       "1.0 KB",
		1536:       "1.5 KB",
		1048576:    "1.0 MB",
		1073741824: "1.0 GB",
	}
	for in, want := range sizes {
		if got := humanSize(in); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", in, got, want)
		}
	}

	paths := map[string]string{
		"index.html":      "/index.html",
		"spa/index.html":  "/spa/index.html",
		"a/./c.html":      "/a/c.html",
		"sub\\index.html": "/sub/index.html",
	}
	for in, want := range paths {
		got, err := relativePath(in)
		if err != nil {
			t.Errorf("relativePath(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("relativePath(%q) = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"/site.html", ".", "C:site.html"} {
		if _, err := relativePath(bad); err == nil {
			t.Errorf("relativePath(%q) accepted a path outside the root", bad)
		}
	}

	crumbs := crumbsFor("/sub/nested/")
	if len(crumbs) != 3 {
		t.Fatalf("crumbsFor returned %d crumbs", len(crumbs))
	}
	if crumbs[0].Name != "root" || crumbs[0].Href != "/" || crumbs[0].Last {
		t.Errorf("first crumb = %+v", crumbs[0])
	}
	if crumbs[2].Name != "nested" || crumbs[2].Href != "/sub/nested/" || !crumbs[2].Last {
		t.Errorf("last crumb = %+v", crumbs[2])
	}
	if root := crumbsFor("/"); len(root) != 1 || !root[0].Last {
		t.Errorf("crumbsFor(\"/\") = %+v", root)
	}

	if got := contentType("thing.unknownext"); got != "application/octet-stream" {
		t.Errorf("contentType fallback = %q", got)
	}
	if got := contentType("app.css"); !strings.HasPrefix(got, "text/css") {
		t.Errorf("contentType(.css) = %q", got)
	}
}

func TestAddVaryIsIdempotent(t *testing.T) {
	t.Parallel()
	header := http.Header{}
	addVary(header, "Origin")
	addVary(header, "Origin")
	if got := header.Values("Vary"); len(got) != 1 {
		t.Errorf("Vary = %v, want one value", got)
	}
}

func BenchmarkServeFile(b *testing.B) {
	root := b.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte(strings.Repeat("x", 4096)), 0o600); err != nil {
		b.Fatal(err)
	}
	cfg := CreateConfig()
	cfg.Root = root
	handler, err := New(context.Background(), nil, cfg, "statiq")
	if err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://x/file.txt", nil)
	b.ReportAllocs()
	for b.Loop() {
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}
}

// FuzzServeHTTP uses only a temporary site; no real server or host files are involved.
func FuzzServeHTTP(f *testing.F) {
	cfg := CreateConfig()
	cfg.Root = f.TempDir()
	if err := os.WriteFile(filepath.Join(cfg.Root, "index.html"), []byte("<h1>site</h1>"), 0o600); err != nil {
		f.Fatal(err)
	}
	handler, err := New(context.Background(), nil, cfg, "statiq")
	if err != nil {
		f.Fatal(err)
	}
	for _, seed := range []string{"/", "/index.html", "/assets/", "/not-found", "/some%20name"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if len(name) > 1024 {
			t.Skip()
		}
		req := httptest.NewRequest(http.MethodGet, "http://fixture.test", nil)
		req.URL.Path = name
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK && rec.Body.String() != "<h1>site</h1>" {
			t.Fatalf("unexpected success body %q", rec.Body.String())
		}
	})
}

func TestPreflightPolicyAndCaching(t *testing.T) {
	t.Parallel()
	const origin = "https://app.example.com"
	h := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.CORS = &CORS{
			AllowOrigins: []string{origin}, AllowMethods: []string{"*"},
			AllowHeaders: []string{"*"}, AllowPrivateNetwork: true, MaxAge: 600,
			ExposeHeaders: []string{"ETag"},
		}
	})
	cases := []struct {
		label, from, method, headers string
		allow                        bool
	}{
		{"allowed", origin, "HEAD", "Range, Content-Type", true},
		{"different origin", "https://other.example.org", "GET", "", false},
		{"unsupported method", origin, "POST", "", false},
		{"invalid header list", origin, "GET", "Invalid Header", false},
	}
	for _, tc := range cases {
		res := do(h, "OPTIONS", "/not-on-disk", map[string]string{
			"Origin": tc.from, "Access-Control-Request-Method": tc.method,
			"Access-Control-Request-Headers": tc.headers, "Access-Control-Request-Private-Network": "true",
		})
		vary := strings.Join(res.Header().Values("Vary"), ",")
		if res.Code != http.StatusNoContent || res.Body.Len() != 0 || !strings.Contains(vary, "Access-Control-Request-Headers") || !strings.Contains(vary, "Access-Control-Request-Private-Network") {
			t.Errorf("%s: status=%d vary=%s", tc.label, res.Code, vary)
		}
		if got := res.Header().Get("Access-Control-Allow-Origin"); (got != "") != tc.allow {
			t.Errorf("%s: allowed origin=%q", tc.label, got)
		}
		if tc.allow && (res.Header().Get("Access-Control-Allow-Private-Network") != "true" ||
			res.Header().Get("Access-Control-Allow-Headers") != tc.headers ||
			res.Header().Get("Access-Control-Allow-Methods") != tc.method) {
			t.Errorf("%s: headers=%v", tc.label, res.Header())
		}
	}
	res := do(h, "GET", "/file.txt", nil)
	if res.Header().Get("Vary") != "Origin" {
		t.Errorf("cache missing Vary: %v", res.Header())
	}
	res = do(h, "GET", "/missing", map[string]string{"Origin": origin})
	if res.Code != http.StatusNotFound || res.Header().Get("Access-Control-Expose-Headers") != "ETag" {
		t.Errorf("allowed-origin 404: %d %v", res.Code, res.Header())
	}
}

func TestSPAAcceptVariants(t *testing.T) {
	t.Parallel()
	h := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.SPAMode = true
		c.SPAIndex = ""
		c.SPAExclude = []string{"assets"}
	})
	for _, tc := range []struct {
		target, accept string
		status         int
	}{
		{"/assets", "text/html", http.StatusMovedPermanently},
		{"/assets/not-found", "text/html", http.StatusNotFound},
		{"/assets-preview", "text/html; q=0.8", http.StatusOK},
		{"/route", "application/json, text/html; q=0", http.StatusNotFound},
		{"/route", "text/html; q=invalid", http.StatusNotFound},
		{"/route", "application/json, text/html", http.StatusOK},
	} {
		got := do(h, http.MethodGet, tc.target, map[string]string{"Accept": tc.accept})
		if got.Code != tc.status {
			t.Errorf("%s accept=%q: status=%d want %d", tc.target, tc.accept, got.Code, tc.status)
		}
	}
}

func TestDirectoryHeadAndRedirect(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	if err := os.Mkdir(filepath.Join(root, "empty folder"), 0o750); err != nil {
		t.Fatal(err)
	}
	h := newHandler(t, func(c *Config) { c.Root = root; c.EnableDirectoryListing = true })
	loc := do(h, http.MethodGet, "/empty%20folder?view=compact", nil)
	if loc.Code != http.StatusMovedPermanently || loc.Header().Get("Location") != "/empty%20folder/?view=compact" {
		t.Fatalf("redirect: %d %v", loc.Code, loc.Header())
	}
	head := do(h, http.MethodHead, loc.Header().Get("Location"), nil)
	get := do(h, http.MethodGet, loc.Header().Get("Location"), nil)
	if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != get.Header().Get("Content-Length") ||
		!strings.Contains(get.Body.String(), "This folder is empty") {
		t.Errorf("HEAD differs from GET: %d %d %v", head.Code, head.Body.Len(), head.Header())
	}
}

func TestWildcardWithoutCredentials(t *testing.T) {
	t.Parallel()
	h := newHandler(t, func(c *Config) { c.Root = fixture(t); c.CORS = &CORS{AllowOrigins: []string{"*"}} })
	res := do(h, http.MethodGet, "/file.txt", map[string]string{"Origin": "https://app.example.com"})
	if res.Header().Get("Access-Control-Allow-Origin") != "*" || res.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("wildcard policy: %v", res.Header())
	}
}

func TestAdditionalConfigChecks(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	for _, tc := range []struct {
		name      string
		configure func(*Config)
	}{
		{"negative CORS max age", func(c *Config) { c.CORS = &CORS{AllowOrigins: []string{"https://app.example.com"}, MaxAge: -1} }},
		{"ambiguous cache overrides", func(c *Config) { c.CacheControl = map[string]string{".htm": "private", ".HTM": "public"} }},
		{"invalid exposed header", func(c *Config) {
			c.CORS = &CORS{AllowOrigins: []string{"https://app.example.com"}, ExposeHeaders: []string{"header with spaces"}}
		}},
		{"unsupported empty SPA exclusion", func(c *Config) { c.SPAMode = true; c.SPAExclude = []string{""} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := CreateConfig()
			cfg.Root = root
			tc.configure(cfg)
			if _, err := New(context.Background(), nil, cfg, "statiq"); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}

func TestPrivateCacheByDefault(t *testing.T) {
	t.Parallel()
	h := newHandler(t, func(c *Config) { c.Root = fixture(t); c.SPAMode = true })
	for _, tc := range []struct{ target, accept, want string }{
		{"/", "", "private, no-cache"},
		{"/file.txt", "", "private, max-age=3600"},
		{"/route", "text/html", "private, no-cache"},
		{"/missing.txt", "text/html", "no-store"},
	} {
		res := do(h, http.MethodGet, tc.target, map[string]string{"Accept": tc.accept})
		if got := res.Header().Get("Cache-Control"); got != tc.want {
			t.Errorf("%s: cache policy %q, want %q", tc.target, got, tc.want)
		}
	}
}

func TestRootMustBeExplicitAndDedicated(t *testing.T) {
	t.Parallel()
	site := fixture(t)
	volumeRoot := site
	for filepath.Dir(volumeRoot) != volumeRoot {
		volumeRoot = filepath.Dir(volumeRoot)
	}
	for _, tc := range []struct {
		root    string
		message string
	}{
		{"", "root is required"},
		{" \t", "root is required"},
		{volumeRoot, "root must not be a filesystem root"},
	} {
		cfg := CreateConfig()
		cfg.Root = tc.root
		if _, err := New(context.Background(), nil, cfg, "statiq"); err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("invalid root accepted or wrong error: %v; want %q", err, tc.message)
		}
	}
	if got := do(newHandler(t, func(c *Config) { c.Root = site }), http.MethodGet, "/", nil); got.Code != http.StatusOK {
		t.Errorf("explicit site root returned %d", got.Code)
	}
}

func TestWithinRoot(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "site")
	for _, tc := range []struct {
		path    string
		allowed bool
	}{
		{root, true},
		{filepath.Join(root, "assets", "logo.svg"), true},
		{parent, false},
		{filepath.Join(parent, "site-backup", "logo.svg"), false},
	} {
		if got := withinRoot(root, tc.path); got != tc.allowed {
			t.Errorf("withinRoot(%q, %q) = %v, want %v", root, tc.path, got, tc.allowed)
		}
	}
}

func TestUnavailableResponsesMatch(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	for _, tc := range []struct {
		name     string
		page     string
		spa      bool
		wantCode int
	}{
		{"plain", "", false, http.StatusNotFound},
		{"custom", "404.html", false, http.StatusNotFound},
		{"navigation", "404.html", true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := newHandler(t, func(c *Config) { c.Root, c.ErrorPage404, c.SPAMode = root, tc.page, tc.spa })
			h, ok := result.(*handler)
			if !ok {
				t.Fatal("expected a Statiq handler")
			}
			req := httptest.NewRequest(http.MethodGet, "/unavailable", nil)
			req.Header.Set("Accept", "text/html")
			a, b := httptest.NewRecorder(), httptest.NewRecorder()
			h.notFound(a, req, req.URL.Path, fs.ErrNotExist)
			h.notFound(b, req, req.URL.Path, fs.ErrPermission)
			if a.Code != tc.wantCode || b.Code != a.Code || b.Body.String() != a.Body.String() || !reflect.DeepEqual(b.Header(), a.Header()) {
				t.Fatalf("unavailable response differed: missing=%d refused=%d", a.Code, b.Code)
			}
		})
	}
}

func TestOpaqueOriginOnlyMatchesPublicWildcard(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	for _, tc := range []struct {
		name string
		cors *CORS
		want string
	}{
		{"public", &CORS{AllowOrigins: []string{"*"}}, "*"},
		{"explicit", &CORS{AllowOrigins: []string{"https://app.example.com"}, AllowCredentials: true}, ""},
		{"regex", &CORS{AllowOriginRegex: []string{".*"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHandler(t, func(c *Config) { c.Root, c.CORS = root, tc.cors })
			for _, method := range []string{http.MethodGet, http.MethodOptions} {
				res := do(h, method, "/file.txt", map[string]string{
					"Origin": "null", "Access-Control-Request-Method": "GET",
				})
				if got := res.Header().Get("Access-Control-Allow-Origin"); got != tc.want {
					t.Errorf("%s: allow origin = %q, want %q", method, got, tc.want)
				}
			}
		})
	}
}

func TestListingOnlyLinksServedNamesAndStylesDirectories(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	dir := filepath.Join(root, "sub")
	if err := os.WriteFile(filepath.Join(dir, "report.dir"), []byte("a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(dir, "part:one.txt"), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "part:two"), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	h := newHandler(t, func(c *Config) { c.Root = root; c.EnableDirectoryListing = true })
	res := do(h, http.MethodGet, "/sub/", nil)
	body := res.Body.String()
	if res.Code != http.StatusOK || !strings.Contains(body, "nested/") || strings.Contains(body, ">part:") {
		t.Fatalf("unexpected directory listing: status=%d", res.Code)
	}
	idx := strings.Index(body, ">report.dir</span>")
	if idx < 0 {
		t.Fatal("ordinary file is missing from listing")
	}
	row := strings.LastIndex(body[:idx], "<li")
	if row < 0 || !strings.Contains(body[row:idx], `data-kind="file"`) {
		t.Error("report.dir was not marked as a regular file")
	}
}

func TestCacheValuesAndIndexNamesValidated(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	for _, value := range []string{"no-store", "private,\tmax-age=60", "private\x00", "private\x1f", "private\x7f", "private\n"} {
		for _, setting := range []string{"default", "extension"} {
			cfg := CreateConfig()
			cfg.Root = root
			if setting == "default" {
				cfg.DefaultCacheControl = value
			} else {
				cfg.CacheControl[".txt"] = value
			}
			_, err := New(context.Background(), nil, cfg, "statiq")
			wantError := value != "no-store" && value != "private,\tmax-age=60"
			if (err != nil) != wantError {
				t.Errorf("%s, %q: err=%v, want error %v", setting, value, err, wantError)
			}
		}
	}
	cfg := CreateConfig()
	cfg.Root = root
	cfg.IndexFiles = []string{"index\x00.html"}
	if _, err := New(context.Background(), nil, cfg, "statiq"); err == nil {
		t.Fatal("invalid index file name accepted")
	}
}

func TestLogicalNameControlsMIMEAndCache(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	if err := os.WriteFile(filepath.Join(root, "asset"), []byte("body{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("asset", filepath.Join(root, "style.css")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	h := newHandler(t, func(c *Config) {
		c.Root = root
		c.IndexFiles = []string{"style.css"}
		c.CacheControl[".css"] = "no-store"
	})
	for _, target := range []string{"/style.css", "/"} {
		res := do(h, http.MethodGet, target, nil)
		if res.Code != http.StatusOK || !strings.HasPrefix(res.Header().Get("Content-Type"), "text/css") ||
			res.Header().Get("Cache-Control") != "no-store" || res.Body.String() != "body{}" {
			t.Errorf("%s: status=%d headers=%v", target, res.Code, res.Header())
		}
	}
}

func TestSPAOverrideAndAcceptFieldLines(t *testing.T) {
	t.Parallel()
	h := newHandler(t, func(c *Config) {
		c.Root = fixture(t)
		c.SPAMode = true
		c.CacheControl["*"] = "no-store"
	})
	for _, tc := range []struct {
		fields []string
		code   int
	}{
		{[]string{"application/json", "text/html"}, 200},
		{[]string{"application/json, text/html"}, 200},
		{[]string{"text/html; q=0.001"}, 200},
		{[]string{"text/html; q=1.000"}, 200},
		{[]string{`text/html; q=""`}, 404},
		{[]string{"text/html; q=1e-1"}, 404},
		{[]string{"text/html; q=0.0001"}, 404},
		{[]string{"text/html; q=1.001"}, 404},
		{[]string{"text/html; q=0.000"}, 404},
	} {
		req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
		for _, field := range tc.fields {
			req.Header.Add("Accept", field)
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != tc.code || res.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Accept=%q: status=%d cache=%q", tc.fields, res.Code, res.Header().Get("Cache-Control"))
		}
	}
}

func TestRegularFileCannotHaveChildren(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	for _, strict := range []bool{false, true} {
		h := newHandler(t, func(c *Config) {
			c.Root, c.DisableSymlinks, c.ErrorPage404 = root, strict, "404.html"
		})
		res := do(h, http.MethodGet, "/file.txt/child", nil)
		if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), "gone") {
			t.Errorf("strict=%v: status=%d", strict, res.Code)
		}
	}
}

func TestStrictLinkPolicyChecksComponents(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	h := newHandler(t, func(c *Config) { c.Root = root; c.DisableSymlinks = true })
	if res := do(h, http.MethodGet, "/sub/nested/b.txt", nil); res.Code != http.StatusOK {
		t.Errorf("ordinary nested file returned %d", res.Code)
	}
	if err := os.Symlink("sub", filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if res := do(h, http.MethodGet, "/alias/a.txt", nil); res.Code != http.StatusNotFound {
		t.Errorf("symlinked component returned %d", res.Code)
	}
}

func TestStrictPolicyAllowsCaseInsensitiveIndex(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Index.html"), []byte("site index"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "index.html")); err != nil {
		t.Skip("fixture filesystem is case sensitive")
	}
	h := newHandler(t, func(c *Config) { c.Root = root; c.DisableSymlinks = true })
	res := do(h, http.MethodGet, "/", nil)
	if res.Code != http.StatusOK || res.Body.String() != "site index" {
		t.Errorf("case-insensitive index returned %d", res.Code)
	}
}
