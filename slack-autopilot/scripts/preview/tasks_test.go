package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// taskCLI runs `autopilot task …` against store and returns stdout, stderr and the exit code.
func taskCLI(t *testing.T, store *Store, args ...string) (string, string, int) {
	t.Helper()
	var out string
	errOut, code := captureFile(t, &os.Stderr, func() int {
		o, c := captureStdout(t, func() int { return runTaskCLI(store.root, args) })
		out = o
		return c
	})
	return out, errOut, code
}

func mustTaskCLI(t *testing.T, store *Store, args ...string) string {
	t.Helper()
	out, errOut, code := taskCLI(t, store, args...)
	if code != 0 {
		t.Fatalf("task %v: exit %d, stderr %q", args, code, errOut)
	}
	return out
}

func taskDraft(t *testing.T, store *Store) Draft {
	t.Helper()
	d, err := store.AddDraft(Draft{Topic: "button-color", Question: "能把按钮改成蓝色吗？", Body: "我看一下。",
		Meta: DraftMeta{To: "Carol", RecipientUser: aliceID, Channel: dmID}})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestTaskCLILifecycle(t *testing.T) {
	store := newTestStore(t)
	d := taskDraft(t, store)

	var added Task
	if err := json.Unmarshal([]byte(mustTaskCLI(t, store, "add", d.ID, "--note", "改成蓝色", "--json")), &added); err != nil {
		t.Fatal(err)
	}
	if added.ID != 1 || added.Status != taskQueued || added.Note != "改成蓝色" || added.DraftID != d.ID {
		t.Fatalf("added task = %+v", added)
	}
	if _, errOut, code := taskCLI(t, store, "add", d.ID); code == 0 || !strings.Contains(errOut, "already in progress") {
		t.Fatalf("a second task while one is queued must be refused: exit %d, %q", code, errOut)
	}

	if out := mustTaskCLI(t, store, "claim", "1", "--window", "work:button-color"); out != "Task 1 claimed\n" {
		t.Fatalf("claim printed %q", out)
	}
	if _, errOut, code := taskCLI(t, store, "claim", "1"); code == 0 || !strings.Contains(errOut, "task 1 is running, not queued") {
		t.Fatalf("a second claim must fail with the task's state: exit %d, %q", code, errOut)
	}
	if _, errOut, code := taskCLI(t, store, "add", d.ID); code == 0 || !strings.Contains(errOut, "already in progress") {
		t.Fatalf("a second task while one is running must be refused: exit %d, %q", code, errOut)
	}

	var shown map[string]any
	if err := json.Unmarshal([]byte(mustTaskCLI(t, store, "show", "1", "--json")), &shown); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"id": "1", "draft_id": d.ID, "note": "改成蓝色", "status": taskRunning,
		"window": "work:button-color", "question": "能把按钮改成蓝色吗？", "body": "我看一下。", "draft_status": "pending"} {
		if shown[key] != want {
			t.Fatalf("show %s = %v, want %q (%v)", key, shown[key], want, shown)
		}
	}
	for _, key := range []string{"created_at", "updated_at", "summary", "emitted_at"} {
		if _, ok := shown[key]; !ok {
			t.Fatalf("show has no %s: %v", key, shown)
		}
	}

	if _, _, code := taskCLI(t, store, "done", "1"); code != 2 {
		t.Fatalf("done without --summary is a usage error, got %d", code)
	}
	mustTaskCLI(t, store, "done", "1", "--summary", "按钮改成蓝色了")
	if _, errOut, code := taskCLI(t, store, "fail", "1", "--summary", "late"); code == 0 || !strings.Contains(errOut, "task 1 is done") {
		t.Fatalf("a finished task cannot change again: exit %d, %q", code, errOut)
	}

	// A finished task frees the draft for the next one, which can fail.
	mustTaskCLI(t, store, "add", d.ID)
	mustTaskCLI(t, store, "fail", "2", "--summary", "仓库里找不到这个按钮")
	var done, failed []Task
	_ = json.Unmarshal([]byte(mustTaskCLI(t, store, "list", "--status", "done", "--json")), &done)
	_ = json.Unmarshal([]byte(mustTaskCLI(t, store, "list", "--status", "failed", "--json")), &failed)
	if len(done) != 1 || done[0].Summary != "按钮改成蓝色了" || len(failed) != 1 || failed[0].Note != "" || failed[0].Summary != "仓库里找不到这个按钮" {
		t.Fatalf("list done %+v, failed %+v", done, failed)
	}
	if _, _, code := taskCLI(t, store, "claim", "x"); code != 2 {
		t.Fatalf("a bad task id is a usage error, got %d", code)
	}
}

