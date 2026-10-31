# v0.3 streaming compliance increment — 2026-10-31

Work runs on Python `main`, starting from published `656e7fb`, with fixture tag
v0.3.0 (`8f76048`), Pi CLI 1.2.0, Bun 1.4.2 and Playwright 1.64.1. The runtime
and Pi use isolated workspace/database/config roots and a local deterministic
fixture model. Child processes inherit no external model credentials. Shared
UI/spec source and the Go worktree are unchanged.

## Measured failures and fixes

Chromium desktop `@ux-chat-lifecycle-001` passed through actual Pi/model dispatch
and reload. Initial `002`, `006` and `007` all failed: the old panel-expansion
handshake suppressed Classic deltas, and terminal replies lacked the execution
occurrence that the Classic client uses to fence completion. Session-owned
Classic subscriptions now enable deltas; replies persist their turn ID and the
SSE projector derives it from the stored response. Status persists before its
notification; thinking displays the required Writing response label.

The same three scenarios then passed (10.5 s, repeated 9.0 s). Tool scenarios
`@ux-chat-lifecycle-003` and `@ux-original-027` initially failed: Pi callbacks
omitted native tool IDs/output, the Python bash bridge buffered until exit,
and activity used `tool_call.status` where Classic consumes `tool.state`.
Callbacks now retain native IDs and bounded output, shell reading updates one
bounded latest snapshot under the captured active owner, and SSE/polling map
these fields to the current Classic shape. Both scenarios passed (15.3 s),
including output during execution and waiting-for-model/settled reload phases.

Queue scenarios `@ux-shared-016` and `017` pass. Reconnect/Stop scenario
`@ux-original-023` initially failed because an explicit abort left follow-ups
pending. Explicit Stop now permits the captured queue to drain; timeout keeps it
pending. The scenario then passed (9.1 s), including other-session isolation,
draft preservation, queued dispatch and newer-turn protection. Queue captures
show 1.425 s sampled CPU / 17,098,331 allocations / 40,361,636 B peak; the
single reconnect follow-up capture shows 0.870 s / 6,925,959 / 33,676,468 B.
These workloads differ, so the figures are not a performance comparison.
Runtime cumulative CPU is concentrated in HTTP/event-loop handling; no separate
material application hotspot was established by these short captures.

Final full Python regression: 1,130 passed, 13 skipped in 52.78 s. A combined
focused gate passed 171 tests; 63 narrower tests and two Bun shell-bridge tests pass. New regressions
cover stored terminal identity, session-owned preview subscriptions, tool shape
and real shell output before exit. Existing ownership/disconnect/reaping tests
continue to pass. Ruff passes on changed modules/new tests.

## CPU and allocation analysis

Python runtime captures used Yappi CPU time and Memray with Python allocator
tracing; Pi child processes used Node CPU/heap sampling. The runner kills process
groups 500 ms after SIGTERM; the first idle workload produced allocation and
Node captures but no final Python CPU file. Periodic CPU export supplied nonempty
subsequent captures. The snapshots stop shortly before termination, so shutdown
CPU coverage is incomplete. Node heap profiles are sampled allocations, not
complete histories; browser CPU/heap was not captured by this wrapper.

The export thread was a measured instrumentation outlier: exporting pstats every
200 ms repeatedly constructed and sorted function statistics. Reduced export to
1 s and reran the same three passing streaming scenarios (one worker/runtime,
Chromium desktop, zero retries). Observed before -> after:

| Metric | Before | After | Change |
|---|---:|---:|---:|
| Python sampled CPU | 1.9218 s | 1.0577 s | -45.0% |
| Python allocation count | 21,318,599 | 7,624,133 | -64.2% |
| Python allocated bytes | 1,158,895,603 | 512,029,883 | -55.8% |
| Peak tracked memory | 41,887,929 B | 34,803,342 B | -16.9% |
| Three-scenario elapsed | 10.5 s | 9.0 s | -14.3% |

This is an instrumentation improvement, not an application speedup. Small adapter
changes between runs also added tool metadata; they were not exercised by these
text-only scenarios. One comparison per setting, timing noise, allocator/profiler
overhead and incomplete shutdown coverage limit inference. Remaining Python
CPU centres on event-loop execution; attribution was inspected, without evidence
of a safely removable material application hotspot in this bounded workload.
Node samples were dominated by idle time; leading allocations were module
compilation and text decoding. No native/provider correctness claim follows.

Captures and stopped runtime roots were deleted immediately after this analysis;
only these conclusions and measurements are retained. Profiling helpers/tool
install remain temporary only while subsequent compliance work needs them.

## Remaining work

This is five streaming/tool scenarios plus the idle scenario on Chromium desktop,
not full six-project compliance. Queue/steer/stop, model/compaction, all other
scenarios, current skip staleness, high-rate/performance and external-writer CAS
acceptance remain open. No deployment or external provider call occurred.
