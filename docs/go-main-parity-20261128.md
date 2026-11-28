# Go/main parity — 28 November 2026

The restored local `go` branch is `f386986` plus portable scratch workflow fixes. It tracks `origin/go` at `52888f5` and is four historical fixture-adoption commits ahead. Published Python `main` is `7fe5521`. The restored baseline passes all existing package tests, `go vet`, and `build-go`. The first schema parity port is implemented and tested at version 16. Fixture, API, runtime and frontend parity are still incomplete.

## Baseline verification

- Restored `go` branch: detached worktree at the preserved `f386986` tip, tracking `origin/go`, with existing `AGENTS.md` and fixture-submodule edits preserved.
- Existing Go tests passed across `cmd/vibes`, `internal/agent`, ACP, Pi, app, config, DB, extensions, MCP adapter, routes and SSE. `cmd/acp-test` has no tests.
- `go vet ./cmd/... ./internal/...` passed. `build-go` produced the Go binary under `/workspace/tmp/vibes/build/go/vibes`.
- One ACP filesystem test compared a symlink-alias path with the resolved root. It now compares against `filepath.EvalSymlinks(root)` and no longer rejects the host `/workspace` alias.
- Ordinary tests used project-owned `TMPDIR` and Go module/build caches under `/workspace/tmp/vibes`. Fixed E2E/profile/report outputs move under `runs/go/<VIBES_RUN_ID>`; the reusable resolver has local and CI fallbacks and rejects conflicting/relative overrides.

## Structural gaps

Go and Python are different runtimes. A wholesale source merge is unsafe. Port each contract with independent Go tests, preserving stable current APIs and data while requiring explicit proof that Python equivalence holds.

1. **Fixture release:** Go pins `fixtures-vibes` at `v0.1.0-rc.16`; Python pins v0.3.0 at `8f760488...`. Its profile has only 20 capabilities and no tools/commands. Missing current tags include quick actions, messages tool, read-aloud, inline SVG, session picker/manage, system meters and skills. Do not advertise any tag before it has backend and browser evidence.
2. **Classic API:** Python has session registry/detail/create/rename/pin/archive/restore; canonical prompt receipts and session-scoped history, FTS search, attachments, Plan, metrics and workspace file routes. Go's older route registration covers timeline/post/thread/search/hashtag/media/workspace and legacy agent actions but not the full v0.3 path/HTTP contract.
3. **Sessions and scope:** Python binds persisted session and native owner before mutations, reads, abort and steering. Go needs equivalent persisted thread/session provenance and foreign-session denial at every new route, not query-only checks added at the edge.
4. **Database schema:** Go now exposes schema 16 through a single transactional migration sequence. It creates Python-equivalent chat sessions/backends, model preferences, Plans, followup queue, keychain/environment, prompt receipts, compaction operations and instance settings, plus archive provenance repair. Fresh, reopen, v4→16, corrupt/newer-version and idempotent behaviour require continued migration coverage as routes begin to consume the tables.
5. **Runtime state:** Python has owner-scoped Pi compaction/context readback, durable receipts, queue steering, terminal error handling, model inspection/mutation controls and session selection certainty. Go's ACP/Pi adapters expose legacy previews/actions and capability maps but lack parity contracts for these late outcomes.
6. **Shared Classic frontend:** Python binds `src/vibes/static` to `references/fixtures-vibes/ui/classic/static`. Go embeds its own `static/` bundle. Replace this through an explicit build/link binding, preserve generated asset policy, CSP/cache rules and source ownership; do not edit generated `static/dist` directly.
7. **Tools:** Python exposes session Plan, open-file acknowledgement, attachments, shell streaming, widgets and Classic `messages` with a named bearer token. Go has MCP and ACP file controls, but not the same Pi extension request envelopes, timeout/ack contract or Classic `messages` response shape.
8. **Settings/provider truth:** Python exposes runtime/config/session APIs and explicitly unavailable mutation states where capability/readback is missing. Port truthful capability descriptors and 409/501/404 outcomes, without speculative provider RPC or fake controls.
9. **Security:** New HTTP aliases must retain loopback/Origin checks, explicit session selectors, no-store/CSP/nosniff headers, symlink/path confinement and trusted single-user policy for cross-chat reads. The Go filesystem plan fix is test-only and does not weaken its policy.
10. **Observability/profiling:** Existing Go test/coverage targets write disposable data in a project root. Pre-release verification still needs measured CPU and allocation behaviour, targeted fixes, equivalent reruns and immediate raw capture disposal. No full Go parity/profile acceptance exists yet.

## Port order

1. Completed locally: portable root/Makefile/report/test-policy fixes, symlink-safe test assertions, schema 16 migration, and the baseline note. No publication is implied.
2. Repin and bind fixtures-vibes v0.3 Classic UI only, then enforce profile/capability validation. Keep unsupported capabilities absent or explicitly skipped with reasons; never mark a contract implemented by UI alone.
3. Add session/receipt ownership methods and migration/restart/cross-session tests over schema 16 before route work.
4. Port canonical session bootstrap/detail/create/rename/pin/archive/restore and prompt receipt/no-replay APIs, retaining old aliases only where contract-compatible.
5. Port conversation history/search/media, Plan, file-view acknowledgement, tool argument/status envelopes and terminal error handling. Verify focused HTTP then original browser scenarios.
6. Port truthful model/context/compaction controls with owner/cancellation and no-replay tests; mark unsupported ACP fields explicitly unavailable.
7. Add bounded Classic tools/quick actions/metrics/settings without weakening explicit ownership or polluting provider state.
8. Run focused and six-project matrix. Capture CPU/allocation separately where profiling hooks compete, fix measured material outliers, rerun equivalent workloads, and dispose raw artifacts.

## Current user/provenance boundaries

Primary Python checkout changes are already committed/pushed at `7fe5521`; its untracked browser probes remain untracked. The frozen Go commit history retains four unpublished fixture-adoption commits. Existing dirty policy and submodule files in this worktree were preserved. No provider call, frontend fixture edit, Go publication, deployment or worktree cleanup occurred during restoration.
