# V1 status and known limits

V1 of standalone Greenhouse is complete. The approved requirements are in [`SPEC.md`](../SPEC.md).

| Requirement | Evidence |
|---|---|
| Bare-command startup, review, findings and saved settings | [`docs/terminal.md`](terminal.md), [`docs/configuration.md`](configuration.md), and PTY checks at 56, 80 and 100 columns |
| TUI and AXI parity, reconnect, cancellation, retry and custody | [`docs/axi.md`](axi.md), [`docs/recovery.md`](recovery.md), and daemon, AXI and terminal tests |
| One-pass repair, pipeline decisions, configuration snapshots and stale-action refusal | [`docs/repair.md`](repair.md), [`docs/pipeline.md`](pipeline.md), [`docs/compatibility.md`](compatibility.md), and Go tests |
| Provider-backed review and fixer evaluations | [`review evaluation`](evidence/review-eval/README.md) and [`fixer evaluation`](evidence/fixer-eval/README.md) |
| Delivery stops at CI-ready; embedding hosts retain custody | [`live validation`](evidence/v1-live/README.md) and the [`embedding contract`](embedding.md) |

## Known limits

- Vendor agents may need writable session state. Greenhouse keeps their config and credentials read-only and records Claude Code and Codex roles as `degraded`.
- OS confinement is available only on Linux. Other platforms record `degraded`.
- A descendant that survives a killed runner after closing its inherited lease descriptor is not detected; its executor shows `unverified`.
- Controller Git commands outside the pipeline runner have no executor record. Greenhouse reconciles their outcomes from refs.
- Mechanical lint autofix is unsupported. Lint failures go to the authorized gate fixer.
- The Posse adapter belongs to the Posse Project and uses host mode and the embedding contract.
- Manual acceptance used scripted real PTYs. The optional [checklist](evidence/v1-live/manual-acceptance.md) supports repeating those sessions by hand.
