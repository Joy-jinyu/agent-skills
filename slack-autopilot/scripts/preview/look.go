package main

import (
	"fmt"
	"slices"
)

// The look of the web console and the alert window. Both get the colours from here: the page through /api/text, the
// window through its JSON file.
const (
	stateWebAppearance = "web_appearance"
	stateWebAccent     = "web_accent"
)

// webAppearances: auto follows macOS.
var webAppearances = []string{"auto", "light", "dark"}

// webAccent colours what the user acts on (buttons, switches, the selection); Hue also tints the greys. Amber always
// means "waiting for you", so no accent comes near it. Light carries white text and Dark carries accentInk; a test
// checks both for contrast.
type webAccent struct {
	Name  string `json:"name"`
	Light string `json:"light"`
	Dark  string `json:"dark"`
	Hue   int    `json:"hue"` // OKLCH
}

// accentInk is the text on an accent in dark mode.
const accentInk = "#0a1412"

// webAccents lists the choices; the first is the default, the app icon's green.
var webAccents = []webAccent{
	{"green", "#0b7a57", "#2fb685", 165},
	{"blue", "#1d5fd1", "#6ea8ff", 260},
	{"violet", "#6b46d6", "#a78bfa", 295},
	{"rose", "#c02660", "#fb7fa6", 5},
	{"graphite", "#3d4650", "#b9c4cf", 250},
}

type webLook struct {
	Appearance string    `json:"appearance"`
	Accent     webAccent `json:"accent"`
}

func (s *Store) WebLook() (webLook, error) {
	look := webLook{Appearance: webAppearances[0], Accent: webAccents[0]}
	appearance, err := s.GetState(stateWebAppearance)
	if err != nil {
		return look, err
	}
	if appearance != "" {
		look.Appearance = appearance
	}
	name, err := s.GetState(stateWebAccent)
	if err != nil {
		return look, err
	}
	if i := accentIndex(name); i >= 0 {
		look.Accent = webAccents[i]
	}
	return look, nil
}

func accentIndex(name string) int {
	return slices.IndexFunc(webAccents, func(a webAccent) bool { return a.Name == name })
}

func (s *Store) SetWebAppearance(v string) error {
	if !slices.Contains(webAppearances, v) {
		return fmt.Errorf("unknown appearance %q", v)
	}
	return s.SetState(stateWebAppearance, v)
}

func (s *Store) SetWebAccent(name string) error {
	if accentIndex(name) < 0 {
		return fmt.Errorf("unknown accent %q", name)
	}
	return s.SetState(stateWebAccent, name)
}
