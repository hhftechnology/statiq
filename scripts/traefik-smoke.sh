#!/usr/bin/env bash
# Boots a real Traefik with this plugin mounted from plugins-local and asserts
# the HTTP behaviour the middleware promises. Runs once per Yaegi runtime.
#
#   TRAEFIK_BIN=/path/to/traefik YAEGI_RUNTIME=v1 make smoke
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
bin="$(realpath "${TRAEFIK_BIN:?set TRAEFIK_BIN to the verified Traefik binary}")"
runtime="${YAEGI_RUNTIME:-v1}"
case "$runtime" in v1|v2) ;; *) echo "YAEGI_RUNTIME must be v1 or v2" >&2; exit 2 ;; esac

dir="$(mktemp -d)"
pids=()
cleanup() {
  status=$?
  if (( status != 0 )); then sed 's/\x1b\[[0-9;]*m//g' "$dir/traefik.log" >&2 || true; fi
  for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
  for pid in "${pids[@]}"; do wait "$pid" 2>/dev/null || true; done
  rm -rf -- "$dir"
}
trap cleanup EXIT

# --- plugin source -----------------------------------------------------------
module="$(sed -n 's/^module[[:space:]]*//p' "$repo/go.mod")"
[[ -n "$module" ]] || { echo "go.mod has no module line" >&2; exit 1; }
plugin="plugins-local/src/$module"
mkdir -p "$dir/$plugin/.assets"
# Copy the package, not the tests: Yaegi interprets every .go file in the
# directory and a _test.go file would drag in the testing package.
find "$repo" -maxdepth 1 -name '*.go' ! -name '*_test.go' -exec cp {} "$dir/$plugin/" \;
cp "$repo/go.mod" "$repo/.traefik.yml" "$dir/$plugin/"
cp "$repo/.assets/icon.png" "$dir/$plugin/.assets/"

# --- fixture site ------------------------------------------------------------
site="$dir/site"
mkdir -p "$site/sub/nested" "$site/spa-root" "$site/assets"
printf '<h1>root index</h1>\n' > "$site/index.html"
printf 'hello world\n' > "$site/file.txt"
printf 'nested\n' > "$site/sub/a.txt"
printf 'deep\n' > "$site/sub/nested/b.txt"
printf '<h1>custom 404</h1>\n' > "$site/404.html"
printf '<h1>spa shell</h1>\n' > "$site/spa-root/index.html"
printf 'body{}' > "$site/assets/app.css"
ln -s file.txt "$site/alias.txt"
ln -s cycle.txt "$site/cycle.txt"

port() {
  python3 - <<'PY'
from socket import socket
with socket() as s:
    s.bind(("127.0.0.1", 0))
    print(s.getsockname()[1])
PY
}
http_port="$(port)"

cat > "$dir/static.yml" <<YAML
entryPoints:
  web:
    address: "127.0.0.1:$http_port"
providers:
  file:
    filename: "$dir/dynamic.yml"
    watch: false
experimental:
  defaultRuntimeVersion: "$runtime"
  localPlugins:
    statiq:
      moduleName: "$module"
YAML

cat > "$dir/dynamic.yml" <<YAML
http:
  routers:
    files:
      rule: 'Host(\`files.test\`)'
      middlewares: [files]
      service: noop@internal
    app:
      rule: 'Host(\`app.test\`)'
      middlewares: [app]
      service: noop@internal
  middlewares:
    files:
      plugin:
        statiq:
          root: "$site"
          enableDirectoryListing: true
          errorPage404: "404.html"
          disableSymlinks: true
          cacheControl:
            ".html": "no-cache"
            "*": "public, max-age=600"
          cors:
            allowOrigins: ["https://app.example.com"]
            allowMethods: [GET, HEAD, OPTIONS]
            allowHeaders: [Content-Type, Range]
            exposeHeaders: [ETag, Content-Length, Content-Range]
            maxAge: 600
            addVaryHeader: true
    app:
      plugin:
        statiq:
          root: "$site"
          spaMode: true
          spaIndex: "spa-root/index.html"
          spaExclude: ["/assets"]