func TestTaskAddRefusesDraftThatIsNotPending(t *testing.T) {
	store := newTestStore(t)
	d := taskDraft(t, store)
	if err := store.MarkSkipped(d.ID); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := taskCLI(t, store, "add", d.ID); code == 0 || !strings.Contains(errOut, "is skipped, not pending") {
		t.Fatalf("a skipped draft gets no task: exit %d, %q", code, errOut)
	}
	if _, errOut, code := taskCLI(t, store, "add", "no-such-draft"); code == 0 || !strings.Contains(errOut, "draft not found") {
		t.Fatalf("a missing draft gets no task: exit %d, %q", code, errOut)
	}
	if tasks, _ := store.ListTasks("all"); len(tasks) != 0 {
		t.Fatalf("refused adds must not create tasks: %+v", tasks)
	}
}

func TestTaskAddStopsTheCountdown(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.AddAutosendRule("all", "", ""); err != nil {
		t.Fatal(err)
	}
	d := taskDraft(t, store)
	if mustGet(t, store, d.ID).AutoSendAt == "" {
		t.Fatal("precondition: the draft should be counting down")
	}
	mustTaskCLI(t, store, "add", d.ID)
	if got := mustGet(t, store, d.ID); got.AutoSendAt != "" || !got.AutoSendCancelled {
		t.Fatalf("task add must stop the countdown, got at=%q cancelled=%v", got.AutoSendAt, got.AutoSendCancelled)
	}
}

