package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
)

const stateLanguage = "language"

// language is one UI language: its code (stored in app_state), its name written in itself, and its catalog.
type language struct {
	code    string
	name    string
	catalog map[string]string
}

// languages is the L key's cycle order; the first one is the default and the fallback for missing entries.
var languages = []language{
	{"en", "English", catalogEn},
	{"zh-Hans", "简体中文", catalogZhHans},
	{"zh-Hant", "繁體中文", catalogZhHant},
	{"ja", "日本語", catalogJa},
	{"ko", "한국어", catalogKo},
}

// currentLang indexes languages. It is atomic because commands run off the UI goroutine.
var currentLang atomic.Int32

func languageIndex(code string) int {
	for i, l := range languages {
		if l.code == code {
			return i
		}
	}
	return -1
}

func languageCodes() []string {
	out := make([]string, len(languages))
	for i, l := range languages {
		out[i] = l.code
	}
	return out
}

func currentLanguage() language { return languages[currentLang.Load()] }

func setCurrentLanguage(code string) {
	if i := languageIndex(code); i >= 0 {
		currentLang.Store(int32(i))
	}
}

// T formats the current language's text for key; a missing entry falls back to English, then to the key itself.
func T(key string, args ...any) string {
	format, ok := currentLanguage().catalog[key]
	if !ok {
		if format, ok = languages[0].catalog[key]; !ok {
			format = key
		}
	}
	if len(args) == 0 {
		return format
	}
	return fmt.Sprintf(format, args...)
}

// secs is a compact duration such as a countdown, e.g. "42s".
func secs(n int) string { return T("dur.secs", n) }

// Language reads the saved language; unset means English, and an unknown value is reported and read as English.
func (s *Store) Language() (string, error) {
	v, err := s.GetState(stateLanguage)
	if err != nil {
		return languages[0].code, err
	}
	if v == "" {
		return languages[0].code, nil
	}
	if languageIndex(v) < 0 {
		return languages[0].code, fmt.Errorf("unknown saved language %q", v)
	}
	return v, nil
}

func (s *Store) SetLanguage(code string) error {
	if languageIndex(code) < 0 {
		return fmt.Errorf("unknown language %q (valid: %s)", code, strings.Join(languageCodes(), ", "))
	}
	return s.SetState(stateLanguage, code)
}

// applyStoredLanguage makes the saved language current and returns the read error, if any (English is used then).
func applyStoredLanguage(store *Store) error {
	code, err := store.Language()
	setCurrentLanguage(code)
	return err
}

// openCLIStore opens the store for a CLI command and switches to the saved language; a language read error is
// only a warning, since the command itself can still run.
func openCLIStore(root string) (*Store, error) {
	store, err := openStore(root)
	if err != nil {
		return nil, err
	}
	if err := applyStoredLanguage(store); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v; using English\n", err)
	}
	return store, nil
}

// syncLanguage re-reads the saved language; the CLI or another console may have changed it.
func (m *model) syncLanguage() {
	before := currentLang.Load()
	if err := applyStoredLanguage(m.store); err != nil {
		if msg := "✕ " + T("status.loadLanguageFailed", err); msg != m.langErr {
			m.langErr, m.status = msg, msg
		}
		return
	}
	m.langErr = ""
	if currentLang.Load() != before {
		m.refreshViewportContent(false)
	}
}

// stepLanguage moves step languages along the L key's cycle (L is +1), saved for the CLI and review-nag too.
func (m *model) stepLanguage(step int) {
	m.syncLanguage()
	n := len(languages)
	next := languages[((int(currentLang.Load())+step)%n+n)%n]
	if err := m.store.SetLanguage(next.code); err != nil {
		m.status = "✕ " + T("status.saveSettingFailed", err)
		return
	}
	setCurrentLanguage(next.code)
	m.status = "✓ " + T("status.language", next.name)
	m.refreshViewportContent(false)
}