YAML

cd "$dir"
"$bin" --configFile="$dir/static.yml" > "$dir/traefik.log" 2>&1 &
pids+=("$!")

# --- assertions --------------------------------------------------------------
status=""
for _ in $(seq 1 600); do
  kill -0 "${pids[0]}" 2>/dev/null || break
  status="$(curl -q --noproxy '*' -s -o /dev/null -w '%{http_code}' --max-time 2 \
    -H 'Host: files.test' "http://127.0.0.1:$http_port/file.txt" || true)"
  [[ "$status" == "200" ]] && break
  sleep 0.1
done
[[ "$status" == "200" ]] || { echo "Traefik never served the fixture (last=$status)" >&2; exit 1; }

failures=0
checks=0
request() { # host, path, then curl args
  local host="$1" path="$2"
  shift 2
  curl -q --noproxy '*' -s -D "$dir/headers" -o "$dir/body" -w '%{http_code}' --max-time 5 \
    -H "Host: $host" "$@" "http://127.0.0.1:$http_port$path"
}
expect() {
  checks=$((checks + 1))
  local name="$1" want="$2" host="$3" path="$4"
  shift 4
  local got
  got="$(request "$host" "$path" "$@")"
  if [[ "$got" == "$want" ]]; then
    printf '  ok   %-32s %s\n' "$name" "$got"
  else
    printf '  FAIL %-32s want %s, got %s\n' "$name" "$want" "$got" >&2
    failures=$((failures + 1))
  fi
}
expect_header() {
  checks=$((checks + 1))
  local name="$1" key="$2" want="$3"
  local got
  got="$(awk -v key="$key" 'tolower($0) ~ "^" tolower(key) ":" {sub(/^[^:]*:[[:space:]]*/, ""); sub(/\r$/, ""); print; exit}' "$dir/headers")"
  if [[ "$got" == "$want" ]]; then
    printf '  ok   %-32s %s\n' "$name" "$got"
  else
    printf '  FAIL %-32s want %q, got %q\n' "$name" "$want" "$got" >&2
    failures=$((failures + 1))
  fi
}
expect_no_header() {
  checks=$((checks + 1))
  local name="$1" key="$2"
  if grep -qi "^$key:" "$dir/headers"; then
    printf '  FAIL %-32s unexpected %s\n' "$name" "$key" >&2
    failures=$((failures + 1))
  else
    printf '  ok   %-32s absent\n' "$name"
  fi
}
expect_body() {
  checks=$((checks + 1))
  local name="$1" needle="$2"
  if grep -qF -- "$needle" "$dir/body"; then
    printf '  ok   %-32s body\n' "$name"
  else
    printf '  FAIL %-32s body lacks %q\n' "$name" "$needle" >&2
    failures=$((failures + 1))
  fi
}

