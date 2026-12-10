package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/kyokomi/emoji/v2"
)

var (
	reEmojiCode = regexp.MustCompile(`:[a-zA-Z0-9_+'\-]+:(?::skin-tone-[2-6]:)?`)
	reSkinTone  = regexp.MustCompile(`::skin-tone-[2-6]:$`)
	emojiCodes  = emoji.CodeMap()
)

// renderSlackInline renders one line of Slack mrkdwn: inline code stays verbatim, the rest gets emoji and bold/italic/strike styling.
// With plain set, regular text is unstyled (but 【module】 tags are colored); otherwise regular text uses base.
func renderSlackInline(line string, base lipgloss.Style, plain bool) string {
	var b strings.Builder
	last := 0
	for _, loc := range reInlineCode.FindAllStringIndex(line, -1) {
		b.WriteString(renderEmphasis(emojize(line[last:loc[0]]), base, plain))
		b.WriteString(styleCode.Render(" " + line[loc[0]+1:loc[1]-1] + " "))
		last = loc[1]
	}
	b.WriteString(renderEmphasis(emojize(line[last:]), base, plain))
	return b.String()
}

// emojize replaces :code: with emoji; unknown codes (e.g. workspace custom emoji) are kept as-is.
func emojize(s string) string {
	return reEmojiCode.ReplaceAllStringFunc(s, func(m string) string {
		code := reSkinTone.ReplaceAllString(m, ":")
		if e, ok := lookupEmoji(code); ok {
			return e
		}
		return m
	})
}

func lookupEmoji(code string) (string, bool) {
	if e, ok := emojiCodes[code]; ok {
		return strings.TrimSpace(e), true
	}
	// Some Slack names use hyphens (man-raising-hand); the library uses underscores.
	if e, ok := emojiCodes[strings.ReplaceAll(code, "-", "_")]; ok {
		return strings.TrimSpace(e), true
	}
	return "", false
}

var emphasisStyle = map[rune]func(lipgloss.Style) lipgloss.Style{
	'*': func(s lipgloss.Style) lipgloss.Style { return s.Bold(true).Foreground(colorPrimary) },
	'_': func(s lipgloss.Style) lipgloss.Style { return s.Italic(true) },
	'~': func(s lipgloss.Style) lipgloss.Style { return s.Strikethrough(true) },
}

// renderEmphasis handles *bold* _italic_ ~strike~: the opening marker must follow, and the closing marker precede, a line edge/space/punctuation,
// and markers must not touch whitespace on the inside, so underscores in snake_case and URLs are left alone.
func renderEmphasis(s string, base lipgloss.Style, plain bool) string {
	runes := []rune(s)
	var out, run strings.Builder
	flush := func() {
		if run.Len() == 0 {
			return
		}
		if plain {
			out.WriteString(reModuleTag.ReplaceAllStringFunc(run.String(), func(m string) string {
				return styleBracket.Render(m)
			}))
		} else {
			out.WriteString(base.Render(run.String()))
		}
		run.Reset()
	}
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		style, isMarker := emphasisStyle[r]
		if isMarker && i+1 < len(runes) && isBoundary(runes, i-1) && !unicode.IsSpace(runes[i+1]) && runes[i+1] != r {
			if j := findClosing(runes, i, r); j > 0 {
				flush()
				out.WriteString(renderEmphasis(string(runes[i+1:j]), style(base), false))
				i = j
				continue
			}
		}
		run.WriteRune(r)
	}
	flush()
	return out.String()
}

func findClosing(runes []rune, open int, marker rune) int {
	for j := open + 2; j < len(runes); j++ {
		if runes[j] == marker && !unicode.IsSpace(runes[j-1]) && isBoundary(runes, j+1) {
			return j
		}
	}
	return -1
}

func isBoundary(runes []rune, i int) bool {
	if i < 0 || i >= len(runes) {
		return true
	}
	r := runes[i]
	return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
}

// stripSignatureMarks strips the surrounding _ from a signature line; the content goes to renderSlackInline.
func stripSignatureMarks(trimmed string) string {
	_, first := utf8.DecodeRuneInString(trimmed)
	_, lastSize := utf8.DecodeLastRuneInString(trimmed)
	return trimmed[first : len(trimmed)-lastSize]
}
