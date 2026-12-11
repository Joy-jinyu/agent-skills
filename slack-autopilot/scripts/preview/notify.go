package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"
)

const (
	defaultNotifyEvery = 180
	minNotifyEvery     = 30
)

// notifyPresets are the reminder intervals (seconds) cycled by the i key and the Settings page.
var notifyPresets = []int{60, 180, 300, 600, 900, 1800}

// NotifySettings reads the review-nag.sh reminder switch and interval; defaults to on, 180 s.
func (s *Store) NotifySettings() (bool, int, error) {
	enabled, err := s.GetState(stateNotifyEnabled)
	if err != nil {
		return true, defaultNotifyEvery, err
	}
	raw, err := s.GetState(stateNotifyEvery)
	if err != nil {
		return enabled != "off", defaultNotifyEvery, err
	}
	every := defaultNotifyEvery
	if raw != "" {
		n, perr := strconv.Atoi(raw)
		if perr != nil || n < minNotifyEvery {
			return enabled != "off", defaultNotifyEvery, fmt.Errorf("invalid reminder interval: %q", raw)
		}
		every = n
	}
	return enabled != "off", every, nil
}

func (s *Store) SetNotifyEnabled(on bool) error {
	v := "off"
	if on {
		v = "on"
	}
	return s.SetState(stateNotifyEnabled, v)
}

func (s *Store) SetNotifyEvery(seconds int) error {
	if seconds < minNotifyEvery {
		return fmt.Errorf("reminder interval must be at least %d s", minNotifyEvery)
	}
	return s.SetState(stateNotifyEvery, strconv.Itoa(seconds))
}

// stepPreset is the next preset above cur (step > 0) or the previous one below it, wrapping at either end;
// a value between presets moves to its neighbour in that direction.
func stepPreset(presets []int, cur, step int) int {
	if step > 0 {
		for _, p := range presets {
			if p > cur {
				return p
			}
		}
		return presets[0]
	}
	for i := len(presets) - 1; i >= 0; i-- {
		if presets[i] < cur {
			return presets[i]
		}
	}
	return presets[len(presets)-1]
}

func formatInterval(seconds int) string {
	if seconds >= 3600 && seconds%60 == 0 {
		if seconds%3600 == 0 {
			return T("dur.hour", seconds/3600)
		}
		return T("dur.hourMin", seconds/3600, seconds%3600/60)
	}
	if seconds%60 == 0 {
		return T("dur.min", seconds/60)
	}
	return T("dur.sec", seconds)
}

// parseInterval accepts a Go duration (90s, 5m) or plain seconds.
func parseInterval(v string) (int, error) {
	if n, err := strconv.Atoi(v); err == nil {
		return n, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("cannot parse interval %q (e.g. 90s, 5m, 300)", v)
	}
	return int(d.Seconds()), nil
}

func runNotifyCLI(root string, args []string) int {
	if len(args) > 0 && args[0] == "message" {
		return runNotifyMessage(root, args[1:])
	}
	if len(args) > 0 && args[0] == "card" {
		return runNotifyCard(root, args[1:])
	}
	fs := flag.NewFlagSet("notify", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	jsonFlag := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()

	sub := "status"
	if len(pos) > 0 {
		sub = pos[0]
	}
	switch sub {
	case "on", "off":
		if err := store.SetNotifyEnabled(sub == "on"); err != nil {
			fmt.Fprintf(os.Stderr, "save failed: %v\n", err)
			return 1
		}
	case "interval":
		if len(pos) < 2 {
			fmt.Fprintln(os.Stderr, "usage: autopilot notify interval <90s|5m|300>")
			return 2
		}
		secs, err := parseInterval(pos[1])
		if err == nil {
			err = store.SetNotifyEvery(secs)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case "status":
	default:
		fmt.Fprintf(os.Stderr, "unknown notify subcommand: %s (on|off|interval <duration>|status)\n", sub)
		return 2
	}

	on, every, err := store.NotifySettings()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *jsonFlag {
		out, _ := json.Marshal(map[string]any{"enabled": on, "interval_seconds": every})
		fmt.Println(string(out))
		return 0
	}
	if on {
		fmt.Println(T("cli.notify.on", formatInterval(every)))
	} else {
		fmt.Println(T("cli.notify.off", formatInterval(every)))
	}
	return 0
}
