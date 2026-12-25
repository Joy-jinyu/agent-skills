package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	webHistoryMax     = 100 // sent and skipped drafts shown, each
	directoryMaxAge   = 10 * time.Minute
	directoryResults  = 20
	directoryUserList = 10000
	localRulesFile    = "local.md"
)

type webDraft struct {
	Draft
	QuestionPlain string `json:"question_plain"`
	BodyPlain     string `json:"body_plain"`
	Place         string `json:"place"`
	ChannelName   string `json:"channel_name"`
	SecondsLeft   *int   `json:"seconds_left"`
	TaskActive    bool   `json:"task_active"`
	TaskStopped   bool   `json:"task_cancelled"`
}

type webMessage struct {
	Message
	Plain string `json:"plain"`
	Place string `json:"place"`
	Link  string `json:"link"`
}

type webListener struct {
	State  string `json:"state"`
	Label  string `json:"label"`
	Detail string `json:"detail"`
	Gap    string `json:"gap"`
	// Grace: the outage may still be a routine restart or a blip (see inGrace).
	Grace bool `json:"grace"`
}

type webSettings struct {
	Language        string         `json:"language"`
	AutoOpen        bool           `json:"auto_open"`
	NotifyEnabled   bool           `json:"notify_enabled"`
	NotifyInterval  int            `json:"notify_interval"`
	AutosendEnabled bool           `json:"autosend_enabled"`
	AutosendDelay   int            `json:"autosend_delay"`
	Rules           []AutosendRule `json:"rules"`
	WakeWords       []string       `json:"wake_words"`
	Theme           string         `json:"theme"`
	GroupMode       string         `json:"group_mode"`
	Alerts          alertSettings  `json:"alerts"`
	Look            webLook        `json:"look"`
	Domain          webDomain      `json:"domain"`
}

type webState struct {
	Drafts     []webDraft   `json:"drafts"`
	Counts     boxCounts    `json:"counts"`
	Messages   []webMessage `json:"messages"`
	Unread     int          `json:"unread"`
	Listener   webListener  `json:"listener"`
	NagRunning bool         `json:"nag_running"`
	AlertError string       `json:"alert_error"`
	Settings   webSettings  `json:"settings"`
}

func (ws *webServer) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, _ *http.Request) {
		if ws.stopping.Load() {
			http.Error(w, "stopping", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, webPing{PID: os.Getpid(), Build: ws.info.Build})
	})
	mux.HandleFunc("POST /api/code", func(w http.ResponseWriter, _ *http.Request) {
		code, err := ws.newCode()
		ws.answer(w, map[string]string{"code": code}, err)
	})
	mux.HandleFunc("POST /api/shutdown", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, struct{}{})
		ws.quit()
	})
	mux.HandleFunc("GET /api/text", func(w http.ResponseWriter, _ *http.Request) {
		_ = applyStoredLanguage(ws.store)
		out := webTexts()
		out["command"] = ws.openCommand()
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, _ *http.Request) {
		state, err := ws.state(time.Now())
		ws.answer(w, state, err)
	})
	mux.HandleFunc("PUT /api/drafts/{id}", ws.handleEdit)
	mux.HandleFunc("DELETE /api/drafts/{id}", func(w http.ResponseWriter, r *http.Request) {
		ws.answer(w, struct{}{}, ws.store.DeleteDraft(r.PathValue("id")))
	})
	mux.HandleFunc("DELETE /api/data", func(w http.ResponseWriter, _ *http.Request) {
		kept, err := ws.store.ClearData()
		ws.answer(w, map[string]int{"kept": kept}, err)
	})
	mux.HandleFunc("DELETE /api/messages", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			IDs []int64 `json:"ids"`
		}
		if readJSON(w, r, &in) {
			ws.answer(w, struct{}{}, ws.store.DeleteMessages(in.IDs...))
		}
	})
	mux.HandleFunc("POST /api/drafts/{id}/{action}", ws.handleDraftAction)
	mux.HandleFunc("PUT /api/settings", ws.handleSettings)
	mux.HandleFunc("PUT /api/domain", ws.handleDomain)
	mux.HandleFunc("POST /api/rules", ws.handleRules)
	mux.HandleFunc("DELETE /api/rules", ws.handleRules)
	mux.HandleFunc("POST /api/wake", ws.handleWake)
	mux.HandleFunc("DELETE /api/wake", ws.handleWake)
	mux.HandleFunc("POST /api/messages/read", ws.handleRead)
	mux.HandleFunc("GET /api/directory", ws.handleDirectory)
	mux.HandleFunc("GET /api/local-rules", ws.handleLocalRules)
	mux.HandleFunc("PUT /api/local-rules", ws.handleSaveLocalRules)
	mux.HandleFunc("POST /api/alerts/test", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Count int `json:"count"`
		}
		if readJSON(w, r, &in) {
			ws.alerts.requestTest(in.Count)
			writeJSON(w, struct{}{})
		}
	})
	mux.HandleFunc("GET /api/notifier", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, readNotifierInfo(ws.scripts, "status"))
	})
	mux.HandleFunc("POST /api/notifier/request", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, readNotifierInfo(ws.scripts, "request"))
	})
	mux.HandleFunc("POST /api/notifier/settings", func(w http.ResponseWriter, _ *http.Request) {
		ws.answer(w, struct{}{}, notifierCmd(ws.scripts, "settings").Run())
	})
}