func runLangCLI(root string, args []string) int {
	fs := flag.NewFlagSet("lang", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	jsonFlag := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 1 {
		fmt.Fprintln(os.Stderr, "usage: autopilot lang [<code>] [--json]")
		return 2
	}
	if len(pos) == 1 && languageIndex(pos[0]) < 0 {
		fmt.Fprintf(os.Stderr, "unknown language %q (valid: %s)\n", pos[0], strings.Join(languageCodes(), ", "))
		return 2
	}
	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()
	if len(pos) == 1 {
		if err := store.SetLanguage(pos[0]); err != nil {
			fmt.Fprintf(os.Stderr, "save failed: %v\n", err)
			return 1
		}
		setCurrentLanguage(pos[0])
	}
	cur := currentLanguage()
	if *jsonFlag {
		out, _ := json.Marshal(map[string]any{"language": cur.code, "choices": languageCodes()})
		fmt.Println(string(out))
		return 0
	}
	fmt.Println(T("cli.lang.current", cur.name, cur.code))
	choices := make([]string, len(languages))
	for i, l := range languages {
		choices[i] = l.code + " " + l.name
	}
	fmt.Println(T("cli.lang.choices", strings.Join(choices, " · ")))
	return 0
}

// nagKinds are the review-nag.sh notifications; the auto-send ones are named after the `autosend due` statuses, the
// task ones after the task outcomes.
var nagKinds = []string{"title", autoSendSent, autoSendFail, autoSendUnrecorded, autoSendUncertain, autoSendStale, "stuck", "new", "waiting",
	taskKindPrefix + taskDone, taskKindPrefix + taskFailed, "new" + batchSuffix, "waiting" + batchSuffix}

// taskKindPrefix marks the notifications about a task outcome; their id is the draft's.
const taskKindPrefix = "task-"

// batchSuffix marks a notification about several drafts at once (new-batch, waiting-batch): it takes one or more
// draft ids and no name. With one id it is the single-draft notification ("new", "waiting"), its card in the
// summary's group.
const batchSuffix = "-batch"

// summaryNames is how many recipients a batch notification names before "and others".
const summaryNames = 3

// draftGroup is the notification group of a single draft's card; a newer card for the same draft replaces it.
func draftGroup(id string) string { return "draft-" + id }

// batchGroup is the stable notification group of a batch kind, so each summary replaces the previous one.
func batchGroup(kind string) string { return "drafts-" + strings.TrimSuffix(kind, batchSuffix) }

// batchDrafts reads the drafts a batch notification is about, in the saved language; a draft that cannot be read
// still counts, without a name.
func batchDrafts(root string, ids []string) []Draft {
	out := make([]Draft, len(ids))
	store, err := openStore(root)
	if err != nil {
		return out
	}
	defer store.Close()
	_ = applyStoredLanguage(store)
	for i, id := range ids {
		if d, err := store.GetDraft(id); err == nil {
			out[i] = d
		}
	}
	return out
}

// recipientList names the drafts' recipients once each, in order: "Alice, Bob, Carol and others", clipped to fit
// a banner.
func recipientList(drafts []Draft) string {
	var names []string
	more := false
	for _, d := range drafts {
		name := strings.TrimSpace(d.Meta.To)
		if name == "" || slices.Contains(names, name) {
			continue
		}
		if len(names) == summaryNames {
			more = true
			break
		}
		names = append(names, name)
	}
	list := strings.Join(names, T("list.sep"))
	if more {
		list = T("card.namesMore", list)
	}
	return clipRunes(list, cardPreviewRunes)
}

// runNotifyBatch prints a batch notification: the message text (asCard false) or its card as JSON.
func runNotifyBatch(root, kind string, ids []string, asCard bool) int {
	base := strings.TrimSuffix(kind, batchSuffix)
	if len(ids) == 1 {
		if asCard {
			// The single draft's own card, in the summary's group so it replaces an older summary banner.
			c := loadNotifyCard(root, base, ids[0], "")
			c.Group = batchGroup(kind)
			out, _ := json.Marshal(c)
			fmt.Println(string(out))
			return 0
		}
		d := batchDrafts(root, ids)[0]
		fmt.Println(T("nag."+base, ids[0], d.Meta.To))
		return 0
	}
	drafts := batchDrafts(root, ids)
	names := recipientList(drafts)
	if !asCard {
		fmt.Println(joinMeta(T("nag."+kind, len(ids)), names))
		return 0
	}
	out, _ := json.Marshal(notifyCard{Title: T("card."+kind, len(ids)), Body: names, Group: batchGroup(kind)})
	fmt.Println(string(out))
	return 0
}

// runNotifyMessage prints one review-nag.sh notification in the saved language: <kind> [<id> [<to>]], or a batch
// kind with one or more ids. Its arguments are positional and never parsed as flags, so a recipient name starting
// with "-" is safe. A store that cannot be read still gets text.
func runNotifyMessage(root string, args []string) int {
	if len(args) >= 2 && strings.HasSuffix(args[0], batchSuffix) && isNagKind(args[0]) {
		return runNotifyBatch(root, args[0], args[1:], false)
	}
	if len(args) == 0 || !isNagKind(args[0]) || (args[0] != "title" && len(args) < 2) || len(args) > 3 {
		fmt.Fprintf(os.Stderr, "usage: autopilot notify message <kind> [<id> [<to>]] (kinds: %s)\n", strings.Join(nagKinds, ", "))
		return 2
	}
	if store, err := openStore(root); err == nil {
		_ = applyStoredLanguage(store)
		store.Close()
	}
	if args[0] == "title" {
		fmt.Println(T("nag.title"))
		return 0
	}
	to := ""
	if len(args) == 3 {
		to = args[2]
	}
	fmt.Println(T("nag."+args[0], args[1], to))
	return 0
}

// notifyCard is a desktop notification split the way macOS shows it: who and where, what happened, and the draft.
type notifyCard struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Body     string `json:"body"`
	// Group is the notification's thread and identifier: a newer notification in the same group replaces it.
	Group string `json:"group"`
}

