# Local rules for slack-autopilot

Copy this file to `~/.slack-autopilot/local.md` (or `$SLACK_AUTOPILOT_HOME/local.md`) and fill it in. It lives outside the skill directory so that updating the skill (`npx skills update`) does not delete it. Anything set here overrides `SKILL.md` and `review-console.md`; leave out what you do not need.

## About me

- Name: <your name>
- Address me as: <name or nickname the agent uses with you>

## Replies

- Language: <for example "same as the incoming message" or "always English">
- Signature: `_:melting_face: Drafted by <model name>_`
- Never mention: <for example "front-end file names or code locations">

## Where to check facts

- Repositories: <absolute paths>
- API definitions: <path to generated API client or schema, used for endpoint paths and field names>
- Issue tracker: <name and CLI, for example "Linear via the linear CLI">

## CI and releases

- CI CLI: <for example `gh run list --branch <tag>` / `gh run rerun <id>`>
- Retry jobs that failed for infrastructure reasons without asking: <yes / no>

## Stand-up thread

- How to recognize it: <channel or thread title>
- Format: <for example "• [module] progress + status">

## Development work

- Branch name: <for example `<type>/<ticket>-<topic>`>
- Worktree root: <for example `~/worktrees`>
- Base branch: <for example `origin/main`>
- Forward targets: <tmux windows that own specific projects, for example "billing API → the window named billing">
