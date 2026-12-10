#!/usr/bin/env bash
# Event source for the Slack autopilot: one JSON event per line, for the runtime's background monitor
# (for example Claude Code's Monitor or a Codex command session).
# kind=REPLY_OK         an @mention of the user or a direct message (may be answered by the rules)
# kind=ALL_REPORT_ONLY  @channel / @here / @everyone (report only, never reply)
# type=_connected / _reconnected / _raw  connection state and error lines (the main session must see disconnects)

me="$(slackctl auth test 2>/dev/null | jq -r '.user_id // empty')"
if [[ -z "$me" ]]; then
  echo '{"type":"_auth_error","line":"slackctl auth test returned no user_id; run slackctl auth import-desktop first"}'
  exit 1
fi

slackctl listen --include-bots=false 2>&1 | jq -c --unbuffered -R --arg me "$me" '
  fromjson? // {type:"_raw", line:.}
  | if .type != "message" then {type, line}
    elif .user == $me then empty
    elif ((.text // "") | contains("<@" + $me + ">")) or ((.channel // "") | startswith("D"))
      then {kind:"REPLY_OK", channel, user, ts, thread_ts, text}
    elif ((.text // "") | test("<!channel>|<!here>|<!everyone>"))
      then {kind:"ALL_REPORT_ONLY", channel, user, ts, thread_ts, text}
    else empty end'
