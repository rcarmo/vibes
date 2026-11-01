# Classic appearance and messages — 1 November 2026

The backend increment passes all **102 targeted browser tests**: the 15 original theme/tint scenarios and both original/shared messages-tool scenarios across Chromium and WebKit phone, tablet and desktop. Each project passed 17 tests, with zero retries, skips, failures or flaky results. Full Python regression passed **1,152 tests with 13 existing skips** in 60.42 seconds; six Bun bridge tests passed.

Base revision is `a980876`. Fixtures-vibes remains pinned to `8f76048862febf91c26f84a293a9761e5f3cca68` (v0.3.0). Shared UI, fixture assertions, profiles and skips were unchanged. These targeted results do not replace the [fixed six-project baseline](classic-reconciled-20261101.md), which failed 241 tests.

## Appearance payload

The pinned browser applies appearance only when the prompt response contains `ui_only: true` and `command.payload`, including a valid `theme`. Successful `/theme` and `/tint` commands now return that payload through the existing durable prompt receipt. Receipt recovery repeats the same result without rerunning the command. `/tint off` includes `theme: default` and `tint: null`, which clears the browser tint. The existing legacy `ui_theme` event remains available.

Named tints are checked against Pillow's CSS colour-name catalogue. Invalid names return `Invalid tint` without a visual payload instead of reporting success for a colour the browser ignores. Hex validation is unchanged. Tests cover preset changes, named/hex tint, clearing, invalid input, reload persistence and round-trip appearance. The first complete Chromium group exposed the missing theme on tint clearing; after correction all 15 scenarios passed.

## Authenticated message reads

The Pi `messages` bridge now sends its existing named-session bearer token, propagates cancellation and treats HTTP failures as tool failures. It returns the required bounded `Found N messages` and `[row_id] Author: text` transcript; missing IDs remain in separate structured results.

Omitted `chat_jid` remains capability-bound to the active session. An explicit own-session selector retains that scope. Explicit `gi:<session>` and `*` reads require the existing trusted single-user application policy (`vibes.auth_configured` explicitly false). A deployment with custom authentication, or a route without established policy, rejects cross-chat reads: no verified per-user cross-chat ACL exists. Every request still requires loopback, no Origin, a valid named Pi token and confirmed native session ownership. `workspace_access` in tool arguments is rejected. Tests exercise allowed single-user reads, custom/missing-policy denials, malformed selectors, own-session reads and Origin rejection.

The MCP adapter now emits the same bounded transcript while retaining `structuredContent`, output-schema validation and its trusted construction-time scope. Real stdio tests verify transcript formatting, missing-row reporting and thread isolation. Caller-provided scope escalation remains rejected. Explicit cross-chat selection is implemented only at the Pi HTTP adapter's trusted policy boundary; MCP scope cannot be expanded by tool parameters.

## Verification and cleanup

- Focused Python route/slash/MCP/query tests: 121 passed before the final tint-clear payload correction; full regression includes that correction and all eight new route-policy/appearance cases.
- Final Python regression: 1,152 passed, 13 skipped. Initial full attempts lacked optional SDK dependencies; the successful run installed `github-copilot-sdk==1.0.14` and its dependencies offline from the project cache into owned run scratch. No provider call occurred.
- Bun shell/Plan/messages/widget adapters: six passed, 29 assertions. Message bridge tests check authentication, selector serialisation, cancellation signal, transcript and HTTP-failure reporting.
- Final targeted browser run: 102 passed in 5.6 minutes, one worker, zero retries. Chromium/WebKit × phone/tablet/desktop each passed 17 tests.
- Changed Python modules passed Ruff; Git diff checks passed. User `tests/test_config.py`, `inspect_ui2.mjs`, `mobile_bq.mjs`, `shot.mjs`, Go and the fixture pin were preserved.

This was correctness verification, not completion of whole-app pre-release profiling. Reliable separate CPU/allocation passes for the earlier long-workload outlier, the external-writer CAS decision, native/provider checks and remaining widgets/PWA/quick-actions/search/indexing/browser contracts remain open. No push, deployment or issue closure occurred. Completed runtime databases, screenshots, traces, logs and the disposable optional SDK were removed after analysis; only this concise result remains.
