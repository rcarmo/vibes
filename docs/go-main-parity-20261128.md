# Go/main parity — 28 November 2026

Historical comparison with Python `main`. For current scope, delivery order and acceptance checks, use the [Go ACP host operating spec](vibes-acp-core-plan.md).

The restored local `go` branch includes the preserved four fixture-adoption commits and local refresh commit `b9a20f1`; the working tree now also contains the dependency/fixture-unification increment. It tracks `origin/go` at `52888f5`. Published Python `main` is `7fe5521`. The restored baseline passes all existing package tests, `go vet`, and `build-go`. The first schema parity port is implemented and tested at version 16. Fixture, API, runtime and frontend parity are still incomplete.

## Baseline verification

- Restored `go` branch: detached worktree at the preserved `f386986` tip, tracking `origin/go`, with existing `AGENTS.md` and fixture-submodule edits preserved.
- Existing Go tests passed across `cmd/vibes`, `internal/agent`, ACP, Pi, app, config, DB, extensions, MCP adapter, routes and SSE. `cmd/acp-test` has no tests.
- `go vet ./cmd/... ./internal/...` passed. `build-go` produced the Go binary under `/workspace/tmp/vibes/build/go/vibes`.
- One ACP filesystem test compared a symlink-alias path with the resolved root. It now compares against `filepath.EvalSymlinks(root)` and no longer rejects the host `/workspace` alias.
- Ordinary tests used project-owned `TMPDIR` and Go module/build caches under `/workspace/tmp/vibes`. Fixed E2E/profile/report outputs move under `runs/go/<VIBES_RUN_ID>`; the reusable resolver has local and CI fallbacks and rejects conflicting/relative overrides.

## Structural gaps

Go and Python are different runtimes. A wholesale source merge is unsafe. Port each contract with independent Go tests, preserving stable current APIs and data while requiring explicit proof that Python equivalence holds.

1. **Fixture release:** Go now vendors fixtures-vibes v0.3.0 at `8f76048862febf91c26f84a293a9761e5f3cca68`. Its runtime profile remains truthful: 20 older capabilities and no extra tools/commands. Missing current tags include quick actions, messages tool, read-aloud, inline SVG, session picker/manage, system meters and skills. The old `@cap-plan-sidebar` skip reason no longer applies to the v0.3 capability catalogue and is recorded as `not-implemented` with the existing Classic compliance issue. Do not advertise a tag before it has backend and browser evidence.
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
2. Done in the current working increment: vendor fixtures-vibes v0.3.0 and use one Chromium-only suite for Go UX. `suite/playwright.config.full.ts` retains the upstream six-project matrix for later explicit runs. Profile and skip schemas pass after updating the obsolete Plan reason. A focused original scenario passes on Chromium phone/tablet/desktop; full compliance is not claimed.
3. Add session/receipt ownership methods and migration/restart/cross-session tests over schema 16 before route work.
4. Port canonical session bootstrap/detail/create/rename/pin/archive/restore and prompt receipt/no-replay APIs, retaining old aliases only where contract-compatible.
5. Port conversation history/search/media, Plan, file-view acknowledgement, tool argument/status envelopes and terminal error handling. Verify focused HTTP then original browser scenarios.
6. Port truthful model/context/compaction controls with owner/cancellation and no-replay tests; mark unsupported ACP fields explicitly unavailable.
7. Add bounded Classic tools/quick actions/metrics/settings without weakening explicit ownership or polluting provider state.
8. Run focused and six-project matrix. Capture CPU/allocation separately where profiling hooks compete, fix measured material outliers, rerun equivalent workloads, and dispose raw artifacts.

## Current user/provenance boundaries

Primary Python checkout changes are already committed/pushed at `7fe5521`; its untracked browser probes remain untracked. The frozen Go commit history retains four unpublished fixture-adoption commits. Existing dirty policy and submodule files in this worktree were preserved. No provider call, frontend fixture edit, Go publication, deployment or worktree cleanup occurred during restoration.

## Fixture vendoring provenance

Go no longer depends on `references/fixtures-vibes` being a live submodule. The v0.3.0 tree at `8f76048862febf91c26f84a293a9761e5f3cca68` is vendored as tracked repository content. Before conversion, the old rc16 submodule's uncommitted `AGENTS.md` carried the same pre-release profiling/outlier/cleanup policy now maintained in this worktree's `AGENTS.md`; preserving that delta independently inside the old submodule would keep an external mutable guidance source, so it was removed after review. Generated `node_modules`, `.git`, test results and caches are intentionally not vendored.

The shared suite's complete tracked sources remain available, but the Go repository wrapper selects Chromium phone/tablet/desktop only. `suite/playwright.config.full.ts` retains the upstream six-project definition for later broad verification without editing shared specs.

## Refresh and unified UX verification

