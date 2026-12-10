package main

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

const sampleDraftMD = `---
id: 20261209-9-daily-standup
to: Stand-up thread (Alice mentioned you)
channel: C0000000001
thread_ts: 1796781607.034699
source: https://example.slack.com/archives/C0000000001/p1796781607034699
created: 2026-12-09 18:15
---

## Context

Alice mentioned 11 people, including you, in the stand-up thread.

## Evidence

- abc1234 feat(portfolio)

## Draft

• 【Portfolio】 v2 is done, endpoint ` + "`/v1/orders/preview`" + ` checked
• **Second point**: fixed line wrapping

_:melting_face: drafted by Claude_
<!-- sent_at: 2026-12-09 18:16:37 ts: 1796811397.314539 -->
`

func TestParseAndRenderMarkdownRoundTrip(t *testing.T) {
	d := parseMarkdownDraft("/tmp/sent/20261209-9-daily-standup.md", "sent", time.Unix(100, 0), sampleDraftMD)
	if d.Seq != 9 {
		t.Fatalf("expected seq=9, got %d", d.Seq)
	}
	if d.Topic != "daily-standup" {
		t.Fatalf("unexpected topic: %q", d.Topic)
	}
	if d.SentTS != "1796811397.314539" || d.SentAt != "2026-12-09 18:16:37" {
		t.Fatalf("unexpected sent metadata: %q / %q", d.SentAt, d.SentTS)
	}
	if !strings.HasPrefix(d.Body, "• 【Portfolio】") || !strings.HasSuffix(d.Body, "_:melting_face: drafted by Claude_") {
		t.Fatalf("unexpected parsed body: %q", d.Body)
	}

	rendered := d.RenderMarkdown()
	reparsed := parseMarkdownDraft("", "sent", time.Unix(100, 0), rendered)
	if reparsed.Body != d.Body || reparsed.Context != d.Context || reparsed.Evidence != d.Evidence {
		t.Fatalf("roundtrip mismatch:\norig=%+v\nre=%+v", d, reparsed)
	}
}

