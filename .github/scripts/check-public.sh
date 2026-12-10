#!/usr/bin/env bash
# Checks that tracked files are safe for a public repository: no personal local.md, no Slack tokens, no absolute
# home paths, no e-mail addresses other than the commit trailer's noreply address, no Slack workspace domains other
# than example.slack.com, and only placeholder Slack IDs (U0000000001, C0000000001, …).
# Run from the repository root after `git add` (it scans tracked files); exits 1 and lists every hit.
set -uo pipefail

status=0
fail() {
  echo "::error::$1"
  status=1
}

if git ls-files | grep -E '(^|/)local\.md$'; then
  fail "local.md holds personal settings and must not be committed"
fi

files=()
while IFS= read -r f; do
  files+=("$f")
done < <(git ls-files | grep -vE '(^|/)go\.sum$|^LICENSE$|^\.github/scripts/check-public\.sh$')

if [ "${#files[@]}" -eq 0 ]; then
  echo "no tracked files to check"
  exit "$status"
fi

hits="$(perl -ne '
  print "$ARGV:$.: Slack token\n" if /\bxox[abpsre]-[A-Za-z0-9-]{8,}/;
  if (m{(?:/(?:Users|home)/[A-Za-z0-9._-]+|/root/)}) { print "$ARGV:$.: home path: $&\n" }
  while (/[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}/g) {
    next if lc($&) eq "noreply\@anthropic.com" || $& =~ /^git\@/ || $& =~ /\.(png|jpe?g|gif|svg|webp)$/i;
    print "$ARGV:$.: e-mail: $&\n";
  }
  while (/\b([a-z0-9-]+)\.slack\.com\b/gi) {
    print "$ARGV:$.: Slack workspace: $&\n" unless lc($1) eq "example" || lc($1) eq "api" || lc($1) eq "app";
  }
  while (/\b[UWCDGBTEAFS](?=[A-Z0-9]*[0-9])(?=[A-Z0-9]*[A-Z][A-Z0-9]*[0-9]|[A-Z0-9]*[0-9][A-Z0-9]*[A-Z])[A-Z0-9]{8,11}\b/g) {
    next if $& =~ /^[UWCDGBTEAFS]0{4,}[0-9]*$/ || $& eq "GO111MODULE";
    print "$ARGV:$.: Slack-like ID: $&\n";
  }
  close ARGV if eof;
' "${files[@]}")" || fail "could not read every tracked file"
if [ -n "$hits" ]; then
  echo "$hits"
  fail "found personal data or real-looking Slack IDs (use placeholders such as U0000000001)"
fi

exit "$status"
