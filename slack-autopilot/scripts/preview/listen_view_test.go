package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// listenCase sets up one listener state relative to now. Every time sits 30 s past a whole minute (or well inside
// a range), so what the console shows cannot change between rendering and checking.
type listenCase struct {
	name  string
	tag   string // header tag key; "" for none
	apply func(t *testing.T, store *Store, live int, now time.Time)
}

const longCause = "rtm.connect failed: Post https://example.invalid/api/rtm.connect: dial tcp: lookup example.invalid " +
	"on 192.0.2.1:53: read udp 192.0.2.2:5353->192.0.2.1:53: i/o timeout after several attempts, giving up on this " +
	"round and backing off before the next attempt; the resolver kept answering with SERVFAIL for every query"

var listenCases = []listenCase{
	{"connected", "", func(t *testing.T, s *Store, live int, now time.Time) {
		setListen(t, s, listenConnected, "", live, now.Add(-time.Hour))
		setListen(t, s, listenDisconnected, "connection closed: EOF", live, now.Add(-20*time.Minute))
		setListen(t, s, listenConnected, "", live, now.Add(-14*time.Minute-30*time.Second))
	}},
	{"reconnecting", "header.listenReconnecting", func(t *testing.T, s *Store, live int, now time.Time) {
		setListen(t, s, listenConnected, "", live, now.Add(-time.Hour))
		setListen(t, s, listenDisconnected, "connection closed: EOF", live, now.Add(-30*time.Second))
	}},
	{"offline 3 min", "header.listenDown", func(t *testing.T, s *Store, live int, now time.Time) {
		setListen(t, s, listenConnected, "", live, now.Add(-time.Hour))
		setListen(t, s, listenDisconnected, "connection closed: EOF", live, now.Add(-3*time.Minute-30*time.Second))
	}},
	{"offline 2 h", "header.listenDown", func(t *testing.T, s *Store, live int, now time.Time) {
		setListen(t, s, listenConnected, "", live, now.Add(-3*time.Hour))
		setListen(t, s, listenDisconnected, "connection closed: EOF", live, now.Add(-2*time.Hour-30*time.Second))
	}},
	{"stopped", "header.listenStopped", func(t *testing.T, s *Store, live int, now time.Time) {
		setListen(t, s, listenConnected, "", live, now.Add(-time.Hour))
		setListen(t, s, listenStopped, "", live, now.Add(-5*time.Minute))
	}},
	{"failed", "header.listenFailed", func(t *testing.T, s *Store, live int, now time.Time) {
		setListen(t, s, listenConnected, "", live, now.Add(-time.Hour))
		setListen(t, s, listenFailed, longCause, live, now.Add(-5*time.Minute))
	}},
}

func TestListenHeaderGracePeriod(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	down := func(ago time.Duration) listenStatus {
		return listenStatus{EffectiveState: listenDisconnected, Since: utc(now.Add(-ago)), DownSince: utc(now.Add(-ago)),
			downKind: downDrop, downNoticed: utc(now.Add(-ago))}
	}
	for _, c := range []struct {
		ago  time.Duration
		want string
	}{
		{5 * time.Second, ""},
		{30 * time.Second, "⚠ Reconnecting"},
		{3*time.Minute + 30*time.Second, "⚠ Offline 3 min"},
		{2*time.Hour + 5*time.Minute + 30*time.Second, "⚠ Offline 2 h 5 min"},
	} {
		if got := down(c.ago).headerTag(now); got != c.want {
			t.Fatalf("down for %v: tag %q, want %q", c.ago, got, c.want)
		}
	}
	// The outage is counted from down_since, not from since.
	st := listenStatus{EffectiveState: listenDisconnected, Since: utc(now.Add(-15 * time.Second)), DownSince: utc(now.Add(-4 * time.Minute)),
		downKind: downDrop, downNoticed: utc(now.Add(-15 * time.Second))}
	if got := st.headerTag(now); got != "⚠ Offline 4 min" {
		t.Fatalf("tag should count from down_since, got %q", got)
	}
	// A drop noticed 5 s ago hides even an outage that started earlier (the grace counts from when it was written).
	st.downNoticed = utc(now.Add(-5 * time.Second))
	if got := st.headerTag(now); got != "" {
		t.Fatalf("a drop noticed 5 s ago should still be in its grace period, got %q", got)
	}

	// The rendered row, with now injected so a slow run cannot cross the grace period.
	title := styleHeaderTitle.Render(T("header.title"))
	parts := []string{T("header.live"), "Reminders 3 min"}
	connected := headerRow(title, listenStatus{EffectiveState: listenConnected}, parts, now, 80)
	if got := headerRow(title, down(5*time.Second), parts, now, 80); got != connected {
		t.Fatalf("a 5 s blip should render exactly like connected:\n%q\n%q", got, connected)
	}
	if got := ansi.Strip(headerRow(title, down(30*time.Second), parts, now, 80)); !strings.Contains(got, "Slack Review  ⚠ Reconnecting") {
		t.Fatalf("30 s down should show Reconnecting after the title: %q", got)
	}
}

