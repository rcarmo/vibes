# Classic candidate verification — 1 November 2026

The isolated Python candidate fixes verified Plan, file-view, live tool-status, terminal-error and attachment-read failures. Main remains `9b140bb`, with the fixtures-vibes pin `8f76048862febf91c26f84a293a9761e5f3cca68` (v0.3.0). At the time of this candidate record, source lived under `/workspace/tmp/vibes/runs/compliance/20261031/candidate`. The later integrated result and recovered six-project outcome are in [classic-reconciled-20261101.md](classic-reconciled-20261101.md); the candidate snapshot and completed raw captures have been disposed. No publication or deployment occurred.

## Verified changes

- Plan model writes without `expected_revision` read one current revision and make one conditional write. Explicit revisions remain unchanged; failed compare-and-swap writes are never retried. Browser requests still require an explicit revision. A session-scoped `plan.changes` extension notification accompanies persisted changes. Flat and wrapped HTTP snapshots support both Classic response consumers. The first Plan diagnosis overstated a GET shape mismatch: captured responses confirmed that missing model-write revisions caused the browser failures.
- File-view requests use Classic's scoped `extension_ui_request` envelope. Acknowledgements route through `/agent/respond`, require matching `gi:<session>` and boolean browser outcomes, and recheck the live turn owner. Legacy acknowledgement routes remain available.
- Tool titles include bounded arguments. SSE and activity polling convert native epoch-second timestamps into the ISO strings required by the pinned elapsed-time renderer. Native tool state and its start instant are unchanged.
- Pi terminal error messages and exhausted retry results return an explicit error. The worker stores one error interaction and clears previews instead of falling back to draft/tool-success text. Successful retry readback clears transient errors.
- Classic's bare `/api/media/<id>/raw` links require a single durable visible timeline owner matching media metadata. Unpublished, hidden-only and conflicting references cannot infer scope. Explicit foreign selectors fail. Publication proof, ownership and byte retrieval share the database transaction; responses preserve sandbox, nosniff and no-store headers. This alias uses the existing trusted single-user read policy, not selected-chat state, referrers or numeric IDs alone.

## Tests

- Earlier candidate Plan/file tests: 24 passed.
- Event/media focused Python tests: 60 passed before adding the additional retry-recovery case; the final full regression includes it.
- Final full candidate Python regression with the existing pinned optional Copilot SDK: **1,144 passed, 13 skipped**, 75.96 seconds. Initial runs lacked that optional SDK; Make replaces inherited `PYTHONPATH`, so the working invocation supplies `env PYTHONPATH=src:<run-root>/sdk` in `PYTHON`.
- Bun shell/Plan adapter tests: 4 passed, including one CAS attempt after revision capture, explicit-revision preservation and invalid-read rejection. Final shell/Plan and unchanged widget adapters: 5 passed.
- Unchanged Chromium scenarios: Plan `@ux-shared-010` and `012` passed; file-view `@ux-editor-006` and `008` passed; tool arguments/timer `@ux-chat-lifecycle-008` and uploaded-file association `@ux-compose-009` passed; original terminal provider-error `@ux-chat-lifecycle-005` passed (5.7 seconds). The supported-outage scenario verifies failed tool follow-up, exactly one stored agent error, cleared transient previews and absence of a Completed footer after reload.
- An exploratory error probe had incorrect selectors/module setup. It supplies no compliance evidence. A prior fixture-directive-mismatch diagnosis was incorrect and retracted: the original test uses the supported outage control.

## Fixed baseline and invalid lanes

The original six-project run ended with 726 passed, 237 failed (including 18 timeouts), 154 skipped and 473 not run; both runner and report gate exited 1. The profile's runtime version field still says `ec62eb2`; actual fixed source was `9b140bb`. The report's scenario aggregation cannot establish six-project acceptance.

While that runner was active, the assistant added an ESM `package.json` for an isolated diagnostic at the parent of the live runner configuration. Worker reloads then failed with `exports is not defined in ES module scope`. This violated the fixed-run isolation constraint. The manifest was moved beneath the diagnostic's own directory. All three WebKit lanes are excluded from acceptance, including phone's partial observations. Recovery runs repeat complete WebKit lanes against unchanged main and unchanged profile, with zero retries:

- tablet/desktop: `/workspace/tmp/vibes/runs/compliance/20261031/recovery-webkit`, PID 280883;
- phone: `/workspace/tmp/vibes/runs/compliance/20261031/recovery-phone`, PID 302729.

The three valid Chromium lanes total **560 passed, 120 failed (14 timeouts), 115 skipped** across 795 outcomes. Failure ranking includes theme/tint 24, Plan 12, PWA manifest 12, widgets 9; chat lifecycle, compose, editor-open-file, messages tool, shared quick actions and shell menu each have six. Full lane/spec/tag classification is retained in `classic-matrix-classification-20261101.json`. Candidate successes do not change those fixed-baseline outcomes.

## Profiling

Candidate browser runs captured Yappi CPU and Memray allocation histories plus Node CPU/sampled heap profiles. Yappi records Python CPU totals from 0.352 to 1.306 seconds for the inspected processes; leading cumulative frames are aiohttp/asyncio and middleware. Largest individual Vibes self-CPU functions were middleware and OS metrics parsing, each below 18 ms in these runs. Pi extension execution contributed at most 3 ms of sampled CPU per captured Node process; sampled heaps ranged from 22.96 to 39.46 MB, with no direct extension-frame sampled allocation.

Memray total allocation/peak pairs include Plan 617.46 MB/36.23 MB; passing timer/media 510.80 MB/35.30 MB; passing provider-error 360.51 MB/33.74 MB. Counts are 4,799,405, 4,105,402 and 2,924,416 respectively. The 120-second failed exploratory event workload allocated 2.342 GB over 22,206,656 allocations with a 34.32 MB peak. These workloads differ, so the totals do not measure an optimisation. Allocation statistics attribute most bytes to `<unknown>` frames; import bytecode/data loading and default certificate loading lead resolved locations. A high-watermark stack sample resolves import frames; a full allocation-stream Python aggregation exceeded its 90-second diagnostic limit and was stopped. Native Memray statistics completed. The original main matrix has no retained full-run CPU/allocation captures, so its profiling requirement is incomplete. Recovery runs capture both.

No measured material candidate-owned CPU hotspot was found in the bounded browser runs. Startup, interpreter allocations and unresolved native/frame attribution limit conclusions. Whole-matrix profile review, equivalent-workload optimisation and resource acceptance remain open. Finished candidate raw profiles, traces, database fixtures and disposable logs are removed after current analysis; active recovery captures remain in use.

## Next verification

The three WebKit recovery lanes finished and the six-project report still fails. Verified backend changes were integrated after the fixed runs exited; main regression and seven original Chromium scenarios pass. Whole-matrix profiling remains incomplete due the diagnosed profiler callback conflict and corrupt snapshots; use separate reliable CPU/allocation passes for the outstanding long workload. Broader backend/browser failures and external-writer CAS remain open. `tests/test_config.py`, `inspect_ui2.mjs`, `mobile_bq.mjs`, `shot.mjs`, Go and shared UI/spec sources were preserved. No external provider calls, fixture skips/assertion changes, agent contact, publication or deployment occurred.
