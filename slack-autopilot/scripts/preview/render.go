package main

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

const padX = 1

var (
	colorPrimary, colorSecond, colorMuted, colorRule, colorBlue, colorGreen, colorAmber, colorRed lipgloss.Color
	colorPillBg, colorSelBg, colorSelSub, colorCodeBg, colorCodeFg                                lipgloss.Color

	styleHeaderTitle, styleHeaderMeta, styleRule                                     lipgloss.Style
	styleTabActive, styleTabInactive                                                 lipgloss.Style
	styleDotPending, styleDotSent, styleDotSkipped                                   lipgloss.Style
	styleRowTitle, styleRowMeta, styleRowSelBar, styleRowSelSubBar, styleGroupHeader lipgloss.Style
	styleBodySection, styleBodyMetaLabel, styleBodyMetaValue                         lipgloss.Style
	styleHeading, styleBullet, styleBracket, styleCode, styleQuote, styleSignature   lipgloss.Style
	styleBodyText                                                                    lipgloss.Style
	styleStatusOK, styleStatusErr, styleStatusWarn                                   lipgloss.Style
	styleKeyName, styleKeyDesc, styleKeySep                                          lipgloss.Style
	styleConfirmBox, styleConfirmHead                                                lipgloss.Style
)

var (
	reInlineCode = regexp.MustCompile("`([^`\n]+)`")
	reModuleTag  = regexp.MustCompile(`【[^】\n]+】`)
)

func innerWidth(totalWidth int) int {
	w := totalWidth - padX*2
	if w < 1 {
		return 1
	}
	return w
}

func fitLine(s string, width int) string {
	if width <= 0 {
		return ""
	}
	s = strings.ReplaceAll(s, "\r", "")
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[:idx]
	}
	return ansi.Truncate(s, width, "…")
}

func padLeftLine(s string, totalWidth int) string {
	w := innerWidth(totalWidth)
	return strings.Repeat(" ", padX) + fitLine(s, w)
}

func fillRow(styledLine string, totalWidth int, bg lipgloss.Color) string {
	w := innerWidth(totalWidth)
	truncated := ansi.Truncate(styledLine, w, "…")
	used := ansi.StringWidth(truncated)
	padRight := max(0, totalWidth-padX-used)
	left := lipgloss.NewStyle().Background(bg).Render(strings.Repeat(" ", padX))
	right := lipgloss.NewStyle().Background(bg).Render(strings.Repeat(" ", padRight))
	return left + truncated + right
}

func renderHairline(totalWidth int) string {
	w := innerWidth(totalWidth)
	return strings.Repeat(" ", padX) + styleRule.Render(strings.Repeat("─", w))
}

func renderHeaderRow(leftTitle, rightMeta string, totalWidth int) string {
	w := innerWidth(totalWidth)
	leftW := ansi.StringWidth(leftTitle)
	rightW := ansi.StringWidth(rightMeta)
	if rightMeta != "" && leftW+2+rightW <= w {
		gap := w - leftW - rightW
		return strings.Repeat(" ", padX) + leftTitle + strings.Repeat(" ", gap) + rightMeta
	}
	return padLeftLine(leftTitle, totalWidth)
}

func renderTabs(active boxKind, counts boxCounts, rightMeta string, totalWidth int) string {
	tabs := []struct {
		kind  boxKind
		count int
	}{
		{boxPending, counts.Pending},
		{boxSent, counts.Sent},
		{boxSkipped, counts.Skipped},
	}

	parts := make([]string, 0, len(tabs))
	for _, t := range tabs {
		label := fmt.Sprintf("%s %d", t.kind.label(), t.count)
		if t.kind == active {
			parts = append(parts, styleTabActive.Render(label))
		} else {
			parts = append(parts, styleTabInactive.Render(label))
		}
	}
	return renderHeaderRow(strings.Join(parts, " "), styleHeaderMeta.Render(rightMeta), totalWidth)
}