- Go refresh applied and tidied direct modules: `chi` 5.3.0 to 5.5.0, `env` 11.4.1 to 11.4.2, `modernc.org/sqlite` 1.52.0 to 1.63.0, and current indirect graph updates required by the package manager. ACP remained at the latest resolved revision.
- Bun refresh applied: Playwright 1.65.1, ESLint 10.16.0, globals 17.14.0, `@types/bun` 1.4.5, KaTeX 0.19.1 and Marked 18.3.0. `@eslint/js` is declared explicitly. TypeScript 6.0.3 is intentionally retained because the vendored Preact/HTM typing setup fails under TypeScript 7; this is a documented compatibility exception, not an incomplete install.
- All Go package tests, `go vet`, `build-go`, ESLint, TypeScript, 33 frontend unit tests and frontend build pass after the refresh. The pinned schema-16 migration tests and symlink-safe test roots remain green.
- The fixture executable now resolves `VIBES_GO_BINARY`, first-run UI is suppressed only when `VIBES_SKIP_FIRST_RUN` is set by the fixture profile, Pi command arguments are separated from the executable before spawning, and the composer exposes the canonical send-button selector. Profile and skip JSON validate against the v0.3 schemas.
- Focused original `@ux-theme-001` passed on Chromium phone, tablet and desktop in 9.5 seconds. It exercises a real Go process, fixture Pi process and original shared assertions. The first two probes exposed onboarding blocking and then a missing send-button selector; raw probe artifacts are disposable after this diagnosis. The full Chromium 795-test gate has not run and compliance remains open.

## G0b first durable ACP slice

- `agent.ThreadManager` owns Copilot/Codex process generations by thread; Pi keeps its global legacy path. A reservation closes duplicate admission, a lease keeps the provider busy for one turn, and independent threads initialize concurrently. Tests cover matching-generation reuse, replacement, stale reservations, busy rejection, bounded initialization, owned status snapshots and shutdown.
- ACP initialization requires a real `session/new` result and a nonempty session ID. Prompt requests require that ID and are cancellable without waiting for process exit. The receive loop keeps processing JSON-RPC; client-service handlers run within a bounded 16-handler pool with serialized protocol writes.
- Message submission has a client request ID and SHA-256 content fingerprint. Same-ID/same-content recovery returns the prior accepted result; conflicting reuse returns 409; busy same-thread turns return 409. Admission persists the user interaction, pending receipt and active turn atomically. Success confirms the receipt and removes the active turn; rejection/cancellation/process recovery use terminal or uncertain state without replay. A host restart marks pending receipts uncertain and clears active turns.
- `/agent/status` reports thread provider snapshots with thread ID, backend and generation. Thread-scoped cancellation reaches the owned provider; frontend sends the active status thread ID rather than cancelling only the global descriptor.
- The MCP server now serves JSON-RPC `initialize`, `tools/list` and `tools/call` over stdio. It advertises the three implemented tools: `vibes_probe`, `vibes.adapter_capabilities` and bounded `codemode`. Code Mode embeds Gi's pinned `quickjs-wasi` 3.6.2 and Pi 1.3.0 prelude under wazero, instantiates a fresh VM for each execution, and exposes only implemented Vibes tools. Tests cover script return/output, scoped `vibes_probe` composition, malformed and unknown calls, strict source options, no Node/network/timer globals, 64 MiB memory, five-minute and per-run deadlines, 100 tool calls, output truncation and caller cancellation. A direct CLI smoke must return the expected nonce before this slice is closed; live launcher/MCP acceptance remains a separate gate.
- Go schema 17 extends the Python schema-16 baseline with ordered `turn_events`. ACP streaming records carry session, turn, thread, backend and generation scope; the app commits each event before broadcasting it, and SSE replay uses durable IDs with per-session cursors. This is a Go recovery extension, not a claim that Python main has the same table.
- The deterministic G0b subprocess coverage now sends interleaved text and prompt-result responses, late post-result deltas, cancellation, overlapping turns and abrupt child exit. A fake ACP agent receives Vibes from `session/new`, starts its stdio process as an MCP client, initializes/lists/calls Code Mode, and returns the scoped nonce and session label through the ACP draft path. Completed/cancelled turns reject late updates and stale permissions, retired thread generations cannot forward buffered events, and each newly-created isolated ACP provider receives the host permission/audit mediator. Abrupt exits unblock pending prompts and report a stopped provider instead of waiting for context expiry.
- Gortex is now available with 182 tools and indexes the Go checkout. Its call graph confirms route -> receipt -> ThreadManager -> ACP PromptRequest dependencies and identifies the correct test targets. Graph review reports no rule violations; its CRITICAL blast-radius grade records insufficient coverage at a few dispatch roots, but all directly changed symbols here have targeted Go tests. This is not a substitute for live launcher/MCP acceptance.
