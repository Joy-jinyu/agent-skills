package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
)

type groupMode int

const (
	groupNone groupMode = iota
	groupRecipient
	groupDate
	groupKind
	groupChannel
	groupModeCount
)

var groupModeNames = []string{"none", "recipient", "date", "kind", "channel"}

func (g groupMode) name() string  { return groupModeNames[g] }
func (g groupMode) label() string { return T("group." + groupModeNames[g]) }

func parseGroupMode(name string) groupMode {
	for i, n := range groupModeNames {
		if n == name {
			return groupMode(i)
		}
	}
	return groupNone
}

type layoutMode int

const (
	layoutNormal layoutMode = iota
	layoutListFull
	layoutBodyFull
)

// viewItem is one draft in the list; Ordinal is its 1-based position in the full queue of the current status tab.
// Grouping and search never change it; the main session's "send 2" relies on it.
type viewItem struct {
	Draft   Draft
	Ordinal int
	Group   string
}

func draftMatches(d Draft, query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	for _, field := range []string{d.Meta.To, d.Topic, d.Body, d.Context, d.Evidence, d.Meta.Channel, d.channelTitle(), d.ID} {
		if strings.Contains(strings.ToLower(field), q) {
			return true
		}
	}
	return false
}

func draftDate(d Draft) string {
	for _, v := range []string{d.Meta.Created, d.UpdatedAt} {
		if len(v) >= 10 {
			return v[:10]
		}
	}
	return ""
}

func groupKey(d Draft, mode groupMode, now time.Time) string {
	switch mode {
	case groupRecipient:
		return fallback(d.Meta.To, T("group.unknownRecipient"))
	case groupDate:
		switch draftDate(d) {
		case now.Format("2006-01-02"):
			return T("date.today")
		case now.AddDate(0, 0, -1).Format("2006-01-02"):
			return T("date.yesterday")
		}
		return T("date.earlier")
	case groupKind:
		return fallback(conversationPlace(d), T("group.unknownKind"))
	case groupChannel:
		return fallback(fallback(d.channelTitle(), d.Meta.Channel), T("group.noChannel"))
	}
	return ""
}

func fallback(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// buildView filters then groups: groups in first-seen order, queue order kept within each group.
func buildView(drafts []Draft, query string, mode groupMode, now time.Time) []viewItem {
	var order []string
	byGroup := map[string][]viewItem{}
	for i, d := range drafts {
		if !draftMatches(d, query) {
			continue
		}
		key := groupKey(d, mode, now)
		if _, seen := byGroup[key]; !seen {
			order = append(order, key)
		}
		byGroup[key] = append(byGroup[key], viewItem{Draft: d, Ordinal: i + 1, Group: key})
	}
	out := make([]viewItem, 0, len(drafts))
	for _, key := range order {
		out = append(out, byGroup[key]...)
	}
	return out
}

func viewDrafts(items []viewItem) []Draft {
	out := make([]Draft, len(items))
	for i, it := range items {
		out[i] = it.Draft
	}
	return out
}

func groupSizes(items []viewItem) map[string]int {
	sizes := map[string]int{}
	for _, it := range items {
		sizes[it.Group]++
	}
	return sizes
}

// listLines renders the whole list (with group headers) and returns the selected item's row range [selFirst, selLast].
func listLines(items []viewItem, selected int, mode groupMode, kind boxKind, twoLines bool, width int) (lines []string, selFirst, selLast int) {
	selFirst, selLast = -1, -1
	sizes := groupSizes(items)
	prevGroup := ""
	for i, it := range items {
		if mode != groupNone && (i == 0 || it.Group != prevGroup) {
			// A long group name is cut so the count stays.
			count := fmt.Sprintf(" · %d", sizes[it.Group])
			header := ansi.Truncate(it.Group, max(1, innerWidth(width)-ansi.StringWidth(count)), "…") + count
			lines = append(lines, padLeftLine(styleGroupHeader.Render(header), width))
		}
		prevGroup = it.Group
		isSel := i == selected
		if isSel {
			selFirst = len(lines)
		}
		lines = append(lines, renderListRow(it, isSel, kind, twoLines, width)...)
		if isSel {
			selLast = len(lines) - 1
		}
	}
	return lines, selFirst, selLast
}

func renderListRow(it viewItem, selected bool, kind boxKind, twoLines bool, width int) []string {
	d := it.Draft
	dot := boxDot(kind, selected)
	badge := autoSendBadge(d, time.Now())
	if badge != "" {
		badge = "  " + badge
	}
	// The task mark (or the superseded note) is muted on a plain row; on the selected bar it keeps the bar's style.
	task, mutedTask := taskBadge(d), ""
	if task == "" {
		task = supersededBadge(d)
	}
	if task != "" {
		task = "  " + task
		mutedTask = styleRowMeta.Render(task)
	}
	if twoLines {
		title := fmt.Sprintf("%d  %s%s", it.Ordinal, d.Meta.To, badge)
		const indent = "    "
		sub := indent + draftSubline(d, innerWidth(width)-len(indent))
		if selected {
			return []string{
				fillRow(styleRowSelBar.Render(fmt.Sprintf("› %s %s%s", dot, title, task)), width, colorSelBg),
				fillRow(styleRowSelSubBar.Render(sub), width, colorSelSub),
			}
		}
		return []string{
			padLeftLine(fmt.Sprintf("  %s %s%s", dot, styleRowTitle.Render(title), mutedTask), width),
			padLeftLine(styleRowMeta.Render(sub), width),
		}
	}
	// One line: the marks follow the name and the topic takes what is left, so a long topic never hides them.
	room := innerWidth(width) - len("› ● ")
	head := fmt.Sprintf("%d  ", it.Ordinal)
	marksW := ansi.StringWidth(badge + task)
	name := ansi.Truncate(d.Meta.To, max(minChannelNameWidth, room-ansi.StringWidth(head)-marksW), "…")
	head += name + badge
	topic := ""
	if left := room - ansi.StringWidth(head) - marksW; left > ansi.StringWidth(" · ")+1 {
		topic = ansi.Truncate(" · "+d.Topic, left, "…")
	}
	if selected {
		return []string{fillRow(styleRowSelBar.Render(fmt.Sprintf("› %s %s%s%s", dot, head, task, topic)), width, colorSelBg)}
	}
	return []string{padLeftLine(fmt.Sprintf("  %s %s%s%s", dot, styleRowTitle.Render(head), mutedTask, styleRowTitle.Render(topic)), width)}
}

// windowLines cuts height rows, keeping the selected item fully visible and, when possible, its group header above it.
func windowLines(lines []string, selFirst, selLast, height int) []string {
	if height <= 0 {
		return nil
	}
	if len(lines) <= height {
		return lines
	}
	start := 0
	if selFirst >= 0 {
		selH := selLast - selFirst + 1
		start = selFirst - max(0, (height-selH)/2)
		if start < 0 {
			start = 0
		}
		if start+height > len(lines) {
			start = len(lines) - height
		}
	}
	return lines[start : start+height]
}