func boxDot(kind boxKind, selected bool) string {
	if selected {
		switch kind {
		case boxPending:
			return "●"
		case boxSent:
			return "✓"
		default:
			return "○"
		}
	}
	switch kind {
	case boxPending:
		return styleDotPending.Render("●")
	case boxSent:
		return styleDotSent.Render("✓")
	default:
		return styleDotSkipped.Render("○")
	}
}

// minChannelNameWidth is the fewest columns a cut channel name keeps ("#a…"); below that the row end gives way.
const minChannelNameWidth = 4

// draftSubline is a row's second line, "topic · #name · Thread · 16:32" (without a name "topic · DM · Thread ·
// 16:32"), fitted to width: when it is tight the kind words go first, then the channel name is cut with "…", so the
// time stays.
func draftSubline(d Draft, width int) string {
	topic, title, kind, ts := d.Topic, d.channelTitle(), conversationKind(d), shortTime(d)
	full := joinMeta(topic, title, kind, ts)
	if ansi.StringWidth(full) <= width {
		return full
	}
	if title == "" {
		return joinMeta(topic, ts)
	}
	if line := joinMeta(topic, title, ts); ansi.StringWidth(line) <= width {
		return line
	}
	room := width - ansi.StringWidth(joinMeta(topic, "#", ts)) + 1
	return joinMeta(topic, ansi.Truncate(title, max(minChannelNameWidth, room), "…"), ts)
}

// bodyTarget is the right side of the body header: "#name · Thread" (or just "#name") once the name is known, else
// the channel ID, followed by the kind for a thread reply ("D… · DM · Thread"). A long name is cut with "…" to fit width, the room beside the header's left part.
func bodyTarget(d Draft, width int) string {
	title := d.channelTitle()
	if title == "" {
		if d.Meta.ThreadTS != "" {
			return joinMeta(d.Meta.Channel, conversationKind(d))
		}
		return d.Meta.Channel
	}
	rest := ""
	if kind := conversationKind(d); kind != "" {
		rest = " · " + kind
	}
	return ansi.Truncate(title, max(minChannelNameWidth, width-ansi.StringWidth(rest)), "…") + rest
}

// joinMeta joins the non-empty parts with " · ".
func joinMeta(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, " · ")
}

// channelTitle is "#name" for a C… or G… channel whose name is cached; empty otherwise (1:1 DMs have no name).
func (d Draft) channelTitle() string {
	if d.channelName == "" || !namedChannel(d.Meta.Channel) {
		return ""
	}
	return "#" + d.channelName
}

// conversationPlace is where the draft goes, DM or Channel; conversation grouping uses it.
func conversationPlace(d Draft) string {
	switch {
	case strings.HasPrefix(d.Meta.Channel, "D"):
		return T("kind.dm")
	case d.Meta.Channel != "":
		return T("kind.channel")
	}
	return ""
}

// conversationKind is the place plus "Thread" for a thread reply ("DM · Thread"). Beside a "#name" the place is
// left out, since "#" already says channel, so a named channel reads "#name · Thread" or just "#name".
func conversationKind(d Draft) string {
	place := conversationPlace(d)
	if d.channelTitle() != "" {
		place = ""
	}
	if d.Meta.ThreadTS == "" {
		return place
	}
	return joinMeta(place, T("kind.thread"))
}

// shortTime returns HH:MM of the created time (or updated time), accepting "2006-01-02 15:04" and RFC3339 (shown in local time).
func shortTime(d Draft) string {
	for _, v := range []string{d.Meta.Created, d.UpdatedAt} {
		if v == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t.Local().Format("15:04")
		}
		if idx := strings.LastIndexAny(v, " T"); idx >= 0 {
			v = v[idx+1:]
		}
		if len(v) >= 5 {
			return v[:5]
		}
		return v
	}
	return ""
}

