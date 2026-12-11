package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNotifyCardSplitsWhoWhatAndDraft(t *testing.T) {
	store := newTestStore(t)
	d, err := store.AddDraft(Draft{Topic: "release-check", Body: "\n  Yes, it ships today.\nSecond line", Meta: DraftMeta{To: "Carol", Channel: dmID, ThreadTS: "1.2"}})
	if err != nil {
		t.Fatal(err)
	}
	useLanguage(t, store, "zh-Hans")
	out, code := captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"card", "new", d.ID, "Carol"}) })
	var c notifyCard
	if code != 0 || json.Unmarshal([]byte(out), &c) != nil {
		t.Fatalf("exit %d, output %q", code, out)
	}
	if c.Title != "Carol · 私聊 · 讨论串" || c.Subtitle != "新草稿待审核" || c.Body != "release-check\nYes, it ships today." {
		t.Fatalf("card = %+v", c)
	}
}

func TestNotifyCardWithoutDraftKeepsTheAlert(t *testing.T) {
	store := newTestStore(t)
	out, code := captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"card", "failed", "20260101-1-x", "Dana"}) })
	var c notifyCard
	if code != 0 || json.Unmarshal([]byte(out), &c) != nil || c.Title != "Dana" || c.Body != "20260101-1-x" || c.Subtitle == "" {
		t.Fatalf("exit %d, card %+v", code, c)
	}
	if _, code := captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"card", "title", "x"}) }); code != 2 {
		t.Fatalf("card title should be a usage error, got %d", code)
	}
}

func TestNotifyCardClipsLongReplies(t *testing.T) {
	long := strings.Repeat("长", 200)
	if got := []rune(clipRunes(long, cardPreviewRunes)); len(got) != cardPreviewRunes || got[len(got)-1] != '…' {
		t.Fatalf("clip gave %d runes", len(got))
	}
}
