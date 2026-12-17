# Security reporting

Use [GitHub private vulnerability reporting](https://github.com/hhftechnology/statiq/security/advisories/new) if it is available. If you cannot open a private advisory, contact an HHF Technology maintainer privately through the [support forum](https://forum.hhf.technology/). Do not post exploit details, private paths, or credentials in a public issue.

| Release line | Guidance |
|---|---|
| 3.x | Current development and security fixes. Upgrade to the newest patch when available. |
| 1.x | Legacy. Plan to migrate after validating your configuration on v3. |

## Deployment boundary

Statiq runs inside Traefik and serves a directory as an HTTP response. Serve only intended site files, from a trusted read-only mount. Never expose your host root, repository, secrets, or a writable upload directory. Keep directory listing disabled unless you intend to publish the inventory. The `root` setting is required; a filesystem root is rejected. `disableSymlinks: true` refuses symbolic links below the configured root, including links within the site. It does not detect hard links; review content and use a dedicated filesystem if hard links to sensitive files are a concern.

The original Yaegi runtime used by Traefik 3.8.2 does not expose Go’s `os.OpenRoot`. Statiq resolves and checks a pathname before opening it; that is not an atomic check and open. Keep the site tree and its parent paths under trusted operator control while serving it. A read-only bind mount does not prevent another process with write access to the same tree from changing it.

Statiq does not authenticate callers, and CORS does not replace authentication. Put authentication before Statiq or restrict the listening network. Patch Traefik and the host independently: a clean plugin vulnerability scan does not attest to either.
