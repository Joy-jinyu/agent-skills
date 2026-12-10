package main

import (
	"fmt"
	"os"
	"path/filepath"

	tea "github.com/charmbracelet/bubbletea"
)

func defaultRootDir() string {
	if v := os.Getenv("SLACK_AUTOPILOT_HOME"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".slack-autopilot")
}

func runPreview(root string) int {
	store, err := openStore(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to open database: %v\n", err)
		return 1
	}
	defer store.Close()

	w, watchCh, err := startWatcher(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to start file watcher: %v\n", err)
	} else {
		defer w.Close()
	}

	m := newModel(store, watchCh)
	p := tea.NewProgram(m, tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "preview failed: %v\n", err)
		return 1
	}
	return 0
}

func main() {
	os.Exit(runCLI(defaultRootDir(), os.Args[1:]))
}