func TestTaskPendingEventsEmitOnceAndAgainAfterReset(t *testing.T) {
	store := newTestStore(t)
	a, b := taskDraft(t, store), taskDraft(t, store)
	mustTaskCLI(t, store, "add", a.ID, "--note", `say "hi" <b>`)
	mustTaskCLI(t, store, "add", b.ID)

	lines := strings.Split(strings.TrimSpace(mustTaskCLI(t, store, "pending-events")), "\n")
	if len(lines) != 2 {
		t.Fatalf("both queued tasks should be printed once, got %q", lines)
	}
	var ev map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"type": "autopilot_task", "task_id": "1", "draft_id": a.ID, "note": `say "hi" <b>`}
	if len(ev) != len(want) {
		t.Fatalf("event %v, want exactly %v", ev, want)
	}
	for k, v := range want {
		if ev[k] != v {
			t.Fatalf("event %s = %v, want %v", k, ev[k], v)
		}
	}
	if out := mustTaskCLI(t, store, "pending-events"); out != "" {
		t.Fatalf("an emitted task must not be printed again, got %q", out)
	}

	mustTaskCLI(t, store, "claim", "1")
	out := mustTaskCLI(t, store, "pending-events", "--reset")
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"task_id":"2"`) {
		t.Fatalf("after a listener restart only the still-queued task is printed again, got %q", out)
	}
	if out := mustTaskCLI(t, store, "pending-events"); out != "" {
		t.Fatalf("the re-emitted task is printed once, got %q", out)
	}
}

func TestDraftJSONIncludesLatestTask(t *testing.T) {
	store := newTestStore(t)
	d, plain := taskDraft(t, store), taskDraft(t, store)
	mustTaskCLI(t, store, "add", d.ID, "--note", "first")
	mustTaskCLI(t, store, "fail", "1", "--summary", "no repo")
	mustTaskCLI(t, store, "add", d.ID, "--note", "second")

	out, _ := captureStdout(t, func() int { return runDraftCLI(store.root, []string{"show", d.ID, "--json"}) })
	var shown map[string]any
	if err := json.Unmarshal([]byte(out), &shown); err != nil {
		t.Fatal(err)
	}
	task, _ := shown["task"].(map[string]any)
	if task["id"] != "2" || task["status"] != taskQueued || task["note"] != "second" || task["summary"] != "" {
		t.Fatalf("draft JSON task should be the latest task, got %v", shown["task"])
	}

	out, _ = captureStdout(t, func() int { return runDraftCLI(store.root, []string{"list", "--json"}) })
	var list []map[string]any
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	for _, item := range list {
		_, has := item["task"]
		if has != (item["id"] == d.ID) {
			t.Fatalf("only the draft with a task has a task field (plain %s): %v", plain.ID, item)
		}
	}
}

func TestTaskNotifyDueOncePerOutcome(t *testing.T) {
	store := newTestStore(t)
	d := taskDraft(t, store)
	mustTaskCLI(t, store, "add", d.ID)
	if out := mustTaskCLI(t, store, "notify-due", "--json"); out != "[]\n" {
		t.Fatalf("a queued task is not due, got %q", out)
	}
	mustTaskCLI(t, store, "done", "1", "--summary", "ok")
	var due []taskNotice
	if err := json.Unmarshal([]byte(mustTaskCLI(t, store, "notify-due", "--json")), &due); err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0] != (taskNotice{TaskID: "1", DraftID: d.ID, Status: taskDone, To: "Carol", DraftUpdatedAt: mustGet(t, store, d.ID).UpdatedAt}) {
		t.Fatalf("notify-due = %+v", due)
	}
	if out := mustTaskCLI(t, store, "notify-due", "--json"); out != "[]\n" {
		t.Fatalf("an outcome is notified once, got %q", out)
	}
}

func TestNotifyCardForTaskOutcomes(t *testing.T) {
	store := newTestStore(t)
	d := taskDraft(t, store)
	useLanguage(t, store, "zh-Hans")
	mustTaskCLI(t, store, "add", d.ID, "--note", "改成蓝色")
	mustTaskCLI(t, store, "done", "1", "--summary", "按钮已改成蓝色，分支 fix/button\n第二行不进卡片")
	mustTaskCLI(t, store, "add", d.ID)
	mustTaskCLI(t, store, "fail", "2", "--summary", "找不到按钮")
	// A newer queued task does not hide the outcome being announced.
	mustTaskCLI(t, store, "add", d.ID, "--note", "再试一次")

	for kind, want := range map[string]notifyCard{
		"task-done":   {Title: "Carol · 私聊", Subtitle: "任务完成", Body: "改成蓝色\n按钮已改成蓝色，分支 fix/button", Group: "draft-" + d.ID},
		"task-failed": {Title: "Carol · 私聊", Subtitle: "任务失败", Body: "button-color\n找不到按钮", Group: "draft-" + d.ID},
	} {
		out, code := captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"card", kind, d.ID, "Carol"}) })
		var c notifyCard
		if code != 0 || json.Unmarshal([]byte(out), &c) != nil || c != want {
			t.Fatalf("%s: exit %d, card %s, want %+v", kind, code, out, want)
		}
	}
	if out, _ := captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"message", "task-done", d.ID, "Carol"}) }); out != "Slack 草稿的任务完成："+d.ID+"（Carol）\n" {
		t.Fatalf("fallback message = %q", out)
	}
	// A draft with no outcome of that kind gets the usual draft card, not its queued task's note.
	queued := taskDraft(t, store)
	mustTaskCLI(t, store, "add", queued.ID, "--note", "排队中")
	out, _ := captureStdout(t, func() int { return runNotifyCLI(store.root, []string{"card", "task-done", queued.ID}) })
	if strings.Contains(out, "排队中") || !strings.Contains(out, "我看一下。") {
		t.Fatalf("no done task: draft card expected, got %s", out)
	}
}

func TestTaskListTakesSeveralStatuses(t *testing.T) {
	store := newTestStore(t)
	a, b, c := taskDraft(t, store), taskDraft(t, store), taskDraft(t, store)
	mustTaskCLI(t, store, "add", a.ID)
	mustTaskCLI(t, store, "add", b.ID)
	mustTaskCLI(t, store, "claim", "2")
	mustTaskCLI(t, store, "add", c.ID)
	mustTaskCLI(t, store, "done", "3", "--summary", "ok")
	var tasks []Task
	if err := json.Unmarshal([]byte(mustTaskCLI(t, store, "list", "--status", "queued,running", "--json")), &tasks); err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 || tasks[0].Status != taskQueued || tasks[1].Status != taskRunning {
		t.Fatalf("queued,running = %+v", tasks)
	}
	if _, errOut, code := taskCLI(t, store, "list", "--status", "queued,bogus"); code == 0 || !strings.Contains(errOut, `"bogus"`) {
		t.Fatalf("an unknown status is refused: exit %d, %q", code, errOut)
	}
}

// TestCancelledTaskIsNotNotified: the user cancelled it, so review-nag has nothing to tell them.
func TestCancelledTaskIsNotNotified(t *testing.T) {
	store := newTestStore(t)
	d := taskDraft(t, store)
	added, _ := store.AddTask(d.ID, "")
	if _, err := store.CancelTask(added.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := store.GetTask(added.ID)
	if got.Status != taskFailed || got.Summary != taskCancelledSummary {
		t.Fatalf("cancel = %+v", got)
	}
	if out := mustTaskCLI(t, store, "notify-due", "--json"); out != "[]\n" {
		t.Fatalf("a cancelled task is not notified, got %q", out)
	}
	if _, err := store.CancelTask(added.ID); err == nil {
		t.Fatal("a finished task cannot be cancelled")
	}
}

// TestForgottenTaskReadsAsStale: after taskQuietFor an active task is stale in draft JSON, which review-nag reads to
// remind about the draft again.
func TestForgottenTaskReadsAsStale(t *testing.T) {
	store := newTestStore(t)
	d := taskDraft(t, store)
	added, _ := store.AddTask(d.ID, "")
	stale := func() bool {
		out, _ := captureStdout(t, func() int { return runDraftCLI(store.root, []string{"list", "--json"}) })
		var list []Draft
		if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 || list[0].Task == nil {
			t.Fatalf("list: %v %s", err, out)
		}
		return list[0].Task.Stale
	}
	if stale() {
		t.Fatal("a fresh task is not stale")
	}
	old := time.Now().Add(-taskQuietFor - time.Minute).Format(timestampLayout)
	if _, err := store.db.Exec(`UPDATE tasks SET updated_at = ? WHERE id = ?`, old, added.ID); err != nil {
		t.Fatal(err)
	}
	if !stale() {
		t.Fatalf("a task untouched for %s is stale", taskQuietFor)
	}
	if _, err := store.FinishTask(added.ID, taskDone, "ok"); err != nil {
		t.Fatal(err)
	}
	if stale() {
		t.Fatal("only an active task can be stale")
	}
}
