package main

import (
	"strings"
	"testing"
)

// taskSizes are the console sizes the task screens are checked at, each with the language checked there.
var taskSizes = []struct {
	lang string
	w, h int
}{{"zh-Hans", 86, 54}, {"en", 80, 24}}

func TestTaskKeyHandsTheDraftToTheAgent(t *testing.T) {
	for _, sz := range taskSizes {
		t.Run(sz.lang, func(t *testing.T) {
			store := newTestStore(t)
			d := taskDraft(t, store)
			useLanguage(t, store, sz.lang)
			m := sized(newModel(store, nil), sz.w, sz.h)

			m = press(m, "t")
			mustHaveLine(t, screen(t, m, sz.w, sz.h), "input open", T("footer.taskInput")+"▏")
			m = press(m, "改成", " ", "蓝色")
			view := screen(t, m, sz.w, sz.h)
			mustHaveLine(t, view, "typing", T("footer.taskInput")+"改成 蓝色▏")
			m = press(m, "enter")

			tasks, err := store.ListTasks("all")
			if err != nil || len(tasks) != 1 || tasks[0].DraftID != d.ID || tasks[0].Note != "改成 蓝色" || tasks[0].Status != taskQueued {
				t.Fatalf("enter should queue one task with the note, got %+v %v", tasks, err)
			}
			view = screen(t, m, sz.w, sz.h)
			mustContain(t, view, "row mark", "Carol  ⏳ "+T("badge.taskQueued"))
			mustHaveLine(t, view, "after submit", "✓ "+T("status.taskQueued"), "⏳ "+T("badge.taskQueued")+" · 改成 蓝色")

			// The agent claims it: the row and the body follow on the next reload.
			if _, err := store.ClaimTask(tasks[0].ID, ""); err != nil {
				t.Fatal(err)
			}
			m = press(m, "r")
			view = screen(t, m, sz.w, sz.h)
			mustContain(t, view, "running mark", "Carol  ⏳ "+T("badge.taskRunning"))
			mustHaveLine(t, view, "running body", "⏳ "+T("badge.taskRunning")+" · 改成 蓝色")

			// t again asks to cancel the task (an agent session that died leaves it running); other keys keep it.
			m = press(m, "t")
			if m.taskInput {
				t.Fatal("t on a draft whose task is in progress must not open the input")
			}
			mustContain(t, screen(t, m, sz.w, sz.h), "cancel prompt", T("confirm.cancelTask"), "⏳ "+T("badge.taskRunning")+" · 改成 蓝色")
			m = press(m, "n")
			mustHaveLine(t, screen(t, m, sz.w, sz.h), "kept", T("status.taskKept"))
			if got, _ := store.GetTask(tasks[0].ID); got.Status != taskRunning {
				t.Fatalf("declining keeps the task, got %s", got.Status)
			}
			m = press(m, "t", "y")
			if got, _ := store.GetTask(tasks[0].ID); got.Status != taskFailed || got.Summary != taskCancelledSummary {
				t.Fatalf("y cancels the task, got %+v", got)
			}
			view = screen(t, m, sz.w, sz.h)
			mustHaveLine(t, view, "cancelled", "✓ "+T("status.taskCancelled"), "✕ "+T("body.taskCancelled"))
			if strings.Contains(view, "⏳") {
				t.Fatalf("no in-progress mark after cancelling:\n%s", view)
			}
			// The draft is free for a new task.
			m = press(m, "t")
			if !m.taskInput {
				t.Fatal("after cancelling, t opens the input again")
			}
		})
	}
}