func headerLine(t *testing.T, m model) string {
	t.Helper()
	return strings.SplitN(screen(t, m, m.width, m.height), "\n", 2)[0]
}

// rawHeader is the header row with its styling, for byte comparisons.
func rawHeader(m model) string { return strings.SplitN(m.View(), "\n", 2)[0] }

// TestListenHeaderEveryStateAndLanguage renders the busiest header (an auto-send rule) in every language, state
// and size: the tag follows the title, is never cut, and the right meta is byte-identical to the connected one
// whenever it fits; otherwise whole parts are dropped from its end.
func TestListenHeaderEveryStateAndLanguage(t *testing.T) {
	for _, size := range [][2]int{{86, 54}, {80, 24}, {140, 24}} {
		for _, l := range languages {
			for _, c := range listenCases {
				t.Run(fmt.Sprintf("%dx%d/%s/%s", size[0], size[1], l.code, c.name), func(t *testing.T) {
					store := layoutStore(t)
					useLanguage(t, store, l.code)
					connected := sized(newModel(store, nil), size[0], size[1])
					c.apply(t, store, fakeListener(t), time.Now())
					m := sized(newModel(store, nil), size[0], size[1])
					view := screen(t, m, size[0], size[1])
					header := strings.SplitN(view, "\n", 2)[0]

					parts := []string{T("header.live"), m.notifyLabel()}
					if a := m.autosendLabel(); a != "" {
						parts = append(parts, a)
					}
					full := styleHeaderMeta.Render(strings.Join(parts, " · "))
					if !strings.HasSuffix(rawHeader(connected), full) {
						t.Fatalf("connected header should end with the full meta: %q", rawHeader(connected))
					}
					if size == [2]int{86, 54} && (l.code == "en" || l.code == "zh-Hans") {
						t.Logf("%s %s: %q", l.code, c.name, header)
					}
					if c.tag == "" {
						if strings.Contains(header, "⚠") || rawHeader(m) != rawHeader(connected) {
							t.Fatalf("no tag expected: %q", header)
						}
						return
					}
					tag := m.listen.headerTag(time.Now())
					if !strings.HasPrefix(tag, "⚠ ") || strings.Contains(tag, "Slack") {
						t.Fatalf("tag %q should start with ⚠ and not repeat Slack", tag)
					}
					if !strings.HasPrefix(strings.TrimSpace(header), T("header.title")+"  "+tag) {
						t.Fatalf("tag should follow the title, uncut: %q", header)
					}
					left := ansi.StringWidth(T("header.title") + "  " + tag)
					if left+2+ansi.StringWidth(strings.Join(parts, " · ")) <= innerWidth(size[0]) {
						if !strings.HasSuffix(rawHeader(m), full) {
							t.Fatalf("right meta should not change when the tag appears:\n%q\n%q", rawHeader(m), rawHeader(connected))
						}
					} else {
						kept := 0
						for n := len(parts); n > 0; n-- {
							if strings.HasSuffix(strings.TrimRight(header, " "), strings.Join(parts[:n], " · ")) {
								kept = n
								break
							}
						}
						if kept == len(parts) || (kept == 0 && !strings.HasSuffix(strings.TrimRight(header, " "), tag)) {
							t.Fatalf("meta should lose whole parts from its end when it does not fit: %q", header)
						}
					}
				})
			}
		}
	}
}

