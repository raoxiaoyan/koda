# CLAUDE.md

This repository follows the conventions below when collaborating with Claude Code. Claude must self-check against these requirements before producing any change.

## Change principles

### 1. Test coverage (add test cases for every change whenever possible)
- Every code change should ship with corresponding test cases (unit / integration) whenever feasible.
- New features: must include tests that cover the happy path and the key edge cases.
- Bug fixes: must add a regression test that reproduces the bug so it cannot recur.
- Refactors: existing tests must keep passing; if behaviour is unchanged, no new tests are required, but the PR must explain why.
- If a change truly cannot be tested (e.g. pure documentation, CI config, comment-only tweaks), the PR description must explicitly state the reason.

### 2. Documentation and CI stay in sync (README + workflow check)
- Any new feature, CLI / config field change, or default-behaviour change must self-check:
  - Whether `README.md` needs to be updated (command table, flag descriptions, `koda.yaml` reference, environment variables, examples, etc.).
  - Whether `.github/workflows/*.yml` (especially `ci.yml`) needs new / updated steps to cover the new feature or to remove references to deprecated flags / commands.
- If a new feature has a user-visible CLI surface (new command / new flag / new config field), CI must contain at least one smoke step covering its happy path and one error path.
- If a change removes or renames an existing CLI flag / command, you must check `README.md` and the workflows for any remaining references to prevent docs / CI drift.
- If no update is needed (e.g. a pure internal refactor), the PR description must explicitly explain why README / CI were not touched.

### 3. No breaking changes
- Do not modify public APIs, CLI flags, config fields, or default behaviour in a way that breaks existing usage.
- When renaming / removing fields, keep a backwards-compatible alias or emit a deprecation warning.
- If a breaking change is truly required, you must:
  1. Mark `BREAKING CHANGE:` explicitly in the PR description and list the impact;
  2. Provide a migration guide;
  3. Obtain explicit maintainer approval before merging.

> **Pre-v1.0 exception**: this rule is not strictly enforced before the first `v1.0.0` release. The project is currently in a greenfield phase — refactors of CLI flags, `koda.yaml` fields, default behaviour, and internal package structure are allowed; the PR description must still explicitly list the CLI / config / behavioural changes and their motivation to make review easier. Strict no-break mode resumes after `v1.0.0`.

## PR conventions

### PR description template
Every PR description must include the following sections:

```
## Summary
<purpose and context of this change, 1–3 sentences>

## Changes
- <change 1: what was done, and why>
- <change 2: ...>

## Files
- path/to/file_a — <brief summary of the change>
- path/to/file_b — <brief summary of the change>

## Tests
- <list of new / updated test cases>
- <if no tests were added, explain why>

## Compatibility
- [ ] No breaking changes introduced
- [ ] Verified existing CLI / config / behaviour remain compatible
```

### PR title conventions
- Use Conventional Commits style: `<type>(<scope>): <subject>`
- Common `type` values: `feat` / `fix` / `refactor` / `docs` / `test` / `chore` / `ci` / `perf`
- Keep the title concise (≤ 70 characters recommended), start with a verb, and describe "what was done".
- For first-time PRs introducing a feature, prefer:
  - `feat(<scope>): introduce <feature name>`
  - `feat(<scope>): add initial support for <X>`
- Examples:
  - `feat(builder): add support for prebuilt companion assets`
  - `fix(windows): detect docker daemon startup failure`
  - `refactor(compose): replace custom services with raw Compose passthrough`
  - `docs(readme): restructure quickstart section`

## Pre-submit checklist

Before producing code / opening a PR, Claude must self-check:

- [ ] Is the change minimal and focused on a single purpose?
- [ ] Have test cases been added / updated? If not, is the reason explained?
- [ ] Does the change introduce a breaking change? If so, has the user confirmed it?
- [ ] Does `README.md` need to be updated? (command table / flags / `koda.yaml` / environment variables / examples)
- [ ] Do `.github/workflows/*.yml` files need updates? (new steps covering new features, or removed references to deprecated flags / commands)
- [ ] Does the PR description include Summary / Changes / Files / Tests / Compatibility?
- [ ] Does the PR title follow Conventional Commits style?
- [ ] Do `go build ./...` / `go test ./...` (or the project's equivalents) pass?

## Output format convention

When Claude finishes a change and reports back to the user, the summary must follow this structure:

1. **Main changes**: bullet list of what was done.
2. **File list**: list every affected file path with a brief note about the change.
3. **Test status**: tests that were added / updated, or the reason no tests were added.
4. **Compatibility statement**: explicitly declare "no breaking changes".
5. **Suggested PR title**: for first-time feature PRs, propose a title that complies with the conventions above.
