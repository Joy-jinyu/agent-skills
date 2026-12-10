package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/fsnotify/fsnotify"
)

type fsChangedMsg struct{}

type tickMsg time.Time

func startWatcher(root string) (*fsnotify.Watcher, <-chan struct{}, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, nil, err
	}

	_ = os.MkdirAll(root, 0o755)
	_ = w.Add(root)

	out := make(chan struct{}, 1)
	go func() {
		defer close(out)
		var timer *time.Timer
		var timerC <-chan time.Time

		trigger := func() {
			if timer == nil {
				timer = time.NewTimer(60 * time.Millisecond)
				timerC = timer.C
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(60 * time.Millisecond)
			}
		}

		for {
			select {
			case ev, ok := <-w.Events:
				if !ok {
					if timer != nil {
						timer.Stop()
					}
					return
				}
				base := filepath.Base(ev.Name)
				if strings.HasPrefix(base, "autopilot.db") {
					trigger()
				}
			case _, ok := <-w.Errors:
				if !ok {
					if timer != nil {
						timer.Stop()
					}
					return
				}
			case <-timerC:
				timerC = nil
				timer = nil
				select {
				case out <- struct{}{}:
				default:
				}
			}
		}
	}()

	return w, out, nil
}

func waitFSChange(ch <-chan struct{}) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		_, ok := <-ch
		if !ok {
			return nil
		}
		return fsChangedMsg{}
	}
}

func slowSyncTick() tea.Cmd {
	return tea.Tick(3*time.Second, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}
