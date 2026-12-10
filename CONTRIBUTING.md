# Contributing

## Layout

- One directory per skill at the repository root, named after the skill. It holds `SKILL.md` (frontmatter `name` matches the directory), any documents the skill reads, and its scripts.
- Write skills so they work with any model and agent CLI: resolve paths against the skill directory (`<skill dir>`), describe runtime tools generically and name a specific tool (Claude Code's Monitor, Codex's `exec_command`) only as an example, and do not hardcode tmux session or window names.
- Keep personal and workplace settings out of the repository. Put them in a `local.md` outside the skill directory (slack-autopilot uses its data directory, `~/.slack-autopilot`), since `npx skills update` replaces the skill directory; document its fields in `local.example.md`. `local.md` is also ignored by Git.
- Do not commit company names, internal hosts, Slack workspace or channel IDs, people's names, or personal paths, including in test fixtures. Use neutral data such as `example.slack.com`, `C0000000001`, Alice, and Bob.

## Commits

- Format: `<type>(<scope>): <description>`. Types: feat, fix, refactor, docs, test, chore, perf, ci. The scope is the skill directory name, or `repo` for repository-wide files.
- Write commit subjects and bodies, pull request titles and descriptions, and review comments in English.
- Stage only the files the change needs.
- The default branch is `main`. Develop on `feat/<topic>` or `fix/<topic>` branches.

## Checks

For slack-autopilot:

```sh
cd slack-autopilot/scripts/preview
gofmt -l . && go vet ./... && go test ./...
bash -n ../*.sh
```

CI (`.github/workflows/ci.yml`) runs these on every push and pull request to `main`, with `go test -race`, and also runs `bash .github/scripts/check-public.sh` from the repository root. That script fails on a tracked `local.md`, home-directory paths, e-mail addresses other than the commit trailer's, Slack tokens, Slack workspace domains other than `example.slack.com`, and Slack IDs that are not placeholders such as `U0000000001`. It scans tracked files, so run it after `git add` and before pushing.

Tests assert what a user can observe (screen text, stored state, CLI results), not private functions.
