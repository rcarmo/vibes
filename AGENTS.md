<!-- RUI-PROFILE-LIFECYCLE-20261005 -->
## Current profiling and cleanup rule — supersedes older text below

Rui's explicit rule: **profile and tune during pre-release tests; remove profiling data immediately after analysis/use.** Ordinary development tests do not require profiling on every run. Targeted diagnostic profiling is optional when useful and follows the same disposal rule.

- During pre-release verification, capture CPU and heap/allocation behaviour, analyse hotspots and tune avoidable allocations/repeated work. Compare equivalent workloads without weakening correctness/security/numerical contracts. For Go, inspect CPU, alloc_space and alloc_objects; coverage alone is not profiling.
- **Act on measured outliers before declaring profiling complete.** Rank material CPU, allocation, memory, latency and repeated-work outliers; investigate their cause and implement safe fixes, then remeasure equivalent workloads and verify correctness. Recording a hotspot and deleting captures is not completion. Judge optimizations by their measured overall benefit, not a zero-regression rule for every metric. Minor, quantified regressions in secondary performance/resource metrics are acceptable when justified by a larger verified improvement or a concrete incremental path to it. Compare equivalent workloads, account for measurement noise, document absolute and relative changes, downstream impact and the next validation step; do not assume speculative future gains. Preserve correctness, cancellation, security, isolation and numerical contracts. Revert changes with no demonstrated benefit or unacceptable net regressions; do not automatically reject a useful increment merely because another metric moves slightly backwards. Prioritise completing the release unless measurements show a major performance issue; do not expand optimisation indefinitely. Minor residual issues and justified secondary regressions may be documented as non-blocking follow-ups under Rui’s release direction. If a major outlier cannot safely be fixed within scope, record its measurements, cause or uncertainty, attempted fixes, concrete blocker and an owned follow-up; explicitly disclose it as unresolved and obtain Rui’s acceptance before treating pre-release profiling as complete. Do not silently defer it because an API contract or harness is involved; investigate contract-preserving options first. Dispose of captures only after the current analysis/comparison is finished; retain concise before/after conclusions, not raw archives.
- Keep captures and matching artifacts only while the current analysis needs them. Once used, immediately delete raw profiles, traces, matching test binaries, temporary fixtures and disposable logs, including failed/probe artifacts after diagnosis. Retain only concise conclusions and important measurements/limitations. Do not keep indefinite raw archives or copy them into exports/reports/evidence to evade cleanup.
- Remove all completed disposable cache/build/test/run data promptly. Never delete files still in use: finish or safely pause the owning job and clean at a safe boundary. Preserve source, installed toolchains, durable datasets/checkpoints and intentional release assets. Minimise disk usage; no random exports or redundant snapshots.
- This rule overrides **every conflicting older paragraph in this file and linked local guidance**, including “profile every test”, “unprofiled tests prohibited”, “retain all raw evidence”, “never delete profiles” and cleanup exclusions based only on an evidence/profiles directory name. Update helper/CI cleanup behaviour accordingly; do not weaken pre-release analysis.
- Existing no-agent-contact and execution-pause rules remain unchanged. This policy grants no unsolicited coordination or automatic job restart.
<!-- /RUI-PROFILE-LIFECYCLE-20261005 -->



# AGENTS.md

Guidance for coding agents working in this repository.

## Go operating spec (28 November 2026)

Follow [Vibes: Go host for ACP agents](docs/vibes-acp-core-plan.md). The first
usable job is the tablet checklist, skill import and service search across
Codex, Claude and Copilot. Use the spec's G0a through G3 gates in the plan
sidebar. Python `main` at `7fe5521` is the feature comparison and stays usable;
do not reset the restored `go` branch, merge the Python tree wholesale or write
to the Python database.

MAI Code 2 must load the workspace skill `algorithm-engineering` from
`/workspace/.pi/skills/algorithm-engineering/SKILL.md` for implementation:
record the editable scope, independent correctness checks, expected outcome
and stop condition for each slice. The skill's experiment campaign requires
explicit scope and enforceable limits; installing it does not start one. Keep
Vibes' scratch and post-analysis disposal rules. MAI must also discover and
use the new code-navigation MCP server on this worktree before implementation,
checking symbol/caller results against source.
If the server or its index is unavailable, report the blocker. Keep it separate
from the product's `vibes mcp --stdio` interface. Preserve existing uncommitted
work and the no-agent-contact, execution-pause and profiling rules. Real
provider/login or custom-endpoint trials require a separately approved window.

