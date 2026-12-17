# Statiq: Static file server for Traefik v3

![Statiq, a Traefik middleware by HHF Technology](.assets/banner.png)

[![CI](https://github.com/hhftechnology/statiq/actions/workflows/ci.yml/badge.svg)](https://github.com/hhftechnology/statiq/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/hhftechnology/statiq)](https://github.com/hhftechnology/statiq/releases)
[![Contributors](https://img.shields.io/github/contributors/hhftechnology/statiq)](https://github.com/hhftechnology/statiq/graphs/contributors)
[![Issues](https://img.shields.io/github/issues/hhftechnology/statiq)](https://github.com/hhftechnology/statiq/issues)
[![License](https://img.shields.io/github/license/hhftechnology/statiq)](LICENSE)

Statiq serves a directory directly from Traefik, without an upstream web server. It handles byte ranges, conditional requests, optional directory indexes, SPA navigation fallback, custom 404s, and CORS.

[Discuss on the HHF forum](https://forum.hhf.technology/c/traefik-plugins-tools/statiq) · [Report a bug](https://github.com/hhftechnology/statiq/issues) · [Report a security issue](SECURITY.md)

[Try with Docker Compose](#try-with-docker-compose) · [Install in existing Traefik](#install-in-existing-traefik) · [Configuration](#configuration) · [CORS](#cross-origin-access) · [Upgrade from 1.x](#upgrade-from-1x)

## Requirements

- **Traefik:** the examples pin v3.8.2. CI exercises Yaegi v1 and v2 in a real Traefik process.
- **Go:** 1.27.5 for contributor checks; not needed to run the plugin in Traefik.
- **Docker Compose:** v2.23.1 or newer for the standalone example below. The plugin itself has no third-party Go dependencies.

## Try with Docker Compose

This example starts a separate Traefik with a loopback-only HTTP listener and the interactive demo. It uses the checked-out source, so it does not depend on the Traefik Plugin Catalog or require any credentials. No dashboard, Docker socket, or upstream server is needed.

### 1. Get the source and stage the plugin

Run from a shell with Git and Docker. Choose a trusted tag or review the source before running it; a Traefik plugin executes in the Traefik process.

```bash
git clone https://github.com/hhftechnology/statiq.git
cd statiq
# For the v3 code before the release, check out the review branch.
git switch dev

plugin=examples/compose/plugins-local/src/github.com/hhftechnology/statiq/v3
mkdir -p "$plugin"
cp go.mod .traefik.yml "$plugin/"
for file in ./*.go; do
  case "$file" in
    *_test.go) ;;
    *) cp "$file" "$plugin/" ;;
  esac
done
```

Use the same staging step after switching to a reviewed v3 tag. If you switch between versions, remove and recreate the example's staged plugin directory first so old files are not loaded.

### 2. Start the example

```bash
docker compose -f examples/compose/compose.yml config -q
docker compose -f examples/compose/compose.yml up -d
```

The complete [Compose file](examples/compose/compose.yml) includes Traefik's dynamic configuration. Statiq serves [.assets/index.html](.assets/index.html) from a read-only file mount. Open [http://127.0.0.1:8080](http://127.0.0.1:8080). The demo displays the live cache and ETag headers; its buttons make real requests to the same local origin.

### 3. Check the results

```bash
curl -I http://127.0.0.1:8080/
curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8080/missing.html
curl -sS -D - -o /dev/null -H 'Range: bytes=0-31' http://127.0.0.1:8080/
```

Expect `200` with `Cache-Control: private, no-cache` and an `ETag`, then `404`, then `206` with a `Content-Range` header. If the port is busy, change only the host port in the Compose mapping. If the demo does not load, check `docker compose -f examples/compose/compose.yml logs traefik` for errors opening the source, module, or site files.

### 4. Stop the example

```bash
docker compose -f examples/compose/compose.yml down
```

This only stops the example; your source checkout is unchanged.

## Install in existing Traefik

Keep existing providers, entrypoints, and routers. Add a new route for Statiq rather than replacing unrelated configuration. The public example assumes an existing HTTPS entrypoint named `websecure` and TLS configured for the site hostname.

### Static configuration: register the plugin

Use a local copy of reviewed v3 source before the release, or whenever the catalog has not indexed the selected tag. Add this to Traefik's **static** configuration:

```yaml
experimental:
  localPlugins:
    statiq:
      moduleName: github.com/hhftechnology/statiq/v3
```

Relative to Traefik's working directory, stage the source at `plugins-local/src/github.com/hhftechnology/statiq/v3/`. If Traefik runs in a container, mount the staged source there read-only, as in the Compose example.

After `v3.0.0` is published **and the catalog lists this exact module and version**, you can replace the local registration with this catalog registration. Do not enable both:

```yaml
experimental:
  plugins:
    statiq:
      moduleName: github.com/hhftechnology/statiq/v3
      version: v3.0.0
```

A GitHub release or a successful Go module download does not prove the Traefik catalog can install the plugin. If Traefik reports `Unknown plugin`, use local mode and check the exact module path and tag in the catalog before switching.

### Dynamic configuration: publish a directory

Mount only the intended site content at `/srv/www` on the Traefik host or inside its container. Use Traefik's file provider and merge this into a dynamic configuration file. Replace the hostname with yours, point DNS at Traefik, and use your existing certificate or certificate resolver.

```yaml
http:
  routers:
    statiq-site:
      rule: "Host(`www.example.com`)"
      entryPoints: [websecure]
      tls: {}
      service: noop@internal
      middlewares: [statiq-site]

  middlewares:
    statiq-site:
      plugin:
        statiq:
          root: /srv/www
          disableSymlinks: true
```

Restart Traefik after editing its static configuration. Check the logs for successful startup, then request `https://www.example.com/`. `noop@internal` is a placeholder: Statiq answers requests without forwarding them. Middleware that must see the request or wrap the response (authentication, headers, rate limiting, compression) belongs **before** Statiq in the router's middleware order. Anything after Statiq does not run.

## Configuration

| Key | Default | Behavior |
|---|---|---|
| `root` | required | Existing content directory, relative to Traefik's working directory or absolute. The filesystem root is rejected, including a symlink that resolves to it. |
| `enableDirectoryListing` | `false` | Show a directory listing when no index file is found. |
| `indexFiles` | `[index.html, index.htm]` | Plain file names tried in order; no separators. |
| `spaMode` | `false` | Return the HTML shell for eligible navigation misses. |
| `spaIndex` | `index.html` | Shell file relative to `root`. It must exist when SPA mode is enabled. |
| `spaExclude` | `[]` | Prefixes that never fall back. `/api` also matches `/api/items`, not `/apiculture`. |
| `errorPage404` | empty | Optional existing regular file relative to `root`. It returns status `404` with `no-store`. |
| `cacheControl` | `{}` | Extension-to-header map; `*` is the fallback key. |
| `defaultCacheControl` | empty | Overrides built-in caching when neither the extension nor `*` matches. |
| `disableSymlinks` | `false` | With `true`, reject all symlinks below the configured root, even links to files inside the site. When `false`, only in-site symlinks are allowed. |
| `cors` | unset | Optional browser cross-origin policy (see below). |

Unavailable files and refused paths use the same missing-file response. As with any miss, an eligible SPA navigation may receive its shell. Paths containing colons or backslashes are not served on any platform.

### Caching and byte ranges

Files normally return an `ETag` and, when their timestamp is available, `Last-Modified`. Matching conditional requests can return `304` instead of retransmitting the file. Ordinary files support `Range` requests. The metadata-based ETag is weak: it works for revalidation, not as a strong `If-Range` validator. Do not reuse file modification times when changing content.

The defaults are `private, no-cache` for HTML (revalidate before reuse) and `private, max-age=3600` for other files. Shared caches may not store either. Only opt into `public` caching for content that is public to everyone. For sensitive responses, override the policy with `no-store`. Use `immutable` only when **every** matching URL changes when its contents change; otherwise users can see stale files.

```yaml
cacheControl:
  ".html": "no-cache"
  ".css": "public, max-age=600"
  "*": "public, max-age=3600"
```

### SPA navigation and custom errors

Set these under the plugin in the dynamic example. The shell and custom error page should be regular files under the same root.

```yaml
root: /srv/www
disableSymlinks: true
spaMode: true
spaIndex: index.html
spaExclude: ["/api", "/assets"]
errorPage404: errors/404.html
```

An eligible miss with `Accept: text/html` may return the shell. A missing script, image, or excluded API path still returns `404`. An `Accept` header that does not allow HTML does not get the shell.

### Directory listings

Set `enableDirectoryListing: true` only where you intend to publish file names, sizes, and modification times. The Compose demo normally mounts just one HTML file. To try a listing, create a dedicated site directory from the repository root:

```bash
mkdir -p examples/compose/site/listing
cp .assets/index.html examples/compose/site/index.html
printf 'Example file\n' > examples/compose/site/listing/example.txt
```

In `examples/compose/compose.yml`, replace only the bind mount with the `/srv/www/index.html` target. Keep the plugin-source mount:

```yaml
- type: bind
  source: ./site
  target: /srv/www
  read_only: true
  bind:
    create_host_path: false
```

Under the demo's `plugin.statiq` configuration in the same file, add `enableDirectoryListing: true` next to `disableSymlinks: true`. Run `docker compose -f examples/compose/compose.yml up -d` again and open [http://127.0.0.1:8080/listing/](http://127.0.0.1:8080/listing/). You should see `example.txt`. Mount only intended site content, not the repository itself.

## Cross-origin access

By default, Statiq does not grant other origins permission to read its responses. If a browser app at `https://app.example.com` needs assets from this service, add this under the plugin configuration:

```yaml
cors:
  allowOrigins: ["https://app.example.com"]
  allowMethods: [GET, HEAD, OPTIONS]
  allowHeaders: [Content-Type, Range]
  exposeHeaders: [ETag, Content-Length, Content-Range, Accept-Ranges]
  maxAge: 600
```

The plugin can return a bodyless `204` preflight without opening a file. Inspect `Access-Control-Allow-Origin`, not just the status: a rejected request does not get that header. A plain `OPTIONS` request (without the CORS request headers) is not a preflight.

```bash
curl -i -X OPTIONS https://www.example.com/file.txt \
  -H 'Origin: https://app.example.com' \
  -H 'Access-Control-Request-Method: GET' \
  -H 'Access-Control-Request-Headers: range'
```

| Key | Default | Behavior |
|---|---|---|
| `allowOrigins` | `[]` | Exact origins. `*` is only for public noncredentialed resources. Provide an explicit origin, regex, or public wildcard. |
| `allowOriginRegex` | `[]` | Regular expressions anchored to the entire origin. Exact origins are easier to audit. |
| `allowMethods` | `[GET, HEAD, OPTIONS]` | Allowed CORS methods. `*` reflects the requested method when it is already supported by the file server. |
| `allowHeaders` | `[]` | Request headers allowed for cross-origin access. `*` reflects valid requested header names. |
| `exposeHeaders` | `[]` | Response headers browser scripts may read. |
| `allowCredentials` | `false` | Permit credentials for explicitly allowed origins. Not compatible with wildcard origins. |
| `maxAge` | `0` | Browser preflight cache lifetime in seconds. |
| `addVaryHeader` | not needed | Retained for compatibility. Statiq sends `Vary: Origin` for native CORS regardless of this setting. |
| `allowPrivateNetwork` | `false` | Allow applicable private-network preflight responses for configured origins. Not compatible with wildcard origins; browser support varies. |

CORS is a browser policy, not authorization. Keep cookies and authentication behind an access-control middleware ordered before Statiq. Do not add Traefik CORS middleware and native Statiq CORS to the same route.

### Older Statiq releases: use Traefik's headers middleware

Before v3, use [Traefik's headers middleware](https://doc.traefik.io/traefik/reference/routing-configuration/http/middlewares/headers/#cors-headers). The order is what matters:

```yaml
http:
  routers:
    site:
      rule: "Host(`www.example.com`)"
      entryPoints: [websecure]
      tls: {}
      service: noop@internal
      middlewares: [statiq-cors, statiq-site]
  middlewares:
    statiq-cors:
      headers:
        accessControlAllowOriginList: ["https://app.example.com"]
        accessControlAllowMethods: [GET, HEAD, OPTIONS]
        accessControlAllowHeaders: [Content-Type, Range]
        accessControlExposeHeaders: [ETag, Content-Length, Content-Range, Accept-Ranges]
        accessControlMaxAge: 600
        addVaryHeader: true
    statiq-site:
      plugin:
        statiq:
          root: /srv/www
```

## Security checklist

- Serve **only intended content**. Mount an isolated, trusted site directory read-only. Do not use the container root, repository checkout, home directory, or a directory writable by other users. Review the source and build output for credentials and private files before serving them.
- Keep the content tree controlled by the deployer. A read-only mount is not sufficient if another process can modify the same files or directories while Traefik is serving them. Do not serve an upload directory. See [Security reporting and deployment boundaries](SECURITY.md).
- Statiq is not authentication. Restrict the entrypoint or use authentication middleware **before** Statiq. Use HTTPS for non-local access and avoid public directory listings unless intentional.
- Files support `GET` and `HEAD`. `OPTIONS` is metadata-only; writes are not supported and other methods return `405`.

## Upgrade from 1.x

| Change | What to do |
|---|---|
| The v3 Go module has a `/v3` suffix. | Update the static `moduleName` and local plugin directory together. Do not reuse the old module path for v3. |
| Custom errors return `404`, not `200`. | Update monitors or clients that expected the previous status. |
| Methods other than `GET`, `HEAD`, and `OPTIONS` get `405`. | Do not send application write traffic to the file router. |
| HTML revalidates by default. | Review proxy and CDN cache rules. Use `defaultCacheControl` only if you need to restore a site-wide policy. |
| SPA fallback is limited to HTML navigations and respects exclusions. | Request HTML for shell navigation and keep APIs and assets excluded. |
| `root` is required and cannot be a filesystem root. Missing directories are not auto-created. | Set a dedicated content directory and check the mount and permissions before restarting Traefik. |
| Index names cannot contain directory separators. | Use plain file names in `indexFiles` and root-relative paths for `spaIndex` and `errorPage404`. |
| File access is confined to the site directory. | Move assets into the served tree instead of using links outside the root. |

## Development

```bash
make check
TRAEFIK_BIN=/path/to/traefik YAEGI_RUNTIME=v1 make smoke
TRAEFIK_BIN=/path/to/traefik YAEGI_RUNTIME=v2 make smoke
```

See [Contributing](CONTRIBUTING.md) for test and release behavior. [Apache-2.0](LICENSE).
