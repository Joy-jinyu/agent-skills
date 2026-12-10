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

// notifyPresets are the reminder intervals (seconds) cycled by the i key.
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

func nextNotifyPreset(cur int) int {
	for _, p := range notifyPresets {
		if p > cur {
			return p
		}
	}
	return notifyPresets[0]
}

func formatInterval(seconds int) string {
	if seconds%60 == 0 {
		return fmt.Sprintf("%d min", seconds/60)
	}
	return fmt.Sprintf("%d s", seconds)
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
	fs := flag.NewFlagSet("notify", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	jsonFlag := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	store, err := openStore(*homeFlag)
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
	state := "on"
	if !on {
		state = "off"
	}
	fmt.Printf("Reminders %s · every %s\n", state, formatInterval(every))
	return 0
}
