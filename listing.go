package v3

import (
	"bytes"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// listingHTML is the directory index. It is deliberately self-contained: no
// fonts, scripts or images are fetched, so it renders on an air-gapped host and
// survives a strict Content-Security-Policy. Keep every template action out of
// the style block; html/template parses that block as CSS.
const listingHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="dark light">
<meta name="robots" content="noindex">
<title>Index of {{.Path}}</title>
<style>
:root{
  color-scheme:dark light;
  --bg:Canvas;
  --ink:CanvasText;
  --muted:CanvasText;
  --faint:CanvasText;
  --line:color-mix(in oklab, var(--ink) 12%, transparent);
  --accent:LinkText;
  --dir:LinkText;
  --ease:cubic-bezier(.2,.7,.2,1);
  --dur:200ms;
  --mono:ui-monospace,SFMono-Regular,"SF Mono",Menlo,Consolas,"Liberation Mono",monospace;
  --sans:system-ui,-apple-system,"Segoe UI",Roboto,Helvetica,Arial,sans-serif;
}
@media (prefers-color-scheme:light){
  :root{
    --bg:Canvas;
    --ink:CanvasText;
    --muted:CanvasText;
    --faint:CanvasText;
    --line:color-mix(in oklab, var(--ink) 14%, transparent);
    --accent:LinkText;
    --dir:LinkText;
  }
}
*,*::before,*::after{box-sizing:border-box}
html{-webkit-text-size-adjust:100%}
body{
  margin:0;
  min-height:100dvh;
  background:var(--bg);
  color:var(--ink);
  font:400 15px/1.55 var(--sans);
  -webkit-font-smoothing:antialiased;
}
main{width:min(980px,100%);margin:0 auto;padding:clamp(28px,5vw,64px) clamp(16px,4vw,32px) 80px}
a:focus-visible{outline:2px solid var(--accent);outline-offset:2px;border-radius:3px}
.crumbs{display:flex;flex-wrap:wrap;align-items:baseline;gap:6px;
  font:500 11.5px/1 var(--mono);letter-spacing:.06em;text-transform:uppercase;color:var(--faint)}
.crumbs a{color:inherit;text-decoration:none;padding:4px 2px;transition:color var(--dur) var(--ease)}
.crumbs a:hover{color:var(--accent)}
.crumbs a[aria-current]{color:var(--ink)}
.sep{color:color-mix(in oklab,var(--faint) 55%,transparent)}
h1{margin:14px 0 0;font-size:clamp(20px,3.4vw,30px);font-weight:600;letter-spacing:-.02em;text-wrap:balance}
h1 .path{font-family:var(--mono);font-weight:500;color:var(--muted);word-break:break-all}
.meta{margin:10px 0 0;font:400 11.5px/1 var(--mono);letter-spacing:.04em;color:var(--faint)}
.board{margin-top:clamp(24px,4vw,40px);border-top:1px solid var(--line)}
.board-head,.row{display:grid;grid-template-columns:26px minmax(0,1fr) 88px 116px;gap:0 14px;align-items:center}
.board-head{
  position:sticky;top:0;z-index:2;
  padding:11px 8px;
  background:var(--bg);
  border-bottom:1px solid var(--line);
  font:500 10.5px/1 var(--mono);letter-spacing:.10em;text-transform:uppercase;color:var(--faint);
}
.board-head span:first-child{grid-column:1/3}
.rows{margin:0;padding:0;list-style:none}
.row{
  position:relative;
  padding:11px 8px;
  border-bottom:1px solid color-mix(in oklab, var(--line) 55%, transparent);
  transition:background-color var(--dur) var(--ease);
  animation:rise var(--dur) var(--ease) both;
  animation-delay:var(--d,0ms);
}
.row::before{
  content:"";position:absolute;left:0;top:7px;bottom:7px;width:2px;border-radius:2px;
  background:var(--accent);transform:scaleY(0);transform-origin:center;
  transition:transform 180ms var(--ease);
}
.row:hover{background:color-mix(in oklab, var(--ink) 5%, transparent)}
.row:hover::before,.row:focus-within::before{transform:scaleY(1)}
.glyph{grid-column:1;position:relative;width:20px;height:16px}
.glyph::before{
  content:"";position:absolute;left:2px;top:5px;width:15px;height:10px;
  border:1.5px solid var(--faint);border-radius:2px;
  transition:border-color var(--dur) var(--ease),transform var(--dur) var(--ease);
}
.glyph::after{
  content:"";position:absolute;left:2px;top:2px;width:8px;height:4px;
  border:1.5px solid var(--faint);border-bottom:0;border-radius:2px 2px 0 0;
  opacity:0;transition:opacity var(--dur) var(--ease),border-color var(--dur) var(--ease);
}
[data-kind="dir"] .glyph::before{border-color:var(--dir)}
[data-kind="dir"] .glyph::after{opacity:1;border-color:var(--dir)}
.row:hover .glyph::before{transform:translateY(-1px)}
.name{grid-column:2;display:flex;min-width:0;color:var(--ink);text-decoration:none;font-size:14.5px}
.name .label{
  overflow:hidden;text-overflow:ellipsis;white-space:nowrap;padding-bottom:1px;
  background-image:linear-gradient(currentColor,currentColor);
  background-repeat:no-repeat;background-position:0 100%;background-size:0% 1px;
  transition:background-size 260ms var(--ease);
}
.row:hover .name .label{background-size:100% 1px}
.size{grid-column:3;text-align:right;font:400 12px/1 var(--mono);
  color:var(--muted);font-variant-numeric:tabular-nums}
.mod{grid-column:4;text-align:right;font:400 12px/1 var(--mono);
  color:var(--faint);font-variant-numeric:tabular-nums}
.empty{padding:56px 8px;text-align:center;color:var(--faint);font:400 13px/1.7 var(--mono)}
.foot{margin-top:22px;display:flex;justify-content:space-between;gap:12px;
  font:400 10.5px/1 var(--mono);letter-spacing:.08em;text-transform:uppercase;color:var(--faint)}
.row:nth-child(1){--d:0ms}
.row:nth-child(2){--d:18ms}
.row:nth-child(3){--d:36ms}
.row:nth-child(4){--d:54ms}
.row:nth-child(5){--d:72ms}
.row:nth-child(6){--d:90ms}
.row:nth-child(7){--d:108ms}
.row:nth-child(8){--d:126ms}
.row:nth-child(9){--d:144ms}
.row:nth-child(10){--d:162ms}
.row:nth-child(11){--d:180ms}
.row:nth-child(12){--d:198ms}
.row:nth-child(13){--d:216ms}
.row:nth-child(14){--d:234ms}
.row:nth-child(15){--d:252ms}
.row:nth-child(16){--d:270ms}
.row:nth-child(17){--d:288ms}
.row:nth-child(18){--d:306ms}
@keyframes rise{from{opacity:0;transform:translateY(6px)}to{opacity:1;transform:none}}
@media (max-width:640px){
  .board-head,.row{grid-template-columns:22px minmax(0,1fr) auto;gap:0 10px}
  .board-head span:first-child{grid-column:1/3}
  .board-head span:nth-child(3),.mod{display:none}
  .name{font-size:14px}
}
@media (prefers-reduced-motion:reduce){
  *{animation-duration:.001ms!important;animation-delay:0ms!important;transition-duration:.001ms!important}
}
</style>
</head>
<body>
<main>
  <nav class="crumbs" aria-label="Breadcrumb">
    {{range .Crumbs}}<a href="{{.Href}}"{{if .Last}} aria-current="page"{{end}}>{{.Name}}</a>{{if not .Last}}<span class="sep" aria-hidden="true">/</span>{{end}}{{end}}
  </nav>
  <h1>Index of <span class="path">{{.Path}}</span></h1>
  <p class="meta">{{.Count}} entries · {{.Total}}</p>

  <div class="board">
    <div class="board-head" aria-hidden="true">
      <span>Name</span><span>Size</span><span>Modified</span>
    </div>
    <ul class="rows">
      {{if .Parent}}
      <li class="row" data-kind="dir">
        <span class="glyph" aria-hidden="true"></span>
        <a class="name" href="{{.Parent}}"><span class="label">..</span></a>
        <span class="size">—</span>
        <span class="mod">—</span>
      </li>
      {{end}}
      {{range .Entries}}
      <li class="row" data-kind="{{.Kind}}">
        <span class="glyph" aria-hidden="true"></span>
        <a class="name" href="{{.Href}}"><span class="label">{{.Label}}</span></a>
        <span class="size">{{.Size}}</span>
        <span class="mod">{{.Mod}}</span>
      </li>
      {{end}}
    </ul>
    {{if not .Entries}}<p class="empty">This folder is empty.</p>{{end}}
  </div>

  <div class="foot"><span>statiq</span><span>static files, served by traefik</span></div>
</main>
</body>
</html>
`

var listingTemplate = template.Must(template.New("listing").Parse(listingHTML))

type crumb struct {
	Name string
	Href string
	Last bool
}

type listingEntry struct {
	Name  string
	Label string
	Href  string
	Kind  string
	Size  string
	Mod   string
}

type listingData struct {
	Path    string
	Crumbs  []crumb
	Entries []listingEntry
	Count   int
	Total   string
	Parent  string
}

func (h *handler) serveListing(rw http.ResponseWriter, req *http.Request, f *os.File, upath string) {
	const maxEntries = 4096
	items, err := f.Readdir(maxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		http.Error(rw, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	if len(items) > maxEntries {
		http.Error(rw, "Directory listing exceeds the entry limit", http.StatusServiceUnavailable)
		return
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].IsDir() != items[j].IsDir() {
			return items[i].IsDir()
		}
		return strings.ToLower(items[i].Name()) < strings.ToLower(items[j].Name())
	})

	entries := make([]listingEntry, 0, len(items))
	var total int64
	for _, item := range items {
		if !item.IsDir() && !item.Mode().IsRegular() {
			continue
		}
		entry := listingEntry{
			Name:  item.Name(),
			Label: item.Name(),
			Href:  "./" + url.PathEscape(item.Name()),
			Kind:  "file",
			Size:  humanSize(item.Size()),
			Mod:   item.ModTime().UTC().Format("2006-01-02"),
		}
		if item.IsDir() {
			entry.Kind = "dir"
			entry.Label = item.Name() + "/"
			entry.Href += "/"
			entry.Size = "—"
		} else {
			total += item.Size()
			if ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(item.Name())), "."); ext != "" {
				entry.Kind = ext
			}
		}
		entries = append(entries, entry)
	}

	data := listingData{
		Path:    upath,
		Crumbs:  crumbsFor(upath),
		Entries: entries,
		Count:   len(entries),
		Total:   humanSize(total),
	}
	if upath != "/" {
		data.Parent = "../"
	}

	header := rw.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "private, no-cache")
	header.Set("X-Content-Type-Options", "nosniff")
	if h.cors != nil {
		h.cors.decorate(header, req)
	}

	var output bytes.Buffer
	if err := listingTemplate.Execute(&output, data); err != nil {
		http.Error(rw, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	header.Set("Content-Length", strconv.Itoa(output.Len()))
	if req.Method != http.MethodHead {
		if _, err := output.WriteTo(rw); err != nil {
			slog.Debug("statiq: listing response interrupted")
		}
	}
}

func crumbsFor(upath string) []crumb {
	trimmed := strings.Trim(upath, "/")
	out := []crumb{{Name: "root", Href: "/", Last: trimmed == ""}}
	if trimmed == "" {
		return out
	}
	href := ""
	parts := strings.Split(trimmed, "/")
	for i, part := range parts {
		if part == "" {
			continue
		}
		href += "/" + url.PathEscape(part)
		out = append(out, crumb{Name: part, Href: href + "/", Last: i == len(parts)-1})
	}
	return out
}

func humanSize(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	value := float64(n)
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	if value >= 100 {
		return strconv.FormatFloat(value, 'f', 0, 64) + " " + units[unit]
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " " + units[unit]
}
