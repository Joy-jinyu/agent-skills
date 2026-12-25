# agent-skills

Skills for coding agents such as Claude Code and Codex. Each skill is a self-contained directory with a `SKILL.md` that the agent reads, plus any scripts it needs. The skills do not assume a particular model, agent CLI, or tmux layout.

## Skills

| Skill | What it does |
| --- | --- |
| [slack-autopilot](slack-autopilot/SKILL.md) | Watches Slack in real time, answers DMs and @mentions with evidence from your local code, only reports @channel / @here, queues replies that need review in a terminal draft console, and hands approved development work to a new tmux window. |

## Install

With the [skills CLI](https://skills.sh), which links the skill into the agents it finds (Claude Code, Codex, and others):

```sh
npx skills add Joy-jinyu/agent-skills --skill slack-autopilot
```

Or clone the repository and link a skill into the skills directory your agent reads, for example:

```sh
git clone https://github.com/Joy-jinyu/agent-skills.git
ln -s "$PWD/agent-skills/slack-autopilot" ~/.claude/skills/slack-autopilot
```

Then ask the agent to use it, for example `/slack-autopilot start` in Claude Code.

## Local rules

A skill can read an optional `local.md` for settings that belong to you or your workplace: your name and form of address, reply language, signature, the repositories and API definitions to check, the issue tracker, CI commands, and branch naming. Keep it outside the skill directory, because `npx skills update` replaces that directory: slack-autopilot reads `~/.slack-autopilot/local.md` (or `$SLACK_AUTOPILOT_HOME/local.md`). It is never committed. Start from the skill's `local.example.md`.

## slack-autopilot

Requirements: [slackctl](https://github.com/cluas/slackctl) with imported credentials, `jq`, and Go 1.24 or later. The draft console runs in any terminal or multiplexer (tmux, Zellij, screen, WezTerm, Kitty, iTerm2, Terminal.app, Ghostty, and others), and on macOS reminders work without tmux (elsewhere they need an attached tmux client); tmux is otherwise optional (used for forwarding, background development windows, and auto-opening/focusing tmux panes when installed). The reminder script needs bash 4 or later; macOS ships bash 3.2, so install a newer one (for example `brew install bash`). On macOS with `swiftc` (Xcode Command Line Tools), reminders are native notifications with their own icon; the small app is built into `~/Applications/SlackReview.app` on first use.

The draft console is a terminal app built on first run by `scripts/autopilot.sh`. It stores drafts in `~/.slack-autopilot/autopilot.db` (override with `SLACK_AUTOPILOT_HOME`) and offers five themes, live search, grouping by recipient, date, conversation type, or channel, full-screen list and body views, and switchable reminders. Auto-send is opt-in: pick people, channels, or everything (`autopilot.sh autosend add …`, or `a` / `A` in the console) and their drafts send themselves after a cancellable wait, 60 s by default. The console, the CLI and the reminders speak English, Simplified or Traditional Chinese, Japanese or Korean (`autopilot.sh lang <code>`, or `L` in the console); `--json` output stays the same in every language. Press `,` in the console for a Settings page that shows everything that is on and turns any of it off. To have a reply drafted for a conversation, post a wake word there yourself, `@autopilot` by default (for example `@autopilot say it ships Friday`): the text after it guides the draft, which always waits for your review. Change the wake words on the Settings page or with `autopilot.sh wake add|remove <word>`. When a draft implies work ("please change X"), press `t` on it: the autopilot's main session does the work in a new tmux window and rewrites the reply, which still waits for your send.

Starting the autopilot also opens the web console, a page only this computer can reach. It has the drafts (review, edit, send, skip, delete, hand to the agent), every message the listener received in the last 14 days, and all settings, `local.md` included. Turn on Message alerts there to be told about each direct message or mention right away, even when the agent writes no draft: a window that stays on top until you close it, in one of six designs and without any macOS permission, or a macOS notification. The window can take you straight to the message in the Slack app. Alerts can be limited to certain people and working hours, and can tell you when the listener stops. The page and the alert window follow the system appearance or a fixed one, with a choice of accent colours. Messages and drafts stay on your machine; delete them one by one, or all at once under Settings > General. Each page signs in through a link that works once; `autopilot.sh web open` opens a new one.

The page can also have a name of its own. Enter one under Settings > General > Custom domain, such as `slack.localhost`, and it opens at `http://slack.localhost/` as well as at `http://127.0.0.1:<port>/`; both keep working across restarts, though the address without a port asks you to sign in again after each one (`web open` does that). Names ending in `.localhost` need no setup, any other name needs a line in `/etc/hosts` (the page shows the command), and names under HTTPS-only endings such as `.dev` or `.app` do not work. Leaving out the port takes port 80. While another program holds it, or the system refuses it (usual on Linux), the name works with the port instead. To give port 80 to another program, turn "Leave out the port" off; it is free at once. If a reverse proxy should have it, turn the switch off as well, because the proxy cannot start while the console holds the port, and let it forward the name to the console's port with the `Host` header unchanged (nginx: `proxy_set_header Host $host;`); `http://slack.localhost/` then works through the proxy. When another program takes port 80 over by itself, the console usually notices within a few seconds and signs that address out.

```sh
bash slack-autopilot/scripts/autopilot.sh web open         # open the web console
bash slack-autopilot/scripts/autopilot.sh preview          # open the draft console
bash slack-autopilot/scripts/autopilot.sh draft list       # list pending drafts
bash slack-autopilot/scripts/autopilot.sh notify interval 5m
```

Each copy of the skill (installed, a clone, a worktree) builds its own binary under `~/.cache/slack-autopilot/<hash of its scripts directory>/` (or under `$XDG_CACHE_HOME`), rebuilt whenever that copy's sources are newer; the single `~/.cache/slack-autopilot/autopilot` older versions shared is no longer used and can be deleted. After updating the skill, restart any open console (it keeps the old binary); the next `start` replaces `review-nag.sh` with the current version. A copy started before that mechanism existed records no PID, so stop it once by hand.

Run the tests with `cd slack-autopilot/scripts/preview && go test ./...`.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)
