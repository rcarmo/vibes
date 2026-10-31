# v0.3 model and steering compliance increment — 2026-10-31

Work continues on main after `9eb9f8b`, with fixtures-vibes v0.3.0 (`8f76048`),
Pi 1.2.0 and Playwright 1.64.1. All browser/model workloads use the isolated
local deterministic fixture server without external provider credentials.

## Fixes and verified scenarios

Five of six initial queue-control cases passed: durable reorder/remove and all
three rejected-action recovery cases. `@ux-original-019` steering lost the first
reply because one Pi run can contain multiple completed assistant turns. The
adapter now preserves each completed `stop`/`length` response, omits tool-use,
error, aborted and pending messages, and stores prior replies separately under
the original captured session/turn. The same steering scenario passed (4.8 s).

Fresh chats had no model picker because they had no running per-chat Pi process.
Idle model inspection now starts/selects an actual native conversation under its
request lock without sending a model prompt. An explicit inspection flag prevents
a normal prompt from being stranded in a queue behind a short control read;
other busy ownership checks retain their previous semantics. Model commands use
the same offered catalogue and native setter/readback as canonical model controls.
Unknown model errors identify the requested model and do not mutate state.
The profile now declares `/model fixture/{model}` as `commands.selectModel`.

Pointer and keyboard `@ux-shared-020` pass (3.8 s each), including per-session
isolation, draft preservation, reload and actual fixture-model request selection.
`@ux-compaction-008` model command passes (4.1 s). This scenario does not establish
manual compaction support; the other compaction scenarios remain open.

Full regression before the final terminal-stop-reason tightening and redundant
binding-write removal: 1,132 passed, 13 skipped in 53.27 s. The final focused
model/steer/agent/Pi gate passed 140 tests in 1.96 s; an earlier combined gate
passed 165. New tests cover separate terminal messages and cancellation cleanup
of the inspection flag/lock. Changed modules/new tests pass Ruff.

## Profiling and limitations

Yappi CPU/Memray allocator captures and Node CPU/heap profiles were inspected
through the same disposable harness described in the streaming increment.
Queue-control combined workload: 2.205 s sampled Python CPU, 21,354,532
allocations, 45,398,641 B peak. Passing single steering workload: 0.263 s,
4,417,048 allocations, 31,167,015 B peak. These are different workloads and are
not a performance comparison. Model runs include failed waits and separate
workers; no speedup is claimed from their differing totals. Leading runtime
cumulative CPU remains HTTP middleware/event-loop work. Largest attributed
allocations are imports/bytecode, attrs construction and asyncio pipe reads.
No independent material application outlier was established in these short
workloads beyond the already corrected instrumentation export overhead.

Captures from failed, diagnostic and passing runs, stopped runtime roots and
logs were deleted after this analysis. The profiler/tool install remains temporary
only while the next compliance workload uses it. A read-only review timed out;
that result supplies no independent review evidence.

Full six-project compliance, manual Pi/ACP compaction, remaining routes/native
controls, browser CPU/heap, shutdown coverage and external-writer CAS acceptance
remain unfinished. Shared UI/spec sources, fixture pin, Go worktree and user
local edits are unchanged. No deployment or external provider calls occurred.