// TestOneLineRowKeepsTheMarks: below 22 rows each draft is one line; a long name and topic give way to the marks.
func TestOneLineRowKeepsTheMarks(t *testing.T) {
	for _, sz := range []struct {
		lang string
		w, h int
	}{{"zh-Hans", 80, 20}, {"en", 80, 20}, {"ja", 60, 20}} {
		store := newTestStore(t)
		useLanguage(t, store, sz.lang)
		if _, err := store.AddAutosendRule("all", "", ""); err != nil {
			t.Fatal(err)
		}
		long := Draft{Topic: "设置页保存按钮颜色和圆角以及暗色模式下的对比度问题汇总", Body: "ok",
			Meta: DraftMeta{To: "研发效能平台组的张三丰（前端）", RecipientUser: aliceID, Channel: dmID}}
		queued, err := store.AddDraft(long)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AddTask(queued.ID, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := store.AddDraft(long); err != nil {
			t.Fatal(err)
		}
		m := sized(newModel(store, nil), sz.w, sz.h)
		view := screen(t, m, sz.w, sz.h)
		rows := 0
		for _, l := range strings.Split(view, "\n") {
			if strings.Contains(l, "●") {
				rows++
				mustContain(t, l, sz.lang+" one-line row", "研发")
			}
		}
		if rows != 2 {
			t.Fatalf("%s: want two one-line rows:\n%s", sz.lang, view)
		}
		mustContain(t, view, sz.lang+" one-line marks", "⏳ "+T("badge.taskQueued"), "⏱ ")
		for _, l := range strings.Split(view, "\n") {
			if strings.Contains(l, "●") && strings.Contains(l, "⏳ "+T("badge.taskQueued")) && !strings.Contains(l, "研发") {
				t.Fatalf("%s: the mark sits after the name: %q", sz.lang, l)
			}
		}
	}
}

func TestTaskInputEscCancelsAndEmptyNoteIsAllowed(t *testing.T) {
	store := newTestStore(t)
	d := taskDraft(t, store)
	m := sized(newModel(store, nil), 80, 24)

	m = press(m, "t", "never mind", "esc")
	if tasks, _ := store.ListTasks("all"); len(tasks) != 0 || m.taskInput {
		t.Fatalf("esc must close the input without a task, got %+v (open %v)", tasks, m.taskInput)
	}
	mustHaveLine(t, screen(t, m, 80, 24), "esc", T("status.cancelled"))

	m = press(m, "t", "enter")
	if tasks, _ := store.ListTasks("all"); len(tasks) != 1 || tasks[0].Note != "" || tasks[0].DraftID != d.ID {
		t.Fatalf("an empty note is allowed, got %+v", tasks)
	}
}

func TestTaskKeyOnlyOnPendingDrafts(t *testing.T) {
	store := newTestStore(t)
	d := taskDraft(t, store)
	if err := store.MarkSkipped(d.ID); err != nil {
		t.Fatal(err)
	}
	taskDraft(t, store)
	m := sized(newModel(store, nil), 80, 24)
	m = press(m, "l", "l", "t") // the Skipped tab
	if m.taskInput {
		t.Fatal("t in history must not open the input")
	}
	mustHaveLine(t, screen(t, m, 80, 24), "history", T("status.readOnlyTask"))
	if tasks, _ := store.ListTasks("all"); len(tasks) != 0 {
		t.Fatalf("no task from history, got %+v", tasks)
	}
}

func TestTaskOutcomeShowsAboveTheReply(t *testing.T) {
	for _, sz := range taskSizes {
		t.Run(sz.lang, func(t *testing.T) {
			store := newTestStore(t)
			d := taskDraft(t, store)
			useLanguage(t, store, sz.lang)
			done, _ := store.AddTask(d.ID, "改成蓝色")
			if _, err := store.FinishTask(done.ID, taskDone, "按钮已改成蓝色\n细节不进正文"); err != nil {
				t.Fatal(err)
			}
			m := sized(newModel(store, nil), sz.w, sz.h)
			view := screen(t, m, sz.w, sz.h)
			mustHaveLine(t, view, "done", "✓ "+T("body.taskDone", "按钮已改成蓝色"))
			if strings.Contains(view, "细节不进正文") || strings.Contains(view, "⏳") {
				t.Fatalf("done: only the summary's first line, and no in-progress mark:\n%s", view)
			}
			lines := strings.Split(view, "\n")
			at := func(s string) int {
				for i, l := range lines {
					if strings.Contains(l, s) {
						return i
					}
				}
				return -1
			}
			if o, q := at(T("body.taskDone", "")), at(T("body.question")); o < 0 || q < 0 || o > q {
				t.Fatalf("the outcome goes above the question and reply:\n%s", view)
			}

			again, _ := store.AddTask(d.ID, "")
			if _, err := store.FinishTask(again.ID, taskFailed, "找不到按钮"); err != nil {
				t.Fatal(err)
			}
			m = press(m, "r")
			mustHaveLine(t, screen(t, m, sz.w, sz.h), "failed", "✕ "+T("body.taskFailed", "找不到按钮"))

			// Sent: the outcome is gone with the draft.
			if err := store.MarkSkipped(d.ID); err != nil {
				t.Fatal(err)
			}
			m = press(m, "l", "l")
			if view := screen(t, m, sz.w, sz.h); strings.Contains(view, "找不到按钮") {
				t.Fatalf("a handled draft shows no task outcome:\n%s", view)
			}
		})
	}
}

func TestSendOrSkipAsksAgainWhileTaskRuns(t *testing.T) {
	for _, sz := range taskSizes {
		for _, key := range []string{"s", "x"} {
			t.Run(sz.lang+"/"+key, func(t *testing.T) {
				log := recordingSlackctl(t, "")
				store := newTestStore(t)
				d := taskDraft(t, store)
				useLanguage(t, store, sz.lang)
				if _, err := store.AddTask(d.ID, "改成蓝色"); err != nil {
					t.Fatal(err)
				}
				m := sized(newModel(store, nil), sz.w, sz.h)
				m = press(m, key)
				want, first := "confirm.taskSend", T("confirm.sendTo", "Carol")
				if key == "x" {
					want, first = "confirm.taskSkip", T("confirm.skip", d.ID)
				}
				mustContain(t, screen(t, m, sz.w, sz.h), "confirm", T(want), first)

				m, cmd := keyCmd(m, "y")
				if cmd != nil {
					m = update(m, cmd())
				}
				status := mustGet(t, store, d.ID).Status
				if (key == "s" && (status != "sent" || callCount(t, log) != 1)) || (key == "x" && status != "skipped") {
					t.Fatalf("y must go on as usual: status %s, posts %d", status, callCount(t, log))
				}
				mustContain(t, screen(t, m, sz.w, sz.h), "after y", "✓ ")
			})
		}
	}
	// Without a task in progress the prompt is the usual one.
	store := newTestStore(t)
	taskDraft(t, store)
	m := press(sized(newModel(store, nil), 80, 24), "s")
	if view := screen(t, m, 80, 24); strings.Contains(view, T("confirm.taskSend")) {
		t.Fatalf("no task, no task line:\n%s", view)
	}
}

// TestTaskInputKeepsTheEndInView: a note wider than the line drops its start, never its end or the cursor, also when
// wide characters do not split evenly.
func TestTaskInputKeepsTheEndInView(t *testing.T) {
	for _, l := range languages {
		for _, note := range []string{"改成蓝色，顺便把按钮圆角也调一下再补个测试", "x改成蓝色，顺便把按钮圆角也调一下再补个测试", strings.Repeat("abc ", 20) + "END"} {
			store := newTestStore(t)
			taskDraft(t, store)
			useLanguage(t, store, l.code)
			m := press(sized(newModel(store, nil), 80, 24), "t", note)
			lines := strings.Split(screen(t, m, 80, 24), "\n")
			input := strings.TrimSpace(lines[len(lines)-2])
			tail := string([]rune(note)[len([]rune(note))-4:])
			if !strings.HasPrefix(input, T("footer.taskInput")) || !strings.HasSuffix(input, tail+"▏") {
				t.Fatalf("%s: input line %q should end with %q and the cursor", l.code, input, tail)
			}
		}
	}
}

// TestCancelTaskFromHistoryAndItsFooter: a task can be cancelled after its draft was sent (from the Sent tab), and
// the confirm says what y does instead of the ambiguous "cancel" footer; it fits 80 columns in every language.
func TestCancelTaskFromHistoryAndItsFooter(t *testing.T) {
	for _, l := range languages {
		store := newTestStore(t)
		useLanguage(t, store, l.code)
		d := taskDraft(t, store)
		added, _ := store.AddTask(d.ID, "改成蓝色")
		if _, err := store.db.Exec(`UPDATE drafts SET status = 'sent' WHERE id = ?`, d.ID); err != nil {
			t.Fatal(err)
		}
		m := press(sized(newModel(store, nil), 80, 24), "l", "t") // the Sent tab
		view := screen(t, m, 80, 24)
		mustContain(t, view, l.code+" confirm", T("confirm.cancelTask"), "⏳ "+T("badge.taskQueued")+" · 改成蓝色",
			"y "+T("confirm.cancelTaskYes")+" · "+T("confirm.back"))
		if strings.Contains(view, T("confirm.otherKey")) {
			t.Fatalf("%s: the cancel confirm must not use the generic footer:\n%s", l.code, view)
		}
		m = press(m, "y")
		if got, _ := store.GetTask(added.ID); got.Status != taskFailed || got.Summary != taskCancelledSummary {
			t.Fatalf("%s: y cancels the task of a sent draft, got %+v", l.code, got)
		}
		mustHaveLine(t, screen(t, m, 80, 24), l.code+" cancelled", "✓ "+T("status.taskCancelled"))
		// Nothing left to cancel: history stays read-only.
		m = press(m, "t")
		mustHaveLine(t, screen(t, m, 80, 24), l.code+" read-only", T("status.readOnlyTask"))
	}
}