// formatDraftView is the body viewport: the message being answered quoted above the reply. Older drafts without
// it quote the context instead; with neither, the reply stands alone. A task handed to the agent comes first.
func formatDraftView(d Draft, totalWidth int) string {
	task := append(supersededBodyLines(d, totalWidth), taskBodyLines(d, totalWidth)...)
	reply := formatDraftBody(d.Body, totalWidth)
	label, quoted := T("body.question"), d.Question
	if strings.TrimSpace(quoted) == "" {
		label, quoted = T("body.context"), d.Context
	}
	if strings.TrimSpace(quoted) == "" {
		return strings.Join(append(task, reply), "\n")
	}
	return strings.Join(append(task,
		padLeftLine(styleBodyMetaLabel.Render(label), totalWidth),
		formatQuotedText(quoted, totalWidth),
		"",
		padLeftLine(styleBodyMetaLabel.Render(T("body.reply")), totalWidth),
		reply,
	), "\n")
}

// supersededBadge is the muted note on a skipped row that a newer draft for the same conversation replaced.
func supersededBadge(d Draft) string {
	if d.Status != "skipped" || d.SupersededBy == "" {
		return ""
	}
	return T("badge.superseded")
}

// supersededBodyLines open the body of a superseded draft with when the draft that replaced it was written ("18:55",
// or "12-22 18:55" on another day); its id when that draft is gone.
func supersededBodyLines(d Draft, totalWidth int) []string {
	if supersededBadge(d) == "" {
		return nil
	}
	when := d.SupersededBy
	if t, err := time.ParseInLocation("2006-01-02 15:04", d.supersededAt, time.Local); err == nil {
		when = clockText(t, time.Now(), false)
	}
	return []string{padLeftLine(styleRowMeta.Render(T("body.superseded", when)), totalWidth), ""}
}

// formatQuotedText shows text verbatim and muted behind a thin bar, wrapped to the width.
func formatQuotedText(text string, totalWidth int) string {
	const bar = "▎ "
	w := max(10, innerWidth(totalWidth)) - ansi.StringWidth(bar)
	prefix := strings.Repeat(" ", padX) + styleRule.Render(bar)
	text = strings.NewReplacer("\r", "", "\t", "    ").Replace(text)
	lines := strings.Split(trimBlankEdges(strings.Split(text, "\n")), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		for _, wl := range wrapPlain(line, w) {
			out = append(out, prefix+styleRowMeta.Render(wl))
		}
	}
	return strings.Join(out, "\n")
}

// wrapPlain wraps unstyled text to width columns. Unlike ansi.Wrap it may break between any two wide (CJK)
// characters, so a Chinese sentence after a space fills the line instead of starting a new one; Latin words still
// move whole to the next line, and a word wider than the line (a long URL) is cut where the line ends.
func wrapPlain(line string, width int) []string {
	var (
		out          []string
		cur          strings.Builder
		curW, spaceW int
		space        string
	)
	flush := func() {
		out = append(out, cur.String())
		cur.Reset()
		curW, space, spaceW = 0, "", 0
	}
	put := func(unit string, w int) {
		if curW > 0 && curW+spaceW+w > width {
			flush()
		}
		if curW == 0 && spaceW+w > width {
			space, spaceW = "", 0 // indentation that leaves no room for this piece is dropped, or the line would overflow and be clipped
		}
		if curW > 0 || len(out) == 0 {
			cur.WriteString(space)
			curW += spaceW
		}
		space, spaceW = "", 0
		cur.WriteString(unit)
		curW += w
	}
	for _, u := range plainUnits(line) {
		uw := ansi.StringWidth(u)
		switch {
		case strings.TrimSpace(u) == "":
			space, spaceW = space+u, spaceW+uw
		case uw <= width:
			put(u, uw)
		default:
			for _, r := range u {
				put(string(r), ansi.StringWidth(string(r)))
			}
		}
	}
	if curW > 0 || len(out) == 0 {
		flush()
	}
	return out
}

