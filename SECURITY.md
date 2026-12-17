# Security reporting

Use [GitHub private vulnerability reporting](https://github.com/hhftechnology/statiq/security/advisories/new) if it is available. If you cannot open a private advisory, contact an HHF Technology maintainer privately through the [support forum](https://forum.hhf.technology/). Do not post exploit details, private paths, or credentials in a public issue.

| Release line | Guidance |
|---|---|
| 3.x | Current development and security fixes. Upgrade to the newest patch when available. |
| 1.x | Legacy. Plan to migrate after validating your configuration on v3. |

## Deployment boundary

Statiq runs inside Traefik and serves a directory as an HTTP response. Serve only intended site files, from a trusted read-only mount. Never expose your host root, repository, secrets, or a writable upload directory. Keep directory listing disabled unless you intend to publish the inventory. Consider enabling the symlink restriction when links are unnecessary.

Statiq does not authenticate callers, and CORS does not replace authentication. Put authentication before Statiq or restrict the listening network. Patch Traefik and the host independently: a clean plugin vulnerability scan does not attest to either.
