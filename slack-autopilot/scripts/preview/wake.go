package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Wake words: the user posts one of them in Slack (in any conversation the listener sees) and the agent drafts a
// reply for that conversation. listen.sh passes the user's own messages to the relay as _self lines; the relay
// checks them against the words saved here, read per message, so a change applies without restarting the listener.
const (
	stateWakeWords   = "wake_words"
	maxWakeWordRunes = 32
	// selfLinePrefix starts listen.sh's candidate lines (the user's own messages); they never reach stdout as is.
	selfLinePrefix = `{"kind":"_self"`
)

// defaultWakeWords apply while nothing is saved (and again after `wake reset`).
var defaultWakeWords = []string{"@autopilot"}

func validateWakeWord(w string) error {
	switch {
	case w == "":
		return errors.New("a wake word cannot be empty")
	case strings.IndexFunc(w, unicode.IsSpace) >= 0:
		return fmt.Errorf("a wake word cannot contain spaces: %q", w)
	case strings.ContainsAny(w, "<>&"):
		// Slack escapes them in message text (&lt; &gt; &amp;), so such a word could never match.
		return fmt.Errorf("a wake word cannot contain <, > or &: %q", w)
	case utf8.RuneCountInString(w) > maxWakeWordRunes:
		return fmt.Errorf("a wake word can be at most %d characters: %q", maxWakeWordRunes, w)
	}
	return nil
}

// readWakeWords returns the saved list (it may be empty: wake words off), or the defaults when none is saved.
func readWakeWords(q dbtx) ([]string, error) {
	raw, err := readState(q, stateWakeWords)
	if err != nil {
		return nil, err
	}
	if raw == "" {
		return slices.Clone(defaultWakeWords), nil
	}
	words := []string{}
	if err := json.Unmarshal([]byte(raw), &words); err != nil {
		return nil, fmt.Errorf("invalid saved wake words %q: %w", raw, err)
	}
	return words, nil
}

func (s *Store) WakeWords() ([]string, error) {
	return readWakeWords(s.db)
}

// wakeIndex is the position of w in words, compared case-insensitively; -1 when absent.
func wakeIndex(words []string, w string) int {
	return slices.IndexFunc(words, func(x string) bool { return strings.EqualFold(x, w) })
}

// changeWakeWords applies change to the current list in one write transaction, so the console and the CLI never
// lose each other's edits.
func (s *Store) changeWakeWords(change func(words []string) ([]string, error)) error {
	return s.immediateTx(func(tx dbtx) error {
		words, err := readWakeWords(tx)
		if err != nil {
			return err
		}
		if words, err = change(words); err != nil {
			return err
		}
		raw, _ := json.Marshal(words)
		return writeState(tx, stateWakeWords, string(raw))
	})
}

// AddWakeWord saves w as typed; a word already in the list in any letter case is refused.
func (s *Store) AddWakeWord(w string) error {
	if err := validateWakeWord(w); err != nil {
		return err
	}
	return s.changeWakeWords(func(words []string) ([]string, error) {
		if i := wakeIndex(words, w); i >= 0 {
			return nil, fmt.Errorf("wake word %q is already in the list", words[i])
		}
		return append(words, w), nil
	})
}

// RemoveWakeWord removes w, matched case-insensitively; removing the last word turns wake words off.
func (s *Store) RemoveWakeWord(w string) error {
	return s.changeWakeWords(func(words []string) ([]string, error) {
		i := wakeIndex(words, w)
		if i < 0 {
			return nil, fmt.Errorf("no wake word %q", w)
		}
		return slices.Delete(words, i, i+1), nil
	})
}

// ResetWakeWords forgets the saved list, so the defaults apply.
func (s *Store) ResetWakeWords() error {
	return s.SetState(stateWakeWords, "")
}

