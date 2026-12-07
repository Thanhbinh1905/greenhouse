# QF1008 fixture

The regression fixture is generic and uses an embedded field selector. It is an automated reproduction, not a reconstruction of the original private project.

Verified with golangci-lint v2.15.0:

- `cd docs/evidence/fixtures/qf1008/red && golangci-lint run -E staticcheck ./...` fails with `QF1008: could remove embedded field "Embedded" from selector` at `v.Embedded.Name`.
- `cd docs/evidence/fixtures/qf1008/green && golangci-lint run -E staticcheck ./...` passes with `0 issues` after changing the selector to `v.Name`.

`bash scripts/test-qf1008.sh` automates both fixture assertions and rejects a linter version other than v2.15.0. It is a standalone check and is not part of the CI workflow. The pinned linter was installed in the verification environment; the fixture script and sources are checked in for repeatable coverage.