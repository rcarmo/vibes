# Native Pi compaction compliance increment — 2026-10-31

Python main after `10e230d`, fixtures v0.3.0 (`8f76048`), Pi 1.2.0, and
Playwright 1.64.1. Workloads use isolated workspace/database/Pi configuration and
the local fixture model, without external provider credentials.

Pi compaction now uses the documented native `compact` command, manual
`compaction_end`, matched command response and matched abort acknowledgement.
A durable token records admission before dispatch. The native stream remains
reserved through compaction and any captured abort readback. Duplicate tokens
return the existing operation; restart marks unfinished operations uncertain.
Uncertain operations block new prompts/transcript mutations. Offers expire in
30 seconds, include native identity and conversation version, and reject active
turns. Capability reads distinguish idle inspection from execution; admission
waits for inspection before taking the database lock.

Confirmed completion/cancellation posts an outcome notice. Native post-compaction
`estimatedTokensAfter` is shown as an estimate only for the same native session
file and latest completed operation when provider counts are unknown. Unknown
counts stay unknown. Model window metadata uses the current Classic spelling.
A completed compaction cannot mask subsequent normal activity.

Eight Chromium desktop scenarios passed together, zero retries (19.7 seconds):
compaction001/002/003/004/006/007/008 and context003. They cover active meter,
completion refresh, Stop, estimated usage and model-window compatibility.
Compaction005 suppression exists in Gherkin but has no executable spec in v0.3.0;
suppression is not verified or implemented by this increment.

Lifecycle tests cover native lock ownership, duplicate admission, confirmed
abort settlement, foreign cancellation rejection and restart no-replay.
43 focused tests pass. Final Python regression: 1,136 passed, 13 skipped in
54.22 seconds. Changed code/new tests pass Ruff. Earlier diagnostic probe failures
and UI shape/racing capability issues were investigated before these passing runs.

Yappi/Memray and Pi Node CPU/heap captures were inspected. Passing eight-scenario
run: Python sampled CPU 2.628 seconds, 21,304,234 allocations, peak 51,758,103 B.
Failed/probe workloads differ and do not support an application speedup claim.
Runtime cumulative CPU is concentrated in HTTP middleware/model polling;
leading attributed allocations are import bytecode, attrs construction and
asyncio pipe reads. No independent material removable application hotspot was
established in this bounded workload. Instrumentation tuning and limitations are
recorded in `compliance-streaming-20261031.md`. Full browser resource/shutdown
profiling and whole-suite acceptance remain open.

Raw profiles, failed/passing/probe roots and logs were deleted after analysis.
The temporary harness/tool install remains only for the next active compliance
run. Fixture/shared UI source, Go worktree and user local edits are unchanged.
No deployment, external provider call or full six-project acceptance.