// wordRune reports whether r continues a word, so a wake word next to it is not a whole token. CJK scripts do not:
// "@autopilot帮我回" still holds the wake word.
func wordRune(r rune) bool {
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

// inLink reports whether position i of text is inside Slack markup (<https://…|…>, <@U…>: a literal < arrives as
// &lt;) or in a whitespace-delimited token holding a URL scheme.
func inLink(text []rune, i int) bool {
	for j := i - 1; j >= 0 && text[j] != '>'; j-- {
		if text[j] == '<' {
			return true
		}
	}
	start, end := i, i
	for start > 0 && !unicode.IsSpace(text[start-1]) {
		start--
	}
	for end < len(text) && !unicode.IsSpace(text[end]) {
		end++
	}
	return strings.Contains(string(text[start:end]), "://")
}

// wakeStart reports whether a wake word may start at position i: not right after a letter, digit, "/" or ":" (as
// in a path or URL). inLink is checked only for an actual match, since it scans.
func wakeStart(text []rune, i int) bool {
	return i == 0 || !(wordRune(text[i-1]) || text[i-1] == '/' || text[i-1] == ':')
}

// wakeSpans finds every wake word in text as a whole token, case-insensitively: the rune ranges in order, with the
// saved word each one matched.
func wakeSpans(text []rune, words []string) (spans [][2]int, matched []string) {
	for i := 0; i < len(text); {
		end, word := -1, ""
		if wakeStart(text, i) {
			for _, w := range words {
				n := i + utf8.RuneCountInString(w)
				if n <= len(text) && (n == len(text) || !wordRune(text[n])) && strings.EqualFold(string(text[i:n]), w) {
					if !inLink(text, i) {
						end, word = n, w
					}
					break
				}
			}
		}
		if end < 0 {
			i++
			continue
		}
		spans, matched = append(spans, [2]int{i, end}), append(matched, word)
		i = end
	}
	return spans, matched
}

// matchWake reports the first wake word in text and the instruction: text without the wake words (and a comma or
// colon right after one), trimmed.
func matchWake(text string, words []string) (word, instruction string, ok bool) {
	runes := []rune(text)
	spans, matched := wakeSpans(runes, words)
	if len(spans) == 0 {
		return "", "", false
	}
	var b strings.Builder
	prev := 0
	for _, sp := range spans {
		b.WriteString(string(runes[prev:sp[0]]))
		prev = sp[1]
		for prev < len(runes) && strings.ContainsRune(",，:：", runes[prev]) {
			prev++
		}
		// "please @autopilot reply" keeps one space, not two.
		if sp[0] > 0 && runes[sp[0]-1] == ' ' && prev < len(runes) && runes[prev] == ' ' {
			prev++
		}
	}
	b.WriteString(string(runes[prev:]))
	return matched[0], strings.TrimSpace(b.String()), true
}

// selfMessage is a listen.sh _self line; ThreadTS stays null when the message is not in a thread, as in REPLY_OK.
type selfMessage struct {
	Channel  string  `json:"channel"`
	User     string  `json:"user"`
	TS       string  `json:"ts"`
	ThreadTS *string `json:"thread_ts"`
	Text     string  `json:"text"`
}

type wakeEvent struct {
	Kind string `json:"kind"`
	selfMessage
	Wake        string `json:"wake"`
	Instruction string `json:"instruction"`
}

func parseSelfLine(line string) (selfMessage, error) {
	var msg selfMessage
	if err := json.Unmarshal([]byte(line), &msg); err != nil {
		return msg, fmt.Errorf("unreadable own message line: %w", err)
	}
	return msg, nil
}

// wakeEventLine is the WAKE line for msg when its text holds one of words; ok is false otherwise (the line is
// dropped). Slack text keeps its <@U…> form: HTML characters are not escaped.
func (msg selfMessage) wakeEventLine(words []string) (string, bool, error) {
	word, instruction, ok := matchWake(msg.Text, words)
	if !ok {
		return "", false, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(wakeEvent{Kind: "WAKE", selfMessage: msg, Wake: word, Instruction: instruction}); err != nil {
		return "", false, err
	}
	return buf.String(), true, nil
}

// postedDraft reports whether channel+ts is a draft the autopilot posted (its sent_ts), and whether a draft in
// channel is being posted right now, so its ts is not recorded yet. slackctlTimeout bounds one post, so a draft
// claimed longer ago (plus a margin) is not being posted any more.
func (s *Store) postedDraft(channel, ts string, now time.Time) (posted, sending bool, err error) {
	err = s.db.QueryRow(`
		SELECT EXISTS(SELECT 1 FROM drafts WHERE channel = ? AND sent_ts = ?),
		       EXISTS(SELECT 1 FROM drafts WHERE channel = ? AND status = 'sending' AND claimed_at >= ?)
	`, channel, ts, channel, now.UTC().Add(-slackctlTimeout-30*time.Second).Format(autoSendLayout)).Scan(&posted, &sending)
	return posted, sending, err
}

func runWakeCLI(root string, args []string) int {
	fs := flag.NewFlagSet("wake", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	jsonFlag := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	sub := "list"
	if len(pos) > 0 {
		sub = pos[0]
	}
	needsWord := sub == "add" || sub == "remove"
	switch {
	case sub != "list" && sub != "reset" && !needsWord:
		fmt.Fprintf(os.Stderr, "unknown wake subcommand: %s (list|add|remove|reset)\n", sub)
		return 2
	case needsWord && len(pos) != 2, !needsWord && len(pos) > 1:
		fmt.Fprintln(os.Stderr, "usage: autopilot wake list | add <word> | remove <word> | reset")
		return 2
	}
	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()
	switch sub {
	case "add":
		err = store.AddWakeWord(pos[1])
	case "remove":
		err = store.RemoveWakeWord(pos[1])
	case "reset":
		err = store.ResetWakeWords()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	words, err := store.WakeWords()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *jsonFlag {
		out, _ := json.Marshal(map[string]any{"words": words})
		fmt.Println(string(out))
		return 0
	}
	if len(words) == 0 {
		fmt.Println(T("cli.wake.none"))
		return 0
	}
	fmt.Println(T("cli.wake.words", strings.Join(words, " · ")))
	return 0
}