expect "index" 200 files.test /
expect_header "  html cache" cache-control no-cache
expect "file" 200 files.test /file.txt
expect_header "  wildcard cache" cache-control "public, max-age=600"
etag="$(awk 'tolower($0) ~ /^etag:/ {sub(/^[^:]*:[[:space:]]*/, ""); sub(/\r$/, ""); print; exit}' "$dir/headers")"
[[ "$etag" == W/\"*\" ]] && printf '  ok   %-32s %s\n' "  etag present" "$etag" ||
  { printf '  FAIL %-32s missing or not weak\n' "  etag present" >&2; failures=$((failures + 1)); }
checks=$((checks + 1))
expect "head" 200 files.test /file.txt -I
expect "conditional get" 304 files.test /file.txt -H "If-None-Match: $etag"
expect "range" 206 files.test /file.txt -H 'Range: bytes=0-3'
expect_header "  content-range" content-range "bytes 0-3/12"
expect "post rejected" 405 files.test /file.txt -X POST -d 'x=1'
expect_header "  allow" allow "GET, HEAD, OPTIONS"
expect "options" 204 files.test /file.txt -X OPTIONS
expect "preflight" 204 files.test /api/thing -X OPTIONS \
  -H 'Origin: https://app.example.com' -H 'Access-Control-Request-Method: GET'
expect_header "  allow-origin" access-control-allow-origin "https://app.example.com"
expect_header "  allow-methods" access-control-allow-methods "GET, HEAD, OPTIONS"
expect_header "  allow-headers" access-control-allow-headers "Content-Type, Range"
expect_header "  max-age" access-control-max-age 600
expect_vary() {
  checks=$((checks + 1))
  if awk -v token="$1" '
    tolower($0) ~ /^vary:/ {
      gsub(/\r/, ""); sub(/^[^:]*:[[:space:]]*/, "");
      n = split(tolower($0), values, /[[:space:]]*,[[:space:]]*/);
      for (i = 1; i <= n; i++) if (values[i] == tolower(token)) found = 1
    }
    END { exit !found }
  ' "$dir/headers"; then
    printf '  ok   %-32s %s\n' '  vary includes' "$1"
  else
    printf '  FAIL %-32s missing %s\n' '  vary includes' "$1" >&2
    failures=$((failures + 1))
  fi
}
expect_vary Origin
expect_vary Access-Control-Request-Method
expect_vary Access-Control-Request-Headers
expect_vary Access-Control-Request-Private-Network
expect "preflight other origin" 204 files.test /api/thing -X OPTIONS \
  -H 'Origin: https://unlisted.test' -H 'Access-Control-Request-Method: GET'
expect_no_header "  allow-origin withheld" access-control-allow-origin
expect "cross-origin get" 200 files.test /file.txt -H 'Origin: https://app.example.com'
expect_header "  allow-origin" access-control-allow-origin "https://app.example.com"
expect "same-origin get" 200 files.test /file.txt
expect_no_header "  allow-origin absent" access-control-allow-origin
expect_vary Origin
expect "directory listing" 200 files.test /sub/
expect_body "  lists a.txt" a.txt
expect "directory redirect" 301 files.test "/sub?view=1"
expect_header "  redirect query" location "/sub/?view=1"
expect "missing" 404 files.test /nope
expect_body "  custom 404 body" "custom 404"
expect_header "  404 is not cached" cache-control no-store
expect_no_header "  404 has no ETag" etag
expect "optional symlink refusal" 404 files.test /alias.txt
expect_body "  refused alias uses custom 404" "custom 404"
expect_header "  refused alias not cached" cache-control no-store
expect "unresolvable site link" 404 files.test /cycle.txt
expect_body "  cyclic link uses custom 404" "custom 404"
expect "in-root symlink allowed" 200 app.test /alias.txt
expect_body "  in-root content" "hello world"
expect "spa route" 200 app.test /dashboard -H 'Accept: text/html'
expect_body "  spa shell" "spa shell"
expect "spa asset miss" 404 app.test /assets/missing.js
expect "spa excluded prefix" 404 app.test /assets/anything -H 'Accept: text/html'
expect "spa non-navigation" 404 app.test /dashboard2

if grep -qiE 'superfluous|panic|plugin .*error' "$dir/traefik.log"; then
  printf '  FAIL %-32s log noise\n' "log" >&2
  sed 's/\x1b\[[0-9;]*m//g' "$dir/traefik.log" | grep -iE 'superfluous|panic|plugin .*error' >&2
  failures=$((failures + 1))
fi

if (( failures > 0 )); then
  printf 'Traefik / Yaegi %s: %d check(s) failed\n' "$runtime" "$failures" >&2
  exit 1
fi
printf 'Traefik / Yaegi %s: %s routing checks passed\n' "$runtime" "$checks"
