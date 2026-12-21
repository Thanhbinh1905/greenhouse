# Reviewer and fixer effort verification

## Before

Settings exposed backend and model fields but no effort fields. Pi launches had no `--thinking` argument, so the Settings flow could not select medium reviewer effort separately from the model.

## After

For the requested Pi selection, the user changes `reviewer_model` to `openai/gpt-6.2-sol`, sets `reviewer_effort` to `medium`, then saves once. That takes three actions: two field edits and one Save.

The live Greenhouse review used the saved selection and returned:

```text
status: clean-review
configured: openai/gpt-6.2-sol, effort medium
argv: --model openai/gpt-6.2-sol --thinking medium
reported: openai/gpt-6.2-sol
exact model match: true
```

No credentials appeared in the captured output. Empty effort adds no native effort argument.

A separate review used a binary built from this branch and a private `GREENHOUSE_HOME` under Task scratch. Greenhouse prepared reviewer model `openai/gpt-6.2-sol` with effort `medium` and launched Pi with `--model openai/gpt-6.2-sol --thinking medium`. Pi reported `gpt-6.2-sol`, so exact model identity passed. The review returned `outstanding-findings`; this run proves launch and model identity, not a clean verdict.

The terminal end-to-end check also saved medium reviewer and high fixer effort, started a new run, restored both values, and displayed them on separate status lines at 56, 80, and 100 columns. Trusted repository override checks confirm both values and their sources, including that an empty effort can be persisted to restore the native default.

A legacy Apply receipt replay failed before the empty-field serialization fix with `action_id reused with different input`. After the fix, the same request replayed successfully against the receipt written by the pre-effort binary.

## Verification

- `go test ./internal/engine -run 'TestAgentArgsPassEffortNatively|TestReviewFinalizationKeepsConfiguredEffort|TestApplyAndSaveReviewerAndFixerSettings|TestRepositoryOverrideAppliesOnlyAfterExplicitTrust|TestRepositoryOverrideCanClearAgentEffort|TestFieldSourcesFillsEffortForOlderSnapshots' -count=1` passed.
- `go test ./internal/terminal -run 'TestSettingsSavesReviewerAndFixerEffort' -count=1` passed.
- `python3 tools/terminal_check.py <greenhouse-binary> <evidence-dir>` passed, including Settings save and restore in a real PTY.
- The live run used Pi with `openai/gpt-6.2-sol` and medium effort; Greenhouse admitted it and accepted the exact reported model.
- `go test ./internal/engine ./internal/terminal -count=1` did not finish within 480 seconds. The targeted engine and terminal tests and the full PTY check passed.