func TestListenGapShowsSecondsWithinOneMinute(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 1, 2, 23, 30, 0, 0, loc)
	gap := func(from, to time.Time) (string, string) {
		st := listenStatus{LastGap: &listenGap{From: utc(from), To: utc(to)}}
		return st.gapEnds(now)
	}
	if f, to := gap(time.Date(2026, 1, 2, 23, 26, 5, 0, loc), time.Date(2026, 1, 2, 23, 26, 12, 0, loc)); f != "23:26:05" || to != "23:26:12" {
		t.Fatalf("same-minute gap should carry seconds, got %s–%s", f, to)
	}
	if f, to := gap(time.Date(2026, 1, 2, 23, 20, 5, 0, loc), time.Date(2026, 1, 2, 23, 26, 12, 0, loc)); f != "23:20" || to != "23:26" {
		t.Fatalf("got %s–%s", f, to)
	}
	if f, to := gap(time.Date(2026, 1, 1, 23, 50, 0, 0, loc), time.Date(2026, 1, 2, 0, 10, 0, 0, loc)); f != "01-01 23:50" || to != "00:10" {
		t.Fatalf("an end on another day should carry the date, got %s–%s", f, to)
	}
}

// sectionLines is the listener section as shown: from its heading to the first empty line after it.
func sectionLines(t *testing.T, view string) []string {
	t.Helper()
	lines := strings.Split(view, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == T("settings.listener") {
			out := []string{l}
			for _, n := range lines[i+1:] {
				if strings.TrimSpace(n) == "" || strings.HasPrefix(strings.TrimSpace(n), "─") {
					break
				}
				out = append(out, n)
			}
			return out
		}
	}
	t.Fatalf("no listener section heading on its own line:\n%s", view)
	return nil
}

func TestSettingsListenerSection(t *testing.T) {
	for _, size := range [][2]int{{86, 54}, {80, 24}} {
		for _, l := range languages {
			for _, c := range listenCases {
				t.Run(fmt.Sprintf("%dx%d/%s/%s", size[0], size[1], l.code, c.name), func(t *testing.T) {
					store := newTestStore(t)
					for _, u := range []string{"U0000000001", "U0000000002"} {
						if _, err := store.AddAutosendRule("user", u, "Member "+u[len(u)-1:]); err != nil {
							t.Fatal(err)
						}
					}
					useLanguage(t, store, l.code)
					c.apply(t, store, fakeListener(t), time.Now())
					m := sized(newModel(store, nil), size[0], size[1])
					rows := len(m.settingRows())
					m = press(m, ",") // the section is at the top: readable without moving the cursor
					view := screen(t, m, size[0], size[1])
					section := sectionLines(t, view)
					if size == [2]int{86, 54} && (l.code == "en" || l.code == "zh-Hans") &&
						(c.name == "offline 3 min" || c.name == "failed" || c.name == "connected") {
						t.Logf("%s %s:\n%s", l.code, c.name, strings.Join(section, "\n"))
					}

					// Rows end at the same right edge as the other settings rows.
					if strings.Index(view, T("settings.listener")) > strings.Index(view, T("settings.general")) {
						t.Fatalf("the listener section should come before General:\n%s", view)
					}
					if cur := lineWith(view, "›"); !strings.Contains(cur, T("settings.language")) {
						t.Fatalf("the cursor should start on the first selectable row: %q", cur)
					}
					edge := ansi.StringWidth(strings.TrimRight(lineWith(view, T("settings.theme")), " "))
					now := time.Now()
					value, _ := m.listen.settingsStatus(now)
					status := lineWith(view, T("settings.listenStatus"))
					if !strings.Contains(status, value) || ansi.StringWidth(strings.TrimRight(status, " ")) != edge {
						t.Fatalf("status row %q should hold %q right-aligned at %d", status, value, edge)
					}
					if from, to := m.listen.gapEnds(now); from != "" {
						gap := lineWith(view, T("settings.listenGap"))
						if !strings.HasSuffix(strings.TrimRight(gap, " "), from+"–"+to) || ansi.StringWidth(strings.TrimRight(gap, " ")) != edge {
							t.Fatalf("gap row %q should end with %s–%s at %d", gap, from, to, edge)
						}
					} else if lineWith(view, T("settings.listenGap")) != "" {
						t.Fatal("no gap row without a gap")
					}

					cause := -1
					for i, line := range section {
						if strings.TrimSpace(line) == T("settings.listenCause") {
							cause = i
						}
					}
					wantCause := c.name == "failed" || strings.HasPrefix(c.name, "offline") || c.name == "reconnecting"
					if (cause >= 0) != wantCause {
						t.Fatalf("cause shown=%v, want %v:\n%s", cause >= 0, wantCause, view)
					}
					if cause >= 0 {
						text := section[cause+1:]
						if len(text) < 1 || len(text) > listenCauseLines {
							t.Fatalf("cause should take 1 to %d lines, got %d:\n%s", listenCauseLines, len(text), view)
						}
						if c.name == "failed" && (len(text) != listenCauseLines || !strings.HasSuffix(text[len(text)-1], "…")) {
							t.Fatalf("a long cause should stop at %d lines ending in …:\n%s", listenCauseLines, view)
						}
						for _, line := range text {
							if !strings.HasPrefix(line, strings.Repeat(" ", padX+4)) || line[padX+4] == ' ' {
								t.Fatalf("cause lines are indented 2 past the label column: %q", line)
							}
						}
					}

					// No row of the section ever takes the cursor.
					for i := 0; i < rows; i++ {
						cur := lineWith(screen(t, m, size[0], size[1]), "›")
						for _, label := range []string{T("settings.listenStatus"), T("settings.listenGap"), T("settings.listenCause")} {
							if strings.Contains(cur, label) {
								t.Fatalf("cursor landed on the listener section: %q", cur)
							}
						}
						m = press(m, "j")
					}
				})
			}
		}
	}
}