// answer writes v, or err: a refused change is a conflict the page explains, not a server fault.
func (ws *webServer) answer(w http.ResponseWriter, v any, err error) {
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, v)
}

func (ws *webServer) state(now time.Time) (webState, error) {
	_ = applyStoredLanguage(ws.store)
	out := webState{Drafts: []webDraft{}, Messages: []webMessage{}, NagRunning: nagRunning(ws.root), AlertError: ws.alerts.lastError()}
	users, err := ws.store.UserNames()
	if err != nil {
		return out, err
	}
	for _, box := range []boxKind{boxPending, boxSent, boxSkipped} {
		drafts, err := ws.store.ListDrafts(box.statusStr())
		if err != nil {
			return out, err
		}
		if box != boxPending && len(drafts) > webHistoryMax {
			drafts = drafts[:webHistoryMax]
		}
		for _, d := range drafts {
			wd := webDraft{Draft: d, QuestionPlain: plainText(d.Question, users), BodyPlain: plainText(d.Body, users), Place: joinMeta(d.channelTitle(), conversationKind(d)), ChannelName: d.channelName,
				TaskActive: d.Task.active(), TaskStopped: d.Task.cancelled()}
			if left, ok := secondsUntil(d.AutoSendAt, now); ok {
				wd.SecondsLeft = &left
			}
			out.Drafts = append(out.Drafts, wd)
		}
	}
	if out.Counts, err = ws.store.Counts(); err != nil {
		return out, err
	}
	msgs, err := ws.store.ListMessages()
	if err != nil {
		return out, err
	}
	for _, m := range msgs {
		out.Messages = append(out.Messages, webMessage{Message: m, Plain: plainText(m.Text, users), Place: messagePlace(m), Link: ws.permalink(m)})
	}
	if out.Unread, err = ws.store.UnreadMessages(); err != nil {
		return out, err
	}
	st, err := ws.store.ListenStatus()
	if err != nil {
		return out, err
	}
	label, _ := st.settingsStatus(now)
	out.Listener = webListener{State: st.EffectiveState, Label: label, Detail: st.shownDetail(), Gap: st.gapText(now),
		Grace: (st.EffectiveState == listenStopped || st.EffectiveState == listenDisconnected) && st.inGrace(now)}
	out.Settings, err = ws.settings()
	return out, err
}

func (ws *webServer) settings() (webSettings, error) {
	out := webSettings{Domain: ws.currentDomain()}
	s := ws.store
	var err error
	if out.Language, err = s.Language(); err != nil {
		return out, err
	}
	if out.AutoOpen, err = s.WebAutoOpen(); err != nil {
		return out, err
	}
	if out.NotifyEnabled, out.NotifyInterval, err = s.NotifySettings(); err != nil {
		return out, err
	}
	cfg, err := s.AutosendConfig()
	if err != nil {
		return out, err
	}
	out.AutosendEnabled, out.AutosendDelay, out.Rules = cfg.enabled, cfg.delay, cfg.rules
	if out.Rules == nil {
		out.Rules = []AutosendRule{}
	}
	if out.WakeWords, err = s.WakeWords(); err != nil {
		return out, err
	}
	if out.Theme, err = s.GetState(stateTheme); err != nil {
		return out, err
	}
	mode, err := s.GetState(stateGroupMode)
	if err != nil {
		return out, err
	}
	out.GroupMode = parseGroupMode(mode).name()
	if out.Alerts, err = s.AlertSettings(); err != nil {
		return out, err
	}
	out.Look, err = s.WebLook()
	return out, err
}