// cardPreviewRunes caps the reply line in a card body; banners show about two lines.
const cardPreviewRunes = 90

// cardQuestionRunes and cardAnswerRunes cap the two body lines of a card for a draft with a question, so both fit
// in a banner.
const (
	cardQuestionRunes = 60
	cardAnswerRunes   = 60
)

// runNotifyCard prints one notification as JSON: autopilot notify card <kind> <id> [<to>], or a batch kind with one
// or more ids. A draft that cannot be
// read still gets a card from the id and name, so an alert about a failed send is never lost.
func runNotifyCard(root string, args []string) int {
	if len(args) >= 2 && strings.HasSuffix(args[0], batchSuffix) && isNagKind(args[0]) {
		return runNotifyBatch(root, args[0], args[1:], true)
	}
	if len(args) < 2 || len(args) > 3 || !isNagKind(args[0]) || args[0] == "title" {
		fmt.Fprintf(os.Stderr, "usage: autopilot notify card <kind> <id> [<to>] (kinds: %s)\n", strings.Join(nagKinds[1:], ", "))
		return 2
	}
	kind, id, to := args[0], args[1], ""
	if len(args) == 3 {
		to = args[2]
	}
	out, _ := json.Marshal(loadNotifyCard(root, kind, id, to))
	fmt.Println(string(out))
	return 0
}

// loadNotifyCard reads the draft (and, for a task kind, the outcome being announced) and builds its card.
func loadNotifyCard(root, kind, id, to string) notifyCard {
	var d Draft
	found := false
	if store, err := openStore(root); err == nil {
		_ = applyStoredLanguage(store)
		d, err = store.GetDraft(id)
		found = err == nil
		if status, ok := strings.CutPrefix(kind, taskKindPrefix); ok && found {
			// The outcome being announced, even if a newer task was queued since.
			d.Task = nil
			if t, err := store.LatestTask(id, status); err == nil {
				d.Task = &DraftTask{ID: t.ID, Status: t.Status, Summary: t.Summary, Note: t.Note}
			}
		}
		store.Close()
	}
	return buildNotifyCard(kind, id, to, d, found)
}

func buildNotifyCard(kind, id, to string, d Draft, found bool) notifyCard {
	if to == "" && found {
		to = d.Meta.To
	}
	c := notifyCard{Subtitle: T("card." + kind), Group: draftGroup(id)}
	if !found {
		c.Title = fallback(to, id)
		c.Body = id
		return c
	}
	c.Title = joinMeta(to, d.channelTitle(), conversationKind(d))
	if strings.HasPrefix(kind, taskKindPrefix) && d.Task != nil {
		c.Body = joinLines(clipRunes(fallback(firstTextLine(d.Task.Note), d.Topic), cardQuestionRunes),
			clipRunes(firstTextLine(d.Task.Summary), cardAnswerRunes))
		return c
	}
	if asked := firstTextLine(d.Question); asked != "" {
		c.Body = T("card.asked", clipRunes(asked, cardQuestionRunes))
		if line := firstTextLine(d.Body); line != "" {
			c.Body = joinLines(c.Body, T("card.answer", clipRunes(line, cardAnswerRunes)))
		}
		return c
	}
	c.Body = d.Topic
	if line := firstTextLine(d.Body); line != "" {
		c.Body = joinLines(d.Topic, clipRunes(line, cardPreviewRunes))
	}
	return c
}

func firstTextLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			return t
		}
	}
	return ""
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func joinLines(a, b string) string {
	if a == "" {
		return b
	}
	return a + "\n" + b
}

func isNagKind(kind string) bool {
	for _, k := range nagKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// statusWord is a draft status as the user reads it, in the current language.
func statusWord(status string) string {
	switch status {
	case "pending", "sent", "skipped", "sending":
		return T("box." + status)
	}
	return status
}
