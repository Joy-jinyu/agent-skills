package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// taskPollEvery is how often the relay looks for task requests from the console, unless --poll says otherwise.
const taskPollEvery = 3 * time.Second

// relayLogName is the file under the data directory where the relay notes task poll errors, once per distinct error;
// they never go to stdout or stderr, which an agent may read as one stream.
const relayLogName = "listen.log"

// runListenRelay is listen.sh's only stdout writer. It copies the message loop's lines from a FIFO and adds the
// console's task requests (autopilot_task lines), so every line goes out whole: pipe writes from two processes are
// atomic only up to 512 bytes on macOS, and longer lines would mix. A task is marked emitted only after its line was
// written; the first poll prints every queued task again (a restarted listener repeats unclaimed requests). When
// stdout fails it stops the listener (SIGTERM to --listener); it exits when the FIFO ends or the listener is gone.
func runListenRelay(root string, args []string) int {
	fs := flag.NewFlagSet("listen relay", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	from := fs.String("from", "", "FIFO the message loop writes its lines to")
	listener := fs.Int("listener", 0, "pid of listen.sh")
	poll := fs.Duration("poll", taskPollEvery, "task poll interval")
	if _, err := parseFlagsAnyOrder(fs, args); err != nil {
		return 2
	}
	if *from == "" || *listener <= 0 || *poll <= 0 {
		fmt.Fprintln(os.Stderr, "usage: autopilot listen relay --from <fifo> --listener <pid> [--poll <duration>]")
		return 2
	}
	// A closed stdout must be an error to handle, not a silent SIGPIPE death that leaves the listener running.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)

	r := &relay{root: *homeFlag, listener: *listener, reset: true}
	defer r.close()
	lines := make(chan string)
	go readLines(*from, lines, func(err error) { appendRelayLog(r.root, err.Error()) })

	ticker := time.NewTicker(*poll)
	defer ticker.Stop()
	if !r.pollTasks() {
		return 1
	}
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return 0
			}
			if !r.write(line) {
				return 1
			}
		case <-ticker.C:
			if syscall.Kill(r.listener, 0) == syscall.ESRCH {
				return 0
			}
			if !r.pollTasks() {
				return 1
			}
		}
	}
}

// readLines sends each line of the FIFO (newline included) until it ends.
func readLines(path string, out chan<- string, logf func(error)) {
	defer close(out)
	f, err := os.Open(path)
	if err != nil {
		logf(fmt.Errorf("open %s: %w", path, err))
		return
	}
	defer f.Close()
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			if line[len(line)-1] != '\n' {
				line += "\n"
			}
			out <- line
		}
		if err != nil {
			return
		}
	}
}

type relay struct {
	root     string
	listener int
	store    *Store
	reset    bool
	lastErr  string
}

func (r *relay) close() {
	if r.store != nil {
		r.store.Close()
	}
}

// write puts one whole line on stdout; on failure it stops the listener, since nobody reads its events any more.
func (r *relay) write(line string) bool {
	if _, err := os.Stdout.WriteString(line); err != nil {
		_ = syscall.Kill(r.listener, syscall.SIGTERM)
		return false
	}
	return true
}

// pollTasks prints the queued tasks not printed yet. A database error is logged and retried on the next tick; only a
// failed write ends the relay.
func (r *relay) pollTasks() bool {
	if r.store == nil {
		s, err := openStore(r.root)
		if err != nil {
			r.logOnce(err)
			return true
		}
		r.store = s
	}
	tasks, err := r.store.QueuedTaskEvents(r.reset)
	if err != nil {
		r.logOnce(err)
		return true
	}
	r.reset, r.lastErr = false, ""
	for _, t := range tasks {
		if !r.write(taskEventLine(t)) {
			return false
		}
		if err := r.store.MarkTaskEmitted(t.ID); err != nil {
			// Printed but not marked: the next poll prints it again, and the agent's claim drops the repeat.
			r.logOnce(err)
		}
	}
	return true
}

// logOnce appends err to the relay log unless it repeats the last one.
func (r *relay) logOnce(err error) {
	if msg := err.Error(); msg != r.lastErr {
		r.lastErr = msg
		appendRelayLog(r.root, msg)
	}
}

func appendRelayLog(root, msg string) {
	f, err := os.OpenFile(filepath.Join(root, relayLogName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s task poll: %s\n", nowTimestamp(), msg)
}

func taskEventLine(t Task) string {
	line, _ := json.Marshal(taskEvent{Type: "autopilot_task", TaskID: strconv.FormatInt(t.ID, 10), DraftID: t.DraftID, Note: t.Note})
	return string(line) + "\n"
}