## Project-owned scratch and safe cleanup

Canonical project: `vibes`. `scripts/project-tmp.sh` resolves once before child
temp variables change. A usable absolute `PROJECT_TMP_BASE` selects
`<base>/vibes`; compatible `PROJECT_TMP_ROOT` must be absolute and end in `vibes`.
Both overrides must agree; invalid overrides fail. Local prefers writable
`/workspace/tmp/vibes`, then `/tmp/vibes`. CI selects `${RUNNER_TEMP}`, then the
original `${TMPDIR}`, then platform `/tmp`, appending `vibes` even if workspace
exists. `PROJECT_ORIGINAL_TMPDIR` propagates the inherited value to children.

Layout: `cache/<tool>` for Go build/modules/GOPATH, Bun/npm, XDG and Playwright;
`build/go` for binaries; `runs/go/<VIBES_RUN_ID>/tmp`, `tests` and `reports` for
owned test scratch. Make exports `TMPDIR`, `TMP`, `TEMP`, `GOCACHE`, `GOMODCACHE`,
`GOPATH`, `XDG_CACHE_HOME`, `BUN_INSTALL_CACHE_DIR`, `npm_config_cache`,
`PLAYWRIGHT_BROWSERS_PATH`, `VIBES_TEST_ROOT` and `VIBES_TEST_REPORT_ROOT`.
Use distinct stable VIBES_RUN_ID values for concurrent work. Direct commands
resolve the same helper before setting child paths. CI needs no external helper.
Test-owned t.TempDir roots inherit the isolated run directory.

`clean` removes this binary/coverage output and calls ordinary Go clean; it does
not delete the shared root, other runs, source, active files or durable assets.
After current analysis, remove completed profiles, matching binaries, traces,
runtime fixtures and disposable logs immediately; retain concise measurements
and limitations only. Old profile/evidence names grant no cleanup exemption.

## Project shape

Vibes is a Go backend with an embedded Bun-built frontend:

- Backend: `cmd/`, `internal/`
- Frontend source: `static/js/`, `static/css/`
- Generated frontend bundle: `static/dist/`
- Frontend build script: `build.js`
- E2E/UX tests: `references/fixtures-vibes/suite/` (vendored; Chromium-only matrix)

Always treat `static/dist/*` as generated output. Change source files first, then rebuild through the Makefile:

```bash
make frontend
```

## Use the Makefile

Use `make` targets for normal development, validation, builds and serving. Do not run ad-hoc `go`, `bun`, or `node` commands when an equivalent Makefile target exists.

Common targets:

```bash
make frontend      # typecheck converted TS modules + rebuild static/dist/
make lint-frontend # run frontend ESLint
make typecheck-frontend # type-check converted TypeScript frontend modules
make build         # frontend + Go binary
make build-go      # Go binary only, assumes static/dist exists
make test          # Go tests
make lint          # Go vet
make check         # lint + test + coverage
make serve         # build and run
make dev           # run from source for local development
make ux            # Vendored fixtures-vibes Chromium UX matrix
```

If a workflow needs a raw command that is not represented in `Makefile`, prefer adding or updating a Makefile target first. Use raw `go`, `bun`, or `node` commands only for one-off diagnostics, dependency maintenance, or when explicitly requested, and mention why in your notes.

## Frontend development principles

The frontend should move steadily away from large monolithic files and toward small, typed, capability-oriented modules.

### Modularity

Prefer small files with clear responsibilities over expanding existing large modules.

Recommended structure as the frontend grows:

```text
static/js/
  app.js                 # app wiring only; avoid adding feature logic here
  api/                   # API clients grouped by backend area
  components/            # reusable Preact components
  components/compose/    # compose box subcomponents
  components/timeline/   # timeline subcomponents
  features/              # feature-level modules, e.g. backends, workspace, settings
  hooks/                 # reusable Preact hooks
  lib/                   # pure utilities with no DOM assumptions
  types/                 # shared TS types once TypeScript is introduced
  ui/                    # low-level UI helpers
```

Avoid adding more unrelated logic to:

- `static/js/app.js`
- `static/js/components/compose-box.js`
- `static/js/components/timeline.js`

