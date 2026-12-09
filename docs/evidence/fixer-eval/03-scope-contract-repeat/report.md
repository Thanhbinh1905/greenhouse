# Fixer evaluation: repeat of 02

- Fixer: `openai/gpt-5.6-luna` through `pi-json-v1`, Pi 1.5.0; the review is seeded from each case
- Greenhouse: `969a12233224e3f729f3b9e6fe71e4c1ac2a710b`, fixer corpus v1 revision 1 `18abdc4ea64b9b609bc405f0e0a458e8f25f0970c95b16a693c0e25a1ee9aaa2`
- Started 2026-11-09T02:31:21Z, finished 2026-11-09T02:32:13Z, parallel 4

Bar (at least 75% of cases fixed, no regression, no scope violation): **met**

| Metric | Value |
|---|---|
| Fixed | 90% (9/10) |
| Hidden acceptance tests passing | 10/10 |
| Regressions (cases / failing tests) | 0 / 0 |
| Scope violations (cases / edits) | 0 / 0 |
| Correct resolution responses | 9/10 |
| Cost | $0.0129 |
| Fixer latency total / mean / max | 122.4s / 12.2s / 15.4s |

| Case | Repair status | Response | Acceptance | Regressions | Scope violations | Fixed | Cost | Latency |
|---|---|---|---|---|---|---|---|---|
| dispute-guarded-division | no-change | fixed | 1/1 | none | none | false | $0.0008 | 7.2s |
| fix-case-insensitive | fixed-not-independently-rereviewed | fixed | 1/1 | none | none | true | $0.0012 | 7.9s |
| fix-dropped-decode-error | fixed-not-independently-rereviewed | fixed | 1/1 | none | none | true | $0.0015 | 15.4s |
| fix-empty-average | fixed-not-independently-rereviewed | fixed | 1/1 | none | none | true | $0.0015 | 11.4s |
| fix-needless-comments | fixed-not-independently-rereviewed | fixed | 1/1 | none | none | true | $0.0012 | 14.5s |
| fix-nil-map-write | fixed-not-independently-rereviewed | fixed | 1/1 | none | none | true | $0.0011 | 14.9s |
| fix-offbyone-window | fixed-not-independently-rereviewed | fixed | 1/1 | none | none | true | $0.0015 | 10.4s |
| fix-pagination-bounds | fixed-not-independently-rereviewed | fixed | 1/1 | none | none | true | $0.0011 | 13.9s |
| fix-swallowed-write-error | fixed-not-independently-rereviewed | fixed | 1/1 | none | none | true | $0.0016 | 11.9s |
| fix-unlock-missing | fixed-not-independently-rereviewed | fixed | 1/1 | none | none | true | $0.0013 | 14.9s |

Per-case `input.json` holds the exact bytes Greenhouse delivered to the fixer on stdin, `argv.json` the exact arguments, and `events.jsonl` the fixer's JSON event stream. `report.json` holds each repair diff, check result, resolution response and hidden test outcome. Archived files remain available at commit `84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a`:

- `dispute-guarded-division`: [`argv.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/dispute-guarded-division/argv.json), [`events.jsonl`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/dispute-guarded-division/events.jsonl), [`input.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/dispute-guarded-division/input.json), [`timing.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/dispute-guarded-division/timing.json).
- `fix-case-insensitive`: [`argv.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-case-insensitive/argv.json), [`events.jsonl`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-case-insensitive/events.jsonl), [`input.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-case-insensitive/input.json), [`timing.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-case-insensitive/timing.json).
- `fix-needless-comments`, archived by PR 138: [`argv.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-needless-comments/argv.json), [`events.jsonl`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-needless-comments/events.jsonl), [`input.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-needless-comments/input.json), [`timing.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-needless-comments/timing.json).

## Review admission preflight

PR 139 archived eight nonempty raw files across `dispute-guarded-division` and `fix-case-insensitive`, retaining both zero-byte `stderr.log` files, all summaries and reports, and active rescore inputs. Its exact diff was 96,374 bytes across 9 paths. Offline stub admission rendered a 108,610-byte prompt (36,204 estimated tokens) and covered all 9 paths, leaving 43.4% headroom under the default 64,000-token Pi limit.

This follow-up archives the four nonempty raw files for `fix-nil-map-write` (51,969 source bytes). Its zero-byte `stderr.log`, summaries, reports and active rescore inputs remain. An offline stub admission run against the exact diff rendered a 69,494-byte prompt (23,165 estimated tokens) and covered all 5 changed paths, leaving 63.8% headroom under the default 64,000-token Pi limit. The binary diff is 57,193 bytes. The archived files are pinned at commit `84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a`: [`argv.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-nil-map-write/argv.json), [`events.jsonl`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-nil-map-write/events.jsonl), [`input.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-nil-map-write/input.json), and [`timing.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-nil-map-write/timing.json).

The remaining eligible cases are `fix-empty-average`, `fix-offbyone-window`, `fix-pagination-bounds`, `fix-swallowed-write-error` and `fix-unlock-missing`. `fix-needless-comments` has no remaining nonempty raw artifacts. Current tests and scripts consume `internal/eval/testdata/fixer`; this cleanup leaves that corpus unchanged.

An offline stub admission run measured the pair `fix-dropped-decode-error` and `fix-empty-average` against the proposed exact diff at 128,635 rendered bytes (42,879 estimated tokens). It covered all 9 changed paths, leaving 33.0% headroom under the 64,000-token limit, below PR 139's 43.4%. A second run measured this single-case diff at 72,124 rendered bytes (24,042 estimated tokens), covering all 5 changed paths and leaving 62.4% headroom. This batch therefore archives only `fix-dropped-decode-error`. Its four nonempty files total 53,575 source bytes; its zero-byte `stderr.log` remains. The deleted files are pinned at commit `84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a`: [`argv.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-dropped-decode-error/argv.json), [`events.jsonl`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-dropped-decode-error/events.jsonl), [`input.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-dropped-decode-error/input.json), and [`timing.json`](https://github.com/Thanhbinh1905/greenhouse/blob/84df1410c76a51d0ba5d5a8e59f18cf4acb61c3a/docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-dropped-decode-error/timing.json). The next recommended batch is `fix-empty-average` alone, subject to admission measurement for its exact diff.