func TestSettingsHidesDetailWhenStopped(t *testing.T) {
	store := newTestStore(t)
	// A listener that died without its EXIT trap: the stored detail is stale, so it is not shown.
	deadListener(t, store, listenDisconnected, "connection closed: EOF", time.Now())
	m := press(sized(newModel(store, nil), 80, 24), ",")
	view := screen(t, m, 80, 24)
	mustContain(t, view, "stopped", T("settings.listener"), T("settings.listenStopped"))
	if strings.Contains(view, "connection closed") || lineWith(view, T("settings.listenCause")) != "" {
		t.Fatalf("an effectively stopped listener should not show its old detail:\n%s", view)
	}
}

// TestHeaderTagFollowsReload: a dead listener's time of death is unknown, so the console starts the 60 s stop grace
// when it first sees the record dead, then shows Not listening; a live listener connecting clears it on reload.
func TestHeaderTagFollowsReload(t *testing.T) {
	store := newTestStore(t)
	deadListener(t, store, listenConnected, "", time.Now().Add(-time.Hour))
	m := sized(newModel(store, nil), 80, 24)
	if h := headerLine(t, m); strings.Contains(h, "⚠") {
		t.Fatalf("a listener just seen dead is still in its grace period: %q", h)
	}
	m.reloadDrafts(false)
	if h := headerLine(t, m); strings.Contains(h, "⚠") {
		t.Fatalf("reloading must not restart or end the grace on its own: %q", h)
	}
	m.deadSeen = time.Now().Add(-listenStopGrace - time.Second)
	m.reloadDrafts(false)
	mustContain(t, headerLine(t, m), "dead pid", "⚠ Not listening")
	setListen(t, store, listenConnected, "", fakeListener(t), time.Now())
	m.reloadDrafts(false)
	if h := headerLine(t, m); strings.Contains(h, "⚠") {
		t.Fatalf("reload should pick up the new state: %q", h)
	}
}

// TestSettingsStatusMatchesHeaderTag: the Settings status uses the header's word for the same state, without the ⚠.
func TestSettingsStatusMatchesHeaderTag(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	for _, l := range languages {
		setCurrentLanguage(l.code)
		for _, st := range []listenStatus{
			{EffectiveState: listenDisconnected, DownSince: utc(now.Add(-30 * time.Second)), downKind: downDrop, downNoticed: utc(now.Add(-30 * time.Second))},
			{EffectiveState: listenDisconnected, DownSince: utc(now.Add(-3*time.Minute - 30*time.Second)), downKind: downDrop, downNoticed: utc(now.Add(-3 * time.Minute))},
			{EffectiveState: listenStopped, downKind: downStop, downNoticed: utc(now.Add(-5 * time.Minute))},
		} {
			value, _ := st.settingsStatus(now)
			if tag := st.headerTag(now); value != strings.TrimPrefix(tag, "⚠ ") {
				t.Errorf("%s %s: settings %q should match header %q", l.code, st.EffectiveState, value, tag)
			}
		}
	}
	setCurrentLanguage("en")
}