When modifying those files, prefer extracting cohesive pieces into nearby subfolders.

### CSS organization

`static/css/styles.css` should not keep growing indefinitely. New styles should be grouped by component or feature and progressively split into imports once the build pipeline supports it.

Recommended future structure:

```text
static/css/
  styles.css             # imports/tokens/base shell
  tokens.css             # variables, colour/theme tokens
  base.css               # reset/body/global typography
  layout.css             # app shell/layout primitives
  components/
    compose.css
    timeline.css
    status.css
    settings.css
    workspace.css
  features/
    backends.css
    editor.css
```

CSS component split-outs are wired into `build.js`; prefer adding component-specific rules under `static/css/components/` and updating the `cssSources` list when creating new CSS files. Keep `styles.css` for tokens, base rules, layout primitives and legacy rules pending extraction.

### Progressive TypeScript conversion

Start converting frontend code to TypeScript incrementally rather than as a flag day.

Preferred order:

1. Pure utilities in `static/js/lib/` → `.ts`
2. API clients and payload shapes → `.ts`
3. Backend/provider capability types → `.ts`
4. Small presentational components → `.tsx` or `.ts` depending on the chosen JSX/htm setup
5. Larger stateful components last

Do not convert a large component and mix unrelated refactors in the same change. Keep conversion PRs/commits small and reviewable.

When TypeScript is introduced:

- add a `tsconfig.json`
- enable `checkJs` only if useful during transition
- keep `strict` on for new `.ts` files where practical
- type API responses at module boundaries
- prefer discriminated unions for SSE/backend events
- avoid `any`; use `unknown` and narrow
- keep generated bundle output in `static/dist/`

### API and event typing

Backend/provider work should expose stable JSON shapes and corresponding frontend types.

In particular, keep these typed once TypeScript is available:

- provider descriptors
- provider capabilities
- timeline interactions
- backend provenance metadata
- SSE events
- slash command responses
- queue/follow-up items
- workspace file responses

Capability-driven UI should be represented as data, not scattered boolean guesses.

### Preact component practices

- Keep components focused and shallow.
- Extract derived state into pure helpers.
- Extract repeated effects into hooks.
- Avoid inline logic in large template blocks when it can be named.
- Prefer explicit props over implicit global state.
- Keep DOM-specific code out of pure modules.
- For event handlers, avoid capturing huge dependency sets where a small helper will do.

### Backend capability UI

The UI should hide unsupported backend controls rather than showing broken/disabled controls everywhere.

For provider-specific features:

- read capabilities from the backend descriptor
- show supported controls only
- keep common controls visually consistent
- avoid hard-coding assumptions like “Pi supports this” in components unless the capability map also says so

### Bundling

`build.js` is intentionally simple today and should normally be invoked via `make frontend`. As TypeScript and CSS modules are introduced, update the build in small steps:

- support `.ts` entry/imports first
- then support CSS splitting/imports
- keep sourcemaps enabled
- preserve embedded output paths under `static/dist/`
- keep frontend lint/build/typecheck exposed through Makefile targets rather than relying on direct `bun` invocations

## Testing expectations

For frontend changes, run the relevant Makefile target(s), at minimum:

```bash
make frontend
```

For frontend linting/typechecking, use `make lint-frontend` and `make typecheck-frontend`.

For backend/API changes, use Makefile targets:

```bash
make test
make build-go
```

For broad validation, prefer:

```bash
make check
make build
```

For changes affecting user flows, update or add Playwright tests under `references/fixtures-vibes/suite/specs/`; keep shared specs and assertions unchanged. The local `ux` target runs Chromium phone/tablet/desktop.

## Repository hygiene

- Use Rui's GitHub identity (`rcarmo`) for all new commits, as both author and committer: `Rui Carmo <392683+rcarmo@users.noreply.github.com>`. Set `user.name` and `user.email` in both local and global Git config before committing; do not use Gmail.
- Do not edit `static/dist/*` directly.
- Do not mix generated bundle diffs with unrelated source changes unless a rebuild is required.
- Keep commits focused: dependency updates, backend API changes, frontend refactors and generated rebuilds should be easy to review.
- Avoid formatting-only churn in unrelated Go files.
- Preserve existing behavior while extracting modules; refactor first, then change behavior in a separate step when possible.