func (ws *webServer) handleEdit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Body string `json:"body"`
		Base string `json:"base"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	d, err := ws.store.GetDraft(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		err = errors.New(T("web.gone"))
	}
	if err == nil && strings.TrimSpace(in.Body) == "" {
		err = errors.New(T("web.err.empty"))
	}
	if err == nil {
		d.Body = in.Body
		if d.Status == "skipped" && d.SupersededBy != "" {
			d, err = ws.store.AddEditedCopy(d)
		} else {
			err = ws.explain(d.ID, d.Status, ws.store.UpdateDraftFrom(d, in.Base))
		}
	}
	ws.answer(w, map[string]string{"id": d.ID}, err)
}

func (ws *webServer) handleDraftAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Base     string `json:"base"`
		Channel  string `json:"channel"`
		ThreadTS string `json:"thread_ts"`
		Note     string `json:"note"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	before, _ := ws.store.GetDraft(id) // a missing draft is the action's error
	var err error
	switch action := r.PathValue("action"); action {
	case "send":
		_, err = ws.store.SendDraftShowing(id, shownDraft{in.Base, in.Channel, in.ThreadTS})
	case "hold":
		var found bool
		if found, _, err = ws.store.CancelAutoSend(id); err == nil && !found {
			err = fmt.Errorf("%w: %s", errDraftNotPending, id)
		}
	case "skip":
		err = ws.store.MarkSkipped(id)
	case "release":
		err = ws.store.ReleaseSending(id)
	case "task":
		_, err = ws.store.AddTask(id, strings.TrimSpace(in.Note))
	case "cancel-task":
		var d Draft
		if d, err = ws.store.GetDraft(id); err == nil {
			if !d.Task.active() {
				err = fmt.Errorf("no task in progress for draft %s", id)
			} else {
				_, err = ws.store.CancelTask(d.Task.ID)
			}
		}
	default:
		writeError(w, http.StatusNotFound, fmt.Errorf("unknown action %q", action))
		return
	}
	ws.answer(w, struct{}{}, ws.explain(id, before.Status, err))
}

// explain puts err in the page's language when the draft had left Pending: status is the one it had before the change.
func (ws *webServer) explain(id, status string, err error) error {
	if err == nil {
		return nil
	}
	notPending := errors.Is(err, errDraftNotPending) || errors.Is(err, errTaskDraftNotPending)
	if notPending {
		// It may have left between the two reads.
		if d, e := ws.store.GetDraft(id); e == nil {
			status = d.Status
		}
	}
	switch {
	case status == "sending":
		return errors.New(T("web.err.sending"))
	case notPending || status == "sent" || status == "skipped":
		return errors.New(T("web.err.notPending"))
	}
	return err
}