// plainUnits splits text into the pieces wrapPlain never breaks: runs of spaces, single wide characters and
// words of other characters. Zero-width runes (combining marks, joiners) stay with the piece before them.
func plainUnits(s string) []string {
	var units []string
	var cur strings.Builder
	curKind := 0 // 0 none, 1 space, 2 word
	for _, r := range s {
		rw := ansi.StringWidth(string(r))
		kind := 2
		switch {
		case rw == 0 && cur.Len() > 0:
			cur.WriteRune(r)
			continue
		case r == ' ':
			kind = 1
		case rw > 1:
			kind = 3
		}
		if cur.Len() > 0 && (kind != curKind || kind == 3) {
			units = append(units, cur.String())
			cur.Reset()
		}
		cur.WriteRune(r)
		curKind = kind
	}
	if cur.Len() > 0 {
		units = append(units, cur.String())
	}
	return units
}

func formatDraftBody(body string, totalWidth int) string {
	if strings.TrimSpace(body) == "" {
		return padLeftLine(styleRowMeta.Render(T("body.empty")), totalWidth)
	}
	w := innerWidth(totalWidth)
	if w < 10 {
		w = 10
	}

	rawLines := strings.Split(body, "\n")
	out := make([]string, 0, len(rawLines))
	prefix := strings.Repeat(" ", padX)

	for i, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			out = append(out, "")
			continue
		}

		var styled string
		switch {
		case i == len(rawLines)-1 && strings.HasPrefix(trimmed, "_") && strings.HasSuffix(trimmed, "_") && len(trimmed) > 2:
			styled = renderSlackInline(stripSignatureMarks(trimmed), styleSignature, false)
		case strings.HasPrefix(trimmed, "#"):
			styled = styleHeading.Render(line)
		case strings.HasPrefix(trimmed, ">"):
			styled = styleQuote.Render("▎ " + strings.TrimSpace(strings.TrimPrefix(trimmed, ">")))
		default:
			styled = styleInlineMarkdown(line)
		}

		wrapped := ansi.Wrap(styled, w, "")
		for _, wl := range strings.Split(wrapped, "\n") {
			out = append(out, prefix+wl)
		}
	}

	return strings.Join(out, "\n")
}

func styleInlineMarkdown(line string) string {
	prefix := ""
	rest := line
	leading := len(line) - len(strings.TrimLeft(line, " "))
	indent := line[:leading]
	afterIndent := line[leading:]
	for _, b := range []string{"• ", "- ", "* "} {
		if strings.HasPrefix(afterIndent, b) {
			prefix = indent + styleBullet.Render(b[:len(b)-1]) + " "
			rest = afterIndent[len(b):]
			break
		}
	}

	return prefix + renderSlackInline(rest, lipgloss.Style{}, true)
}

func formatScrollHint(percent float64, totalLines, viewHeight int) string {
	if totalLines <= viewHeight || viewHeight <= 0 {
		return ""
	}
	pct := int(percent * 100)
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}
	return fmt.Sprintf(" · %d%%", pct)
}

// mutedPrefix marks a status line drawn muted: background news that must not look like a warning.
const mutedPrefix = "\x00muted:"

func mutedStatus(text string) string { return mutedPrefix + text }

func renderStatusLine(status string, totalWidth int) string {
	first := strings.SplitN(status, "\n", 2)[0]
	if first == "" {
		return ""
	}
	var styled string
	switch {
	case strings.HasPrefix(first, "✓"), strings.HasPrefix(first, "✅"):
		styled = styleStatusOK.Render(first)
	case strings.HasPrefix(first, "✕"), strings.HasPrefix(first, "❌"):
		styled = styleStatusErr.Render(first)
	case strings.HasPrefix(first, mutedPrefix):
		styled = styleRowMeta.Render(strings.TrimPrefix(first, mutedPrefix))
	default:
		styled = styleStatusWarn.Render(first)
	}
	return padLeftLine(styled, totalWidth)
}

type shortcutItem struct {
	key  string
	desc string
}