// TestSettingsOfflineLongCauseAt80x24: offline 3 min with a long cause and 2 rules shows the whole listener
// section on opening Settings at 80x24, in every language.
func TestSettingsOfflineLongCauseAt80x24(t *testing.T) {
	for _, l := range languages {
		t.Run(l.code, func(t *testing.T) {
			store := newTestStore(t)
			for _, u := range []string{"U0000000001", "U0000000002"} {
				if _, err := store.AddAutosendRule("user", u, "Member "+u[len(u)-1:]); err != nil {
					t.Fatal(err)
				}
			}
			useLanguage(t, store, l.code)
			live := fakeListener(t)
			now := time.Now()
			setListen(t, store, listenConnected, "", live, now.Add(-time.Hour))
			setListen(t, store, listenDisconnected, longCause, live, now.Add(-3*time.Minute-30*time.Second))
			view := screen(t, press(sized(newModel(store, nil), 80, 24), ","), 80, 24)
			section := sectionLines(t, view)
			value, _ := mustListen(t, store).settingsStatus(now)
			mustContain(t, strings.Join(section, "\n"), "section", T("settings.listenStatus"), value,
				T("settings.listenCause"), "…")
			if l.code == "en" || l.code == "zh-Hans" {
				t.Logf("%s 80x24:\n%s", l.code, view)
			}
		})
	}
}

// TestRenewalDoesNotFlashTheHeader: an outage that begins with a stop (a renewal) stays hidden for 60 s; one that is
// still going after that shows.
func TestRenewalDoesNotFlashTheHeader(t *testing.T) {
	for _, c := range []struct {
		ago     time.Duration
		restart bool
		want    string
	}{
		{40 * time.Second, true, ""},
		{40 * time.Second, false, ""},
		{90 * time.Second, true, "⚠ Offline 1 min"},
		{90 * time.Second, false, "⚠ Not listening"},
	} {
		store := newTestStore(t)
		now := time.Now()
		old := fakeListener(t)
		setListen(t, store, listenConnected, "", old, now.Add(-time.Hour))
		setListen(t, store, listenStopped, "", old, now.Add(-c.ago))
		if c.restart {
			setListen(t, store, listenDisconnected, "starting", fakeListener(t), now.Add(-c.ago+5*time.Second))
		}
		if got := mustListen(t, store).headerTag(now); got != c.want {
			t.Fatalf("renewal %v ago (restarted %v): tag %q, want %q", c.ago, c.restart, got, c.want)
		}
	}
}

func TestListenGapShowsTheDateOnce(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 1, 2, 9, 0, 0, 0, loc)
	st := listenStatus{LastGap: &listenGap{From: utc(time.Date(2026, 1, 1, 23, 20, 0, 0, loc)), To: utc(time.Date(2026, 1, 1, 23, 26, 0, 0, loc))}}
	if f, to := st.gapEnds(now); f != "01-01 23:20" || to != "23:26" {
		t.Fatalf("a gap on an earlier day should show its date once, got %s–%s", f, to)
	}
}

// TestSettingsWindowNeverStartsInsideTheListenerSection walks the cursor over every row at 80x24 with 0, 2 and 12
// rules and a long cause: the first line under the page title is the listener heading or not part of the section at all.
func TestSettingsWindowNeverStartsInsideTheListenerSection(t *testing.T) {
	for _, l := range languages {
		for _, rules := range []int{0, 2, 12} {
			testSettingsWindowStart(t, l.code, rules)
		}
	}
}

func testSettingsWindowStart(t *testing.T, code string, rules int) {
	t.Run(fmt.Sprintf("%s/%d rules", code, rules), func(t *testing.T) {
		l := languages[languageIndex(code)]
		{
			store := newTestStore(t)
			for i := 1; i <= rules; i++ {
				if _, err := store.AddAutosendRule("user", fmt.Sprintf("U%010d", i), fmt.Sprintf("Member %d", i)); err != nil {
					t.Fatal(err)
				}
			}
			useLanguage(t, store, l.code)
			live := fakeListener(t)
			now := time.Now()
			setListen(t, store, listenConnected, "", live, now.Add(-time.Hour))
			setListen(t, store, listenDisconnected, longCause, live, now.Add(-3*time.Minute))
			m := press(sized(newModel(store, nil), 80, 24), ",")
			section := []string{T("settings.listenStatus"), T("settings.listenGap"), T("settings.listenCause"), "rtm.connect", "example.invalid", "192.0.2"}
			for i := 0; i < len(m.settingRows()); i++ {
				view := screen(t, m, 80, 24)
				first := strings.Split(view, "\n")[5] // header, tabs, rule, page title, blank
				if strings.TrimSpace(first) != T("settings.listener") {
					for _, frag := range section {
						if strings.Contains(first, frag) {
							t.Fatalf("row %d: the window starts inside the listener section: %q\n%s", i, first, view)
						}
					}
				}
				m = press(m, "j")
			}
		}
	})
}