func TestStoreCRUDAndSeq(t *testing.T) {
	// Seq increments per day, so fixture IDs use today's date for "new drafts continue numbering" to hold.
	day := time.Now().Format("20060102")
	fixture := strings.ReplaceAll(sampleDraftMD, "20261209", day)

	root := t.TempDir()
	store, err := openStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	pending := parseMarkdownDraft("", "pending", time.Now(), strings.ReplaceAll(fixture, day+"-9-daily-standup", day+"-1-alice-api"))
	if _, err := store.AddDraft(pending); err != nil {
		t.Fatal(err)
	}
	sent := parseMarkdownDraft("", "sent", time.Now(), fixture)
	if _, err := store.AddDraft(sent); err != nil {
		t.Fatal(err)
	}
	if cur, _ := store.GetCurrentID(); cur != day+"-1-alice-api" {
		t.Fatalf("expected first pending draft as current id, got %q", cur)
	}

	// Adding a new draft today increments seq beyond 9.
	added, err := store.AddDraft(Draft{
		Topic: "new-check",
		Body:  "new draft body",
		Meta:  DraftMeta{To: "Bob", Channel: "D123"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if added.Seq != 10 {
		t.Fatalf("expected seq=10, got %d (id=%s)", added.Seq, added.ID)
	}

	counts, err := store.Counts()
	if err != nil {
		t.Fatal(err)
	}
	if counts.Pending != 2 || counts.Sent != 1 || counts.Skipped != 0 {
		t.Fatalf("unexpected counts: %+v", counts)
	}
}

func TestFitLineAndWrapNarrowWidth(t *testing.T) {
	const width = 40
	// CJK text below is intentional: it exercises wide-character width and wrapping.
	line := " › ● 1  项目讨论串（有人 @ 了你） · project-thread-very-long-topic"
	fitted := fitLine(line, width)
	if w := ansi.StringWidth(fitted); w > width {
		t.Fatalf("fitLine exceeded width %d: got %d (%q)", width, w, fitted)
	}

	formatted := formatDraftBody("• 【模块】一段很长的中文内容https://example.com/very/long/url/without/spaces/for/narrow/pane", width)
	for _, l := range strings.Split(formatted, "\n") {
		if w := ansi.StringWidth(l); w > width {
			t.Fatalf("formatted body line exceeded width %d: got %d (%q)", width, w, l)
		}
	}
}

func TestModelSQLiteNavigationSkipTabsAndHelp(t *testing.T) {
	root := t.TempDir()
	store, err := openStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	d1, err := store.AddDraft(Draft{
		Topic: "alice-api",
		Body:  "first body",
		Meta:  DraftMeta{To: "Alice", Channel: "D001"},
	})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := store.AddDraft(Draft{
		Topic: "bob-ui",
		Body:  "second body",
		Meta:  DraftMeta{To: "Bob", Channel: "D002"},
	})
	if err != nil {
		t.Fatal(err)
	}

	m := newModel(store, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 52, Height: 30})
	m = updated.(model)

	if len(m.drafts) != 2 || m.selectedID != d1.ID {
		t.Fatalf("expected 2 drafts with %s selected, got %d / %s", d1.ID, len(m.drafts), m.selectedID)
	}

	// Move down -> updates SQLite current_draft_id.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = updated.(model)
	if cur, _ := store.GetCurrentID(); cur != d2.ID {
		t.Fatalf("expected current_draft_id=%s, got %s", d2.ID, cur)
	}

	// Skip second draft -> moves to skipped status in SQLite.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = updated.(model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = updated.(model)

	got2, _ := store.GetDraft(d2.ID)
	if got2.Status != "skipped" {
		t.Fatalf("expected status=skipped, got %s", got2.Status)
	}
	if len(m.drafts) != 1 || m.selectedID != d1.ID {
		t.Fatalf("expected %s remaining, got %d (%s)", d1.ID, len(m.drafts), m.selectedID)
	}

	// Edit roundtrip via temp markdown file.
	tmp, err := writeTempDraftMarkdown(d1)
	if err != nil {
		t.Fatal(err)
	}
	origRaw, _ := os.ReadFile(tmp)
	editedRaw := strings.ReplaceAll(string(origRaw), "first body", "first body, edited")
	if err := os.WriteFile(tmp, []byte(editedRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	updated, _ = m.Update(execFinishedMsg{action: "edit", draftID: d1.ID, tempFile: tmp})
	m = updated.(model)
	afterEdit, _ := store.GetDraft(d1.ID)
	if afterEdit.Body != "first body, edited" {
		t.Fatalf("expected updated body in SQLite, got %q", afterEdit.Body)
	}

	// Check exact height & width across sizes and help screen.
	for _, sz := range []struct{ w, h int }{{52, 30}, {48, 20}, {44, 14}} {
		u, _ := m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		mm := u.(model)
		view := mm.View()
		lines := strings.Split(view, "\n")
		if len(lines) != sz.h {
			t.Fatalf("size %dx%d: expected %d lines, got %d", sz.w, sz.h, sz.h, len(lines))
		}
		for idx, l := range lines {
			if lw := ansi.StringWidth(l); lw > sz.w {
				t.Fatalf("size %dx%d line %d exceeded width: %d > %d", sz.w, sz.h, idx+1, lw, sz.w)
			}
		}
	}

	// '?' opens shortcuts screen, Esc closes it.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	m = updated.(model)
	helpView := m.View()
	if !strings.Contains(helpView, "Shortcuts") || !strings.Contains(helpView, "Draft actions") {
		t.Fatalf("missing help content:\n%s", helpView)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(model)
	if m.showHelp {
		t.Fatalf("expected showHelp=false after Esc")
	}

	// Tab twice to skipped -> 1 item, read-only guard.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(model)
	if m.activeBox != boxSkipped || len(m.drafts) != 1 {
		t.Fatalf("expected skipped box with 1 item, got %v / %d", m.activeBox, len(m.drafts))
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = updated.(model)
	if !strings.Contains(m.status, "read-only") {
		t.Fatalf("expected read-only warning, got %q", m.status)
	}
}

func TestWatcherDetectsSQLiteWrite(t *testing.T) {
	root := t.TempDir()
	store, err := openStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	w, ch, err := startWatcher(root)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	// Drain any initial event from openStore.
	time.Sleep(100 * time.Millisecond)
	for len(ch) > 0 {
		<-ch
	}

	if _, err := store.AddDraft(Draft{
		Topic: "watch",
		Body:  "watch body",
		Meta:  DraftMeta{To: "Watch", Channel: "D999"},
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-ch:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for fsnotify event on SQLite write")
	}
}

func TestDraftBodyRendersSlackMrkdwn(t *testing.T) {
	body := "with *bold* and _italic_, plus ~struck~ and :white_check_mark: :thumbsup::skin-tone-3:\n" +
		"• code `snake_case_name` stays raw, URL https://x.com/a_b_c unchanged, custom :team-custom-emoji: kept\n" +
		"\n" +
		"_:melting_face: drafted by Claude_"
	plain := ansi.Strip(formatDraftBody(body, 200))
	for _, want := range []string{
		"with bold and italic, plus struck and ✅ 👍",
		"snake_case_name",
		"https://x.com/a_b_c",
		":team-custom-emoji:",
		"🫠 drafted by Claude",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("rendered body missing %q:\n%s", want, plain)
		}
	}
	for _, bad := range []string{"*bold*", "_italic_", "~struck~", ":melting_face:", "_🫠"} {
		if strings.Contains(plain, bad) {
			t.Fatalf("rendered body still shows raw mrkdwn %q:\n%s", bad, plain)
		}
	}
}