// handleSettings changes the settings present in the body and answers with all of them.
func (ws *webServer) handleSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Language        *string         `json:"language"`
		AutoOpen        *bool           `json:"auto_open"`
		NotifyEnabled   *bool           `json:"notify_enabled"`
		NotifyInterval  *int            `json:"notify_interval"`
		AutosendEnabled *bool           `json:"autosend_enabled"`
		AutosendDelay   *int            `json:"autosend_delay"`
		Theme           *string         `json:"theme"`
		GroupMode       *string         `json:"group_mode"`
		Alerts          json.RawMessage `json:"alerts"` // the alertSettings fields to change
		Appearance      *string         `json:"appearance"`
		Accent          *string         `json:"accent"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	s := ws.store
	var changes countdownChanges
	var err error
	set := func(present bool, save func() error) {
		if present && err == nil {
			err = save()
		}
	}
	set(in.Language != nil, func() error { return s.SetLanguage(*in.Language) })
	set(in.AutoOpen != nil, func() error {
		if *in.AutoOpen {
			return s.SetState(stateWebAutoOpen, "")
		}
		return s.SetState(stateWebAutoOpen, "off")
	})
	set(in.NotifyEnabled != nil, func() error { return s.SetNotifyEnabled(*in.NotifyEnabled) })
	set(in.NotifyInterval != nil, func() error { return s.SetNotifyEvery(*in.NotifyInterval) })
	set(in.AutosendEnabled != nil, func() (err error) {
		changes, err = s.SetAutosendEnabled(*in.AutosendEnabled)
		return err
	})
	set(in.AutosendDelay != nil, func() error { return s.SetAutosendDelay(*in.AutosendDelay) })
	set(in.Theme != nil, func() error {
		if *in.Theme != "" && themeIndex(*in.Theme) < 0 {
			return fmt.Errorf("unknown theme %q", *in.Theme)
		}
		return s.SetState(stateTheme, *in.Theme)
	})
	set(in.GroupMode != nil, func() error {
		if !slices.Contains(groupModeNames, *in.GroupMode) {
			return fmt.Errorf("unknown grouping %q", *in.GroupMode)
		}
		return s.SetState(stateGroupMode, *in.GroupMode)
	})
	set(in.Appearance != nil, func() error { return s.SetWebAppearance(*in.Appearance) })
	set(in.Accent != nil, func() error { return s.SetWebAccent(*in.Accent) })
	set(in.Alerts != nil, func() error { return ws.patchAlerts(in.Alerts) })
	_ = applyStoredLanguage(s)
	ws.answer(w, map[string]string{"note": changes.note(mustDelay(s))}, err)
}

// patchAlerts changes only the alert settings present in patch, so two quick changes never undo each other.
func (ws *webServer) patchAlerts(patch json.RawMessage) error {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	a, err := ws.store.AlertSettings()
	if err != nil {
		return err
	}
	saved, err := json.Marshal(a)
	if err != nil {
		return err
	}
	// Merged as raw fields: decoding a list into the saved one would keep parts of its old entries.
	fields := map[string]json.RawMessage{}
	for _, raw := range [][]byte{saved, patch} {
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
	}
	merged, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	a = alertSettings{}
	dec := json.NewDecoder(bytes.NewReader(merged))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return err
	}
	// The page reads both as lists.
	if a.People == nil {
		a.People = []alertPerson{}
	}
	if a.Days == nil {
		a.Days = []int{}
	}
	return ws.store.SetAlertSettings(a)
}

func (ws *webServer) handleRules(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind   string `json:"kind"`
		Target string `json:"target"`
		Label  string `json:"label"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var changes countdownChanges
	var err error
	if r.Method == http.MethodDelete {
		changes, err = ws.store.RemoveAutosendRule(in.Kind, in.Target)
	} else {
		changes, err = ws.store.AddAutosendRule(in.Kind, in.Target, in.Label)
	}
	ws.answer(w, map[string]string{"note": changes.note(mustDelay(ws.store))}, err)
}

func (ws *webServer) handleWake(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Word string `json:"word"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var err error
	if r.Method == http.MethodDelete {
		err = ws.store.RemoveWakeWord(in.Word)
	} else {
		err = ws.store.AddWakeWord(strings.TrimSpace(in.Word))
	}
	ws.answer(w, struct{}{}, err)
}

func (ws *webServer) handleRead(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs  []int64 `json:"ids"`
		Read bool    `json:"read"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	ws.answer(w, struct{}{}, ws.store.SetMessagesRead(in.Read, in.IDs...))
}

type directoryEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type directoryCache struct {
	entries []directoryEntry
	at      time.Time
}

