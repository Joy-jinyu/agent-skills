package main

import (
	"errors"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// taskBadge is the mark on a pending row whose task is with the agent, e.g. "⏳ task in progress".
func taskBadge(d Draft) string {
	if d.Status != "pending" {
		return ""
	}
	return taskState(d.Task)
}

// taskState is an active task's state, e.g. "⏳ waiting for agent"; empty otherwise.
func taskState(t *DraftTask) string {
	switch {
	case !t.active():
		return ""
	case t.Status == taskQueued:
		return "⏳ " + T("badge.taskQueued")
	}
	return "⏳ " + T("badge.taskRunning")
}

// taskBodyLines open the body of a draft still waiting for review: the task's state and note while the agent works
// on it, then its outcome until the draft is sent or skipped.
func taskBodyLines(d Draft, totalWidth int) []string {
	if d.Task == nil || (d.Status != "pending" && d.Status != "sending") {
		return nil
	}
	var line string
	switch t := d.Task; t.Status {
	case taskQueued, taskRunning:
		line = styleRowMeta.Render(joinMeta(taskBadge(d), firstTextLine(t.Note)))
	case taskDone:
		line = styleStatusOK.Render("✓") + " " + styleRowMeta.Render(T("body.taskDone", firstTextLine(t.Summary)))
	case taskFailed:
		text := T("body.taskFailed", firstTextLine(t.Summary))
		if t.cancelled() {
			text = T("body.taskCancelled")
		}
		line = styleStatusErr.Render("✕") + " " + styleRowMeta.Render(text)
	}
	if line == "" {
		return nil
	}
	return []string{padLeftLine(line, totalWidth), ""}
}

// revision changes whenever what the body shows changes: an edit, or the task moving on.
func (d Draft) revision() string {
	if d.Task == nil {
		return d.UpdatedAt
	}
	return d.UpdatedAt + "|" + strconv.FormatInt(d.Task.ID, 10) + d.Task.Status
}

// taskConfirmLine heads the send / skip prompt (key) while the draft's task is still with the agent.
func taskConfirmLine(d Draft, key string) string {
	if !d.Task.active() {
		return ""
	}
	return T(key) + "\n"
}

// openTaskInput is t: a one-line input for what the agent should do with the selected pending draft. Like e, s and
// x it stops the countdown first, since the agent is about to rewrite the reply. On a draft whose task is still
// queued or running it asks whether to cancel that task instead (an agent session that died leaves it there).
func (m *model) openTaskInput() {
	d, ok := m.currentDraft()
	if !ok {
		return
	}
	// Cancelling works in every tab: the draft may have been sent or skipped while its task still runs.
	if d.Task.active() {
		m.confirm, m.confirmDraft, m.confirmHeldAuto = confirmCancelTask, d, false
		m.confirmTitle = T("confirm.cancelTask") + "\n" + joinMeta(taskState(d.Task), firstTextLine(d.Task.Note))
		return
	}
	if m.activeBox != boxPending {
		m.status = T("status.readOnlyTask")
		return
	}
	if d.Status != "pending" {
		m.status = T("status.taskNotPending")
		return
	}
	pending, held, ok := m.holdAutoSend(d)
	if !ok {
		return
	}
	if !pending {
		m.status = T("status.taskNotPending")
		m.reloadDrafts(false)
		return
	}
	m.taskInput, m.taskNote, m.taskDraftID, m.taskHeldAuto = true, "", d.ID, held
	m.status = ""
}

var lineBreaks = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

func (m model) handleTaskInputKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlC:
		return m, tea.Quit
	case tea.KeyEsc:
		m.taskInput = false
		m.status = T("status.cancelled")
		if m.taskHeldAuto {
			m.status += " · " + T("status.autoSendStaysCancelled")
			m.reloadDrafts(false)
		}
		return m, nil
	case tea.KeyEnter:
		m.taskInput = false
		m.submitTask()
		return m, nil
	}
	if note, ok := editLine(m.taskNote, msg); ok {
		m.taskNote = lineBreaks.Replace(note)
	}
	return m, nil
}

func (m *model) submitTask() {
	_, err := m.store.AddTask(m.taskDraftID, strings.TrimSpace(m.taskNote))
	switch {
	case errors.Is(err, errTaskActive):
		m.status = T("status.taskActive")
	case errors.Is(err, errTaskDraftNotPending):
		m.status = T("status.taskNotPending")
	case err != nil:
		m.status = "✕ " + T("status.taskAddFailed", err)
	default:
		m.status = "✓ " + T("status.taskQueued")
	}
	m.reloadDrafts(false)
}

// taskInputLine is the status line while typing a task.
func (m model) taskInputLine() string {
	return inputLine(T("footer.taskInput"), m.taskNote, m.width)
}

// inputLine is a one-line input on the status line: the prompt, then the text with the end kept in view.
func inputLine(prompt, text string, width int) string {
	room := innerWidth(width) - ansi.StringWidth(prompt) - 1
	if ansi.StringWidth(text) > room && room > 1 {
		// Whole runes off the front: a wide character must not leave the line one column too long.
		r := []rune(text)
		for len(r) > 0 && 1+ansi.StringWidth(string(r)) > room {
			r = r[1:]
		}
		text = "…" + string(r)
	}
	return prompt + text + "▏"
}
