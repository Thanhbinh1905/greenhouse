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

The terminal end-to-end check also saved medium reviewer and high fixer effort, started a new run, restored both values, and displayed them on separate status lines at 56, 80, and 100 columns. Trusted repository override checks confirm both values and their sources, including that an empty effort can be persisted to restore the native default.

## Verification

- `go test ./internal/engine -run 'TestAgentArgsPassEffortNatively|TestReviewFinalizationKeepsConfiguredEffort|TestApplyAndSaveReviewerAndFixerSettings|TestRepositoryOverrideAppliesOnlyAfterExplicitTrust|TestRepositoryOverrideCanClearAgentEffort|TestFieldSourcesFillsEffortForOlderSnapshots' -count=1` passed.
- `go test ./internal/terminal -run 'TestSettingsSavesReviewerAndFixerEffort' -count=1` passed.
- `python3 tools/terminal_check.py <greenhouse-binary> <evidence-dir>` passed, including Settings save and restore in a real PTY.
- The live run used Pi with `openai/gpt-6.2-sol` and medium effort; Greenhouse admitted it and accepted the exact reported model.
- `go test ./internal/engine ./internal/terminal -count=1` did not finish within 480 seconds. The targeted engine and terminal tests and the full PTY check passed.
