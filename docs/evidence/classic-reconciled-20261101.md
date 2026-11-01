# Fixed-revision Classic matrix — 1 November 2026

The reconciled six-project matrix fails compliance: **1,109 passed, 241 failed (28 timeouts), 240 skipped, zero flaky, zero unrun** across 1,590 outcomes. The report gate exits 1. Runtime source is `9b140bb`; fixtures-vibes remains `8f76048862febf91c26f84a293a9761e5f3cca68` (v0.3.0), with unchanged profile, capability and skip assertions. The profile's version label is still `ec62eb2` and is stale metadata.

| Project | Passed | Failed, including timeouts | Skipped |
|---|---:|---:|---:|
| Chromium phone | 185 | 42 | 38 |
| Chromium tablet | 187 | 39 | 39 |
| Chromium desktop | 188 | 39 | 38 |
| WebKit phone recovery | 180 | 43 | 42 |
| WebKit tablet recovery | 184 | 39 | 42 |
| WebKit desktop recovery | 185 | 39 | 41 |

The original run's Chromium lanes remain valid. All original WebKit lanes were invalidated by the assistant adding an ESM manifest at the live configuration's parent; that manifest was removed. Full replacement WebKit lanes ran on unchanged main, fixture sources and profile, with zero retries. Both replacement jobs exited 1 normally; no worker/module errors remain. The merged result selects each project exactly once and does not reuse invalid original WebKit outcomes. The original invalid result remains a diagnostic record in `classic-matrix-classification-20261101.json`.

Scenario aggregation: 310 scenarios, 163 passed, 26 failed, 35 skipped, 15 listed failing, 71 without suite tests. Aggregated passes do not override project failures. `classic-reconciled-classification-20261101.json` retains bounded per-spec/tag/project failure points; unchanged shared fixture assertions remain the acceptance gate.

## Profiling and measured limitation

Exited recovery runtimes yielded 122 readable CPU/allocation pairs: 78 tablet/desktop and 44 phone. Python CPU totals are 194.458 and 116.758 seconds; recorded allocation totals are 122.587 and 62.461 GB across 972,553,803 and 520,313,878 allocations. Maximum peaks were 81.138 and 79.550 MB. These aggregate totals span different tests and startup repetitions, not equivalent before/after workloads.

Largest CPU runs spend most time in aiohttp/logging, with individual Vibes self-CPU frames below about 0.11 seconds. Two longest cases repeatedly inspect idle model state/catalogues (198–221 requests), preserving native freshness/owner checks. The largest recorded allocation churn has unresolved `<unknown>` attribution caused in part by Yappi/Memray profiling callback competition. Two CPU snapshots were empty/corrupt and excluded. Reliable allocation-only inspection of the original timer/media pair resolves dependency import, socket/pipe receive, SQLite and certificate-loading work. That pair exposes no material application-owned repeated allocation hotspot.

Node analysis covers 779 CPU and 747 sampled-heap captures. Vibes extension sampled CPU totals were 189.814 ms tablet/desktop and 84.601 ms phone; maximum per process 10.385 and 3.287 ms. Sampled heap ranges were 16.37–43.15 MB and 16.87–41.73 MB; extension-frame samples were at most about 0.525 MB. Sampled heaps do not count complete allocation histories.

A controlled 250-request diagnostic measured CPU-snapshot serialization overhead: removing one-second periodic saves reduced process CPU 37.16%, allocation bytes 14.49%, allocation count 54.44% and peak captured memory 90.54%. See `classic-profile-harness-20261101.md`. Follow-up browser captures exposed the 500 ms fixture shutdown deadline and profiling callback competition. Separate equivalent CPU and allocation passes are required; **whole-matrix pre-release profiling is incomplete**. No speculative cache change or profiler limitation is accepted as application optimisation. Concise aggregate/top-outlier measurements are retained; raw profiles, runtime databases, traces and logs are deleted after current analysis.

## Verified backend increment

The candidate corrects Plan model-revision capture (one CAS, no retry), scoped browser file acknowledgements, live tool arguments/ISO start times, terminal Pi errors/retry recovery and published attachment reads. After all fixed-revision runners and capture-analysis jobs exited, its verified source/tests were integrated into main's working tree. The integrated regression passed **1,144 Python tests, 13 existing skips** in 61.97 seconds; five Bun bridge tests passed; all seven original Chromium scenarios passed in 35.4 seconds. User `tests/test_config.py` and three untracked probes were verified unchanged. No commit/publication/deployment is implied. Those successes do not revise the fixed-baseline result. Broader theme/tint, PWA, widgets, search/quick-actions, terminal and other matrix failures remain open. No provider calls, shared UI/spec edits, publication, deployment or Go work occurred.
