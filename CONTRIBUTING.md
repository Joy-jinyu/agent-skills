# Contributing

## Layout

- One directory per skill at the repository root, named after the skill. It holds `SKILL.md` (frontmatter `name` matches the directory), any documents the skill reads, and its scripts.
- Write skills so they work with any model and agent CLI: resolve paths against the skill directory (`<skill dir>`), describe runtime tools generically and name a specific tool (Claude Code's Monitor, Codex's `exec_command`) only as an example, and do not hardcode tmux session or window names.
- Keep personal and workplace settings out of the repository. Put them in the skill's `local.md`, which is ignored by Git, and document its fields in `local.example.md`.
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

Tests assert what a user can observe (screen text, stored state, CLI results), not private functions.
