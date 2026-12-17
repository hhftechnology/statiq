# Contributing to Statiq

Work on dev or a branch based on dev. Keep Go dependencies at zero and use the standard library. Statiq is a terminal Traefik middleware: do not forward to the next handler. Preserve a single file-opening boundary for ordinary files, indexes, SPA shells, and custom errors. Every public configuration change should come with tests and corresponding documentation.

## Verification

Use Go 1.27.5 and the pinned lint and vulnerability tooling in the workflow. Run:

    make check
    TRAEFIK_BIN=/path/to/traefik YAEGI_RUNTIME=v1 make smoke
    TRAEFIK_BIN=/path/to/traefik YAEGI_RUNTIME=v2 make smoke

Use Traefik 3.8.2 for the smoke checks. Interpretability is part of the contract: native Go tests alone cannot prove that Traefik can load the plugin. For demo changes, try the local Compose example and check keyboard access, light and dark contrast, reduced motion, and network requests.

## Release

A qualifying pull request merge into master is eligible for automatic release after verification of that exact commit. The first v3 release starts at v3.0.0; later eligible merges increment the patch number of the configured series. Dev pushes and pull-request verification do not publish. Do not create or move release tags by hand.

After publication, separately confirm that the exact version resolves as a public Go module and that a clean Traefik instance can fetch it from the catalog. If catalog indexing fails, keep the local-plugin install path documented; do not replace an existing tag.