type shortcutEntry struct {
	key  string
	desc string
}

type shortcutGroup struct {
	title   string
	entries []shortcutEntry
}

func renderSingleLineShortcuts(items []shortcutItem, totalWidth int) string {
	w := innerWidth(totalWidth)
	sep := styleKeySep.Render(" · ")
	sepW := ansi.StringWidth(" · ")

	var line strings.Builder
	curW := 0
	truncated := false

	for _, it := range items {
		token := styleKeyName.Render(it.key) + " " + styleKeyDesc.Render(it.desc)
		tokenW := ansi.StringWidth(it.key) + 1 + ansi.StringWidth(it.desc)

		if curW == 0 {
			if tokenW > w {
				return padLeftLine(token, totalWidth)
			}
			line.WriteString(token)
			curW = tokenW
			continue
		}
		// Reserve 2 columns for trailing " …" if we still have remaining items.
		if curW+sepW+tokenW+2 <= w {
			line.WriteString(sep)
			line.WriteString(token)
			curW += sepW + tokenW
		} else {
			truncated = true
			break
		}
	}

	if truncated && curW+2 <= w {
		line.WriteString(" ")
		line.WriteString(styleKeyDesc.Render("…"))
	}
	return padLeftLine(line.String(), totalWidth)
}

func renderShortcutGroup(g shortcutGroup, keyColW, colW int) []string {
	var out []string
	out = append(out, fitLine(styleHeaderTitle.Render(g.title), colW))
	for _, e := range g.entries {
		kw := ansi.StringWidth(e.key)
		pad := max(1, keyColW-kw)
		row := styleHeading.Render(e.key) + strings.Repeat(" ", pad) + styleRowTitle.Render(e.desc)
		out = append(out, fitLine(row, colW))
	}
	return out
}

// renderHelpColumns lays out the help body; titleRight sits right-aligned on the title row when it fits.
func renderHelpColumns(leftGroups, rightGroups []shortcutGroup, titleRight, note string, totalWidth, bodyHeight int) []string {
	w := innerWidth(totalWidth)
	var content []string
	content = append(content, renderHeaderRow(styleHeaderTitle.Render(T("help.title")), titleRight, totalWidth))
	content = append(content, "")

	if w < 46 {
		// Narrow pane: stack vertically.
		all := append(append([]shortcutGroup(nil), leftGroups...), rightGroups...)
		for gi, g := range all {
			if gi > 0 {
				content = append(content, "")
			}
			for _, line := range renderShortcutGroup(g, 11, w) {
				content = append(content, padLeftLine(line, totalWidth))
			}
		}
	} else {
		colGap := 3
		leftW := (w - colGap) / 2
		rightW := w - colGap - leftW

		var leftCol, rightCol []string
		for gi, g := range leftGroups {
			if gi > 0 {
				leftCol = append(leftCol, "")
			}
			leftCol = append(leftCol, renderShortcutGroup(g, 10, leftW)...)
		}
		for gi, g := range rightGroups {
			if gi > 0 {
				rightCol = append(rightCol, "")
			}
			rightCol = append(rightCol, renderShortcutGroup(g, 10, rightW)...)
		}

		maxRows := max(len(leftCol), len(rightCol))
		for i := 0; i < maxRows; i++ {
			l := ""
			if i < len(leftCol) {
				l = leftCol[i]
			}
			r := ""
			if i < len(rightCol) {
				r = rightCol[i]
			}
			lw := ansi.StringWidth(l)
			pad := max(0, leftW-lw)
			row := l + strings.Repeat(" ", pad+colGap) + r
			content = append(content, padLeftLine(row, totalWidth))
		}
	}

	if note != "" {
		content = append(content, padLeftLine(styleRowMeta.Render(note), totalWidth))
	}
	if len(content) > bodyHeight {
		content = content[:bodyHeight]
	}
	for len(content) < bodyHeight {
		content = append(content, "")
	}
	return content
}
