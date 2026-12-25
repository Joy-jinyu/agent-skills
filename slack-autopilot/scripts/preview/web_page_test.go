package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestWebSendsOnlyWhereThePageShowed: the draft moved to another conversation after the page showed it.
func TestWebSendsOnlyWhereThePageShowed(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	fakeSlackctl(t, `echo "$@" >>`+log+`; echo '{"ok":true,"ts":"1.2"}'`)
	w := newWebTest(t)
	d := w.draft("hello")
	shown := map[string]string{"base": "hello", "channel": "D0000000001"}
	posted := func() int {
		raw, _ := os.ReadFile(log)
		return strings.Count(string(raw), "message send")
	}
	for _, to := range []DraftMeta{{Channel: "C0000000001"}, {Channel: "D0000000001", ThreadTS: "100.1"}} {
		d.Meta.Channel, d.Meta.ThreadTS = to.Channel, to.ThreadTS
		if err := w.store.UpdateDraft(d); err != nil {
			t.Fatal(err)
		}
		w.call("POST", "drafts/"+d.ID+"/send", shown, 409)
		if n, c := posted(), w.state().Counts; n != 0 || c.Pending != 1 {
			t.Fatalf("moved to %+v: posted %d times, counts %+v", to, n, c)
		}
	}
	w.call("POST", "drafts/"+d.ID+"/send", map[string]string{"base": "hello", "channel": "D0000000001", "thread_ts": "100.1"}, 200)
	if n := posted(); n != 1 {
		t.Fatalf("posted %d times", n)
	}
}

func TestWebAlertPatchesMerge(t *testing.T) {
	w := newWebTest(t)
	patch := func(alerts string, want int) {
		t.Helper()
		w.call("PUT", "settings", json.RawMessage(`{"alerts":`+alerts+`}`), want)
	}
	patch(`{"people":[{"id":"U0000000001","name":"Alice"}],"from":"08:00"}`, 200)
	patch(`{"dm":false}`, 200)
	patch(`{"days":[6]}`, 200)
	patch(`{"people":[{"id":"U0000000002"}]}`, 200)
	patch(`{"mention":false,"surprise":true}`, 409)
	patch(`{"mention":false,"style":"loud"}`, 409)
	patch(`{"scheduled":true,"days":[]}`, 409)
	got, err := w.store.AlertSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.DM || !got.Mention || got.Scheduled || got.From != "08:00" || !slices.Equal(got.Days, []int{6}) ||
		!slices.Equal(got.People, []alertPerson{{ID: "U0000000002"}}) {
		t.Fatalf("merged settings: %+v", got)
	}
	patch(`{"people":null}`, 200)
	if out := w.call("GET", "state", nil, 200); !strings.Contains(out, `"people":[]`) {
		t.Fatalf("people is not a list: %s", out)
	}
}

func TestWebWritesNeedTheToken(t *testing.T) {
	w := newWebTest(t)
	d := w.draft("hello")
	for _, c := range [][2]string{
		{"PUT", "drafts/" + d.ID}, {"DELETE", "drafts/" + d.ID}, {"POST", "drafts/" + d.ID + "/send"}, {"POST", "drafts/" + d.ID + "/skip"},
		{"PUT", "settings"}, {"PUT", "local-rules"}, {"POST", "messages/read"}, {"DELETE", "messages"}, {"POST", "rules"},
		{"DELETE", "rules"}, {"POST", "wake"}, {"DELETE", "wake"}, {"DELETE", "data"}, {"POST", "alerts/test"}, {"PUT", "domain"},
	} {
		for _, token := range []string{"", "wrong"} {
			if rec := w.request(c[0], "/api/"+c[1], `{}`, token, "127.0.0.1:1234"); rec.Code != 401 {
				t.Errorf("%s %s with token %q: status %d", c[0], c[1], token, rec.Code)
			}
		}
	}
	if c := w.state().Counts; c.Pending != 1 {
		t.Fatalf("counts: %+v", c)
	}
}

func TestWebEditOfADeletedDraftIsRefused(t *testing.T) {
	w := newWebTest(t)
	out := w.call("PUT", "drafts/gone", map[string]string{"base": "a", "body": "b"}, 409)
	if !strings.Contains(out, T("web.gone")) {
		t.Fatalf("answer: %s", out)
	}
}

func TestWebMarksManyMessagesRead(t *testing.T) {
	w := newWebTest(t)
	ids := make([]int64, 20000)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	w.call("POST", "messages/read", map[string]any{"ids": ids, "read": true}, 200)
}

// TestWebLocalRulesKeepTheFile: a linked local.md stays a link and keeps its permissions, and a broken link is not
// replaced by a file.
func TestWebLocalRulesKeepTheFile(t *testing.T) {
	w := newWebTest(t)
	link, target := filepath.Join(w.store.root, localRulesFile), filepath.Join(t.TempDir(), "rules.md")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	w.call("PUT", "local-rules", map[string]string{"base": "", "text": "mine"}, 409)
	if err := os.WriteFile(target, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.call("PUT", "local-rules", map[string]string{"base": "old", "text": "mine"}, 200)
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link is gone: %v %v", fi, err)
	}
	raw, _ := os.ReadFile(target)
	if fi, err := os.Stat(target); err != nil || fi.Mode().Perm() != 0o644 || string(raw) != "mine" {
		t.Fatalf("target: %v %v %q", fi, err, raw)
	}
}