// loadDirectory lists the workspace's people or channels, asking Slack at most every directoryMaxAge.
func (ws *webServer) loadDirectory(kind string) ([]directoryEntry, error) {
	ws.mu.Lock()
	cached, ok := ws.directory[kind]
	ws.mu.Unlock()
	if ok && time.Since(cached.at) < directoryMaxAge {
		return cached.entries, nil
	}
	var entries []directoryEntry
	if kind == "user" {
		var users []slackUser
		if err := runSlackctlJSON(&users, "user", "list", "--limit", strconv.Itoa(directoryUserList)); err != nil {
			return nil, err
		}
		for _, u := range users {
			entries = append(entries, directoryEntry{ID: u.ID, Name: u.label()})
		}
	} else {
		names, err := listChannelNames()
		if err != nil {
			return nil, err
		}
		if err := ws.store.SetChannelNames(names); err != nil {
			return nil, err
		}
		for id, name := range names {
			entries = append(entries, directoryEntry{ID: id, Name: "#" + name})
		}
	}
	slices.SortFunc(entries, func(a, b directoryEntry) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	ws.mu.Lock()
	ws.directory[kind] = directoryCache{entries: entries, at: time.Now()}
	ws.mu.Unlock()
	return entries, nil
}

func (ws *webServer) handleDirectory(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if kind != "user" && kind != "channel" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("unknown kind %q", kind))
		return
	}
	entries, err := ws.loadDirectory(kind)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	found := []directoryEntry{}
	for _, e := range entries {
		if strings.Contains(strings.ToLower(e.Name), q) || strings.EqualFold(e.ID, q) {
			if found = append(found, e); len(found) == directoryResults {
				break
			}
		}
	}
	writeJSON(w, found)
}

// loadWorkspace asks slackctl once for the workspace URL that message links start with.
func (ws *webServer) loadWorkspace() {
	var auth struct {
		URL    string `json:"url"`
		TeamID string `json:"team_id"`
	}
	if err := runSlackctlJSON(&auth, "auth", "test"); err != nil {
		return
	}
	u, err := url.Parse(auth.URL)
	if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Host, ".slack.com") {
		return
	}
	ws.mu.Lock()
	ws.workspace, ws.team = "https://"+u.Host, auth.TeamID
	ws.mu.Unlock()
}

// permalink links to the message in Slack; empty while the workspace is unknown.
func (ws *webServer) permalink(m Message) string {
	ws.mu.Lock()
	base := ws.workspace
	ws.mu.Unlock()
	if base == "" {
		return ""
	}
	link := base + "/archives/" + m.Channel + "/p" + strings.ReplaceAll(m.TS, ".", "")
	if m.ThreadTS != "" && m.ThreadTS != m.TS {
		link += "?thread_ts=" + m.ThreadTS + "&cid=" + m.Channel
	}
	return link
}

// appLink opens the message in the Slack app, without a browser tab; empty while the workspace is unknown.
func (ws *webServer) appLink(m Message) string {
	ws.mu.Lock()
	team := ws.team
	ws.mu.Unlock()
	if team == "" {
		return ""
	}
	q := url.Values{"team": {team}, "id": {m.Channel}, "message": {m.TS}}
	if m.ThreadTS != "" && m.ThreadTS != m.TS {
		q.Set("thread_ts", m.ThreadTS)
	}
	return "slack://channel?" + q.Encode()
}

type localRules struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	Text   string `json:"text"`
}

// readLocalRules reads the user's local.md; before one exists it offers the skill's example.
func (ws *webServer) readLocalRules() (localRules, error) {
	out := localRules{Path: filepath.Join(ws.root, localRulesFile)}
	raw, err := os.ReadFile(out.Path)
	if err == nil {
		out.Exists, out.Text = true, string(raw)
		return out, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	if ws.scripts != "" {
		if raw, err := os.ReadFile(filepath.Join(ws.scripts, "..", "local.example.md")); err == nil {
			out.Text = string(raw)
		}
	}
	return out, nil
}

func (ws *webServer) handleLocalRules(w http.ResponseWriter, _ *http.Request) {
	out, err := ws.readLocalRules()
	ws.answer(w, out, err)
}

func (ws *webServer) handleSaveLocalRules(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
		Base string `json:"base"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	ws.answer(w, struct{}{}, ws.saveLocalRules(in.Text, in.Base))
}

func (ws *webServer) saveLocalRules(text, base string) error {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	cur, err := ws.readLocalRules()
	if err != nil {
		return err
	}
	if cur.Text != base {
		return errChangedMeanwhile
	}
	if _, err := os.Lstat(cur.Path); errors.Is(err, os.ErrNotExist) {
		return writeFileAtomic(cur.Path, []byte(text))
	}
	// A local.md kept elsewhere and linked here stays a link, a broken one included, and keeps its permissions.
	path, err := filepath.EvalSymlinks(cur.Path)
	if err != nil {
		return err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, []byte(text)); err != nil {
		return err
	}
	return os.Chmod(path, fi.Mode().Perm())
}
