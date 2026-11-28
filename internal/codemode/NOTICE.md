# Code Mode provenance

This package adapts Gi's bounded MCP Code Mode implementation from
`https://github.com/rcarmo/gi`, pinned at
`bd175b96128cc496abd4426dff92d42085c3b53a`.

Copied and adapted sources and assets:

- `engine.go` and `description.go`
- `vendor/prelude.js` and `vendor/declarations.js` (`pi-codemode` 1.3.0)
- `vendor/codemode-texts.json`
- `vendor/quickjs.wasm` (`quickjs-wasi` 3.6.2)
- `vendor/VERSIONS` and the two vendored MIT license texts

The Vibes adapter narrows this host to its implemented MCP tools and applies
its own source, timeout, memory, call-count and output limits. The vendored
licenses remain beside the assets. See `docs/vibes-acp-core-plan.md` for the
acceptance gates that use this runtime.
