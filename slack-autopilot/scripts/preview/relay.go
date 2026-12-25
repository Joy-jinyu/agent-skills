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
	"strings"
	"sync"
	"syscall"
	"time"
)

// taskPollEvery is how often the relay looks for task requests from the console, unless --poll says otherwise.
const taskPollEvery = 3 * time.Second

// relayLogName is the file under the data directory where the relay notes its errors (task poll, wake words, messages), once
// per distinct error; they never go to stdout or stderr, which an agent may read as one stream.
const relayLogName = "listen.log"

// runListenRelay is listen.sh's only stdout writer. It copies the message loop's lines from a FIFO and adds the
// console's task requests (autopilot_task lines), so every line goes out whole: pipe writes from two processes are
// atomic only up to 512 bytes on macOS, and longer lines would mix. The user's own messages (_self lines) go out only
// as WAKE lines, when they hold a wake word (see wake.go); the rest is dropped. A task is marked emitted only after
// its line was written; the first poll prints every queued task again (a restarted listener repeats unclaimed
// requests). When stdout fails it stops the listener (SIGTERM to --listener); it exits when the FIFO ends or the
// listener is gone.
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
	rec := startRecorder(*homeFlag)
	defer rec.stop()
	// listen.sh stops the relay with SIGTERM. The main loop may be blocked on stdout then, so the messages still queued
	// or still in the FIFO are stored from here.
	lines := make(chan string)
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		<-term
		for end, open := time.After(relayDrain), true; open; {
			select {
			case line, ok := <-lines:
				if open = ok; ok {
					rec.add(line)
				}
			case <-end:
				open = false
			}
		}
		rec.stop()
		os.Exit(0)
	}()
	go readLines(*from, lines, func(err error) { appendRelayLog(r.root, "read: "+err.Error()) })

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
			if strings.HasPrefix(line, selfLinePrefix) {
				rec.add(line)
				if line, ok = r.wakeLine(line); !ok {
					continue
				}
				if !r.write(line) {
					return 1
				}
				continue
			}
			// Stored first: a message the agent never gets because stdout is gone must still reach the web console.
			rec.add(line)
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

// openStore opens the store on first use; a failure is logged (with what) and retried by the next caller.
func (r *relay) openStore(what string) bool {
	if r.store != nil {
		return true
	}
	s, err := openStore(r.root)
	if err != nil {
		r.logOnce(what, err)
		return false
	}
	r.store = s
	return true
}

// recorder stores the lines' messages for the web console on its own goroutine and database connection, so a busy
// database never delays what the agent gets. A failure is only logged.
type recorder struct {
	relay relay // its store and log only
	lines chan string
	done  chan struct{}

	mu      sync.Mutex
	stopped bool // lines is closed
}

const (
	recorderQueue = 1000
	// relayDrain is how long a stopped relay reads on when its FIFO does not end.
	relayDrain = time.Second
	// recorderDrain bounds how long the listener's exit waits for messages not stored yet.
	recorderDrain = 6 * time.Second
)

func startRecorder(root string) *recorder {
	rec := &recorder{relay: relay{root: root}, lines: make(chan string, recorderQueue), done: make(chan struct{})}
	go func() {
		defer close(rec.done)
		defer rec.relay.close()
		for line := range rec.lines {
			if !rec.relay.openStore("messages") {
				continue
			}
			if err := rec.relay.store.RecordListenLine(line, time.Now()); err != nil {
				rec.relay.logOnce("messages", err)
			}
		}
	}()
	return rec
}

func (rec *recorder) add(line string) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	select {
	case rec.lines <- line:
	default:
		appendRelayLog(rec.relay.root, "messages: queue full, one message not stored")
	}
}

func (rec *recorder) stop() {
	rec.mu.Lock()
	if !rec.stopped {
		rec.stopped = true
		close(rec.lines)
	}
	rec.mu.Unlock()
	select {
	case <-rec.done:
	case <-time.After(recorderDrain):
	}
}

// ownPostPoll is how often the relay re-checks a draft being posted in the message's channel, for at most
// ownPostWait; after that the message counts as the user's own.
const (
	ownPostPoll = 100 * time.Millisecond
	ownPostWait = 10 * time.Second
)

// wakeLine turns the user's own message into a WAKE line when it holds a wake word, read from the store for each
// message so a change applies at once. ok is false when the line is to be dropped: no wake word, a draft the
// autopilot posted (it would wake the autopilot again), or the words cannot be read (logged).
func (r *relay) wakeLine(self string) (string, bool) {
	if !r.openStore("wake words") {
		return "", false
	}
	words, err := r.store.WakeWords()
	if err != nil {
		r.logOnce("wake words", err)
		return "", false
	}
	msg, err := parseSelfLine(self)
	if err != nil {
		r.logOnce("wake words", err)
		return "", false
	}
	line, ok, err := msg.wakeEventLine(words)
	if err != nil {
		r.logOnce("wake words", err)
	}
	if !ok || r.autopilotPost(msg) {
		return "", false
	}
	return line, true
}

// autopilotPost reports whether msg is a draft the autopilot posted. Slack can echo a post before its sender records
// the ts, so while a draft in that channel is being posted it waits (ownPostWait at most) for the outcome.
func (r *relay) autopilotPost(msg selfMessage) bool {
	for deadline := time.Now().Add(ownPostWait); ; time.Sleep(ownPostPoll) {
		posted, sending, err := r.store.postedDraft(msg.Channel, msg.TS, time.Now())
		if err != nil {
			r.logOnce("wake words", err)
			return false
		}
		if posted || !sending || time.Now().After(deadline) {
			return posted
		}
	}
}

// pollTasks prints the queued tasks not printed yet. A database error is logged and retried on the next tick; only a
// failed write ends the relay.
func (r *relay) pollTasks() bool {
	if !r.openStore("task poll") {
		return true
	}
	tasks, err := r.store.QueuedTaskEvents(r.reset)
	if err != nil {
		r.logOnce("task poll", err)
		return true
	}
	r.reset, r.lastErr = false, ""
	for _, t := range tasks {
		if !r.write(taskEventLine(t)) {
			return false
		}
		if err := r.store.MarkTaskEmitted(t.ID); err != nil {
			// Printed but not marked: the next poll prints it again, and the agent's claim drops the repeat.
			r.logOnce("task poll", err)
		}
	}
	return true
}

// logOnce appends "what: err" to the relay log unless it repeats the last entry.
func (r *relay) logOnce(what string, err error) {
	if msg := what + ": " + err.Error(); msg != r.lastErr {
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
	_, _ = fmt.Fprintf(f, "%s %s\n", nowTimestamp(), msg)
}

func taskEventLine(t Task) string {
	line, _ := json.Marshal(taskEvent{Type: "autopilot_task", TaskID: strconv.FormatInt(t.ID, 10), DraftID: t.DraftID, Note: t.Note})
	return string(line) + "\n"
}
