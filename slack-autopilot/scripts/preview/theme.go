package main

import "github.com/charmbracelet/lipgloss"

type palette struct {
	Name     string
	Primary  string
	Second   string
	Muted    string
	Rule     string
	Blue     string
	Green    string
	Amber    string
	Red      string
	PillBg   string
	SelBg    string
	SelFg    string
	SelSub   string
	SelSubFg string
	CodeBg   string
	CodeFg   string
	Bracket  string
	KeyName  string
}

// themes are cycled by the T key in this order.
var themes = []palette{
	{Name: "dark", Primary: "#E6EDF3", Second: "#9CA3AF", Muted: "#6E7681", Rule: "#30363D", Blue: "#58A6FF", Green: "#3FB950", Amber: "#D29922", Red: "#F85149", PillBg: "#30363D", SelBg: "#224B7A", SelFg: "#FFFFFF", SelSub: "#1A3554", SelSubFg: "#B9D6F2", CodeBg: "#262B36", CodeFg: "#E5C07B", Bracket: "#79C0FF", KeyName: "#C9D1D9"},
	{Name: "light", Primary: "#1F2328", Second: "#59636E", Muted: "#818B98", Rule: "#D1D9E0", Blue: "#0969DA", Green: "#1A7F37", Amber: "#9A6700", Red: "#D1242F", PillBg: "#EAEEF2", SelBg: "#B6E3FF", SelFg: "#0A3069", SelSub: "#DDF4FF", SelSubFg: "#0550AE", CodeBg: "#EFF1F3", CodeFg: "#953800", Bracket: "#0550AE", KeyName: "#393F46"},
	{Name: "high-contrast", Primary: "#FFFFFF", Second: "#D0D0D0", Muted: "#A0A0A0", Rule: "#7A7A7A", Blue: "#71B7FF", Green: "#26CD4D", Amber: "#F0B72F", Red: "#FF6A69", PillBg: "#3D3D3D", SelBg: "#0050B3", SelFg: "#FFFFFF", SelSub: "#003A80", SelSubFg: "#E0F0FF", CodeBg: "#1A1A1A", CodeFg: "#FFD866", Bracket: "#9ECBFF", KeyName: "#FFFFFF"},
	{Name: "solarized-dark", Primary: "#93A1A1", Second: "#839496", Muted: "#586E75", Rule: "#073642", Blue: "#268BD2", Green: "#859900", Amber: "#B58900", Red: "#DC322F", PillBg: "#073642", SelBg: "#268BD2", SelFg: "#FDF6E3", SelSub: "#073642", SelSubFg: "#93A1A1", CodeBg: "#073642", CodeFg: "#CB4B16", Bracket: "#2AA198", KeyName: "#EEE8D5"},
	{Name: "solarized-light", Primary: "#586E75", Second: "#657B83", Muted: "#93A1A1", Rule: "#EEE8D5", Blue: "#268BD2", Green: "#859900", Amber: "#B58900", Red: "#DC322F", PillBg: "#EEE8D5", SelBg: "#268BD2", SelFg: "#FDF6E3", SelSub: "#EEE8D5", SelSubFg: "#586E75", CodeBg: "#EEE8D5", CodeFg: "#CB4B16", Bracket: "#2AA198", KeyName: "#073642"},
}

// themeLabel is the theme's display name in the current language.
func themeLabel(p palette) string { return T("theme." + p.Name) }

func themeIndex(name string) int {
	for i, t := range themes {
		if t.Name == name {
			return i
		}
	}
	return -1
}

// defaultThemeIndex picks dark or light from the terminal background when no theme is saved.
func defaultThemeIndex() int {
	if lipgloss.HasDarkBackground() {
		return themeIndex("dark")
	}
	return themeIndex("light")
}

func init() {
	applyTheme(themes[0])
}

// applyTheme rebuilds all colors and styles; styles are package globals, so call it only from bubbletea's single-threaded Update.
func applyTheme(p palette) {
	colorPrimary = lipgloss.Color(p.Primary)
	colorSecond = lipgloss.Color(p.Second)
	colorMuted = lipgloss.Color(p.Muted)
	colorRule = lipgloss.Color(p.Rule)
	colorBlue = lipgloss.Color(p.Blue)
	colorGreen = lipgloss.Color(p.Green)
	colorAmber = lipgloss.Color(p.Amber)
	colorRed = lipgloss.Color(p.Red)
	colorPillBg = lipgloss.Color(p.PillBg)
	colorSelBg = lipgloss.Color(p.SelBg)
	colorSelSub = lipgloss.Color(p.SelSub)
	colorCodeBg = lipgloss.Color(p.CodeBg)
	colorCodeFg = lipgloss.Color(p.CodeFg)

	styleHeaderTitle = lipgloss.NewStyle().Bold(true).Foreground(colorPrimary)
	styleHeaderMeta = lipgloss.NewStyle().Foreground(colorMuted)
	styleRule = lipgloss.NewStyle().Foreground(colorRule)

	styleTabActive = lipgloss.NewStyle().Bold(true).Foreground(colorPrimary).Background(colorPillBg).Padding(0, 1)
	styleTabInactive = lipgloss.NewStyle().Foreground(colorMuted).Padding(0, 1)

	styleDotPending = lipgloss.NewStyle().Foreground(colorGreen)
	styleDotSent = lipgloss.NewStyle().Foreground(colorBlue)
	styleDotSkipped = lipgloss.NewStyle().Foreground(colorMuted)

	styleRowTitle = lipgloss.NewStyle().Foreground(colorPrimary)
	styleRowMeta = lipgloss.NewStyle().Foreground(colorMuted)
	styleRowSelBar = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(p.SelFg)).Background(colorSelBg)
	styleRowSelSubBar = lipgloss.NewStyle().Foreground(lipgloss.Color(p.SelSubFg)).Background(colorSelSub)
	styleGroupHeader = lipgloss.NewStyle().Bold(true).Foreground(colorSecond)
	styleBodySection = lipgloss.NewStyle().Bold(true).Foreground(colorSecond)
	styleBodyMetaLabel = lipgloss.NewStyle().Foreground(colorMuted)
	styleBodyMetaValue = lipgloss.NewStyle().Foreground(colorSecond)

	styleHeading = lipgloss.NewStyle().Bold(true).Foreground(colorBlue)
	styleBullet = lipgloss.NewStyle().Bold(true).Foreground(colorBlue)
	styleBracket = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(p.Bracket))
	styleCode = lipgloss.NewStyle().Foreground(colorCodeFg).Background(colorCodeBg)
	styleQuote = lipgloss.NewStyle().Foreground(colorSecond).Italic(true)
	styleSignature = lipgloss.NewStyle().Foreground(colorMuted).Italic(true)
	styleBodyText = lipgloss.NewStyle().Foreground(colorPrimary)

	styleStatusOK = lipgloss.NewStyle().Foreground(colorGreen)
	styleStatusErr = lipgloss.NewStyle().Foreground(colorRed)
	styleStatusWarn = lipgloss.NewStyle().Foreground(colorAmber)

	styleKeyName = lipgloss.NewStyle().Foreground(lipgloss.Color(p.KeyName))
	styleKeyDesc = lipgloss.NewStyle().Foreground(colorMuted)
	styleKeySep = lipgloss.NewStyle().Foreground(colorRule)

	styleConfirmBox = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorAmber).
		Padding(1, 2)
	styleConfirmHead = lipgloss.NewStyle().Bold(true).Foreground(colorAmber)
}
