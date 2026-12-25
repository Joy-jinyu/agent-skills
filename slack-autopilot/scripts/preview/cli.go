package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func readStdinOrValue(v string) (string, error) {
	if v != "-" {
		return v, nil
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(data), "\n"), nil
}

func runCLI(root string, args []string) int {
	if len(args) == 0 {
		return runPreview(root)
	}

	switch args[0] {
	case "preview":
		fs := flag.NewFlagSet("preview", flag.ContinueOnError)
		homeFlag := fs.String("home", root, "autopilot data directory")
		if _, err := parseFlagsAnyOrder(fs, args[1:]); err != nil {
			return 2
		}
		return runPreview(*homeFlag)
	case "draft":
		return runDraftCLI(root, args[1:])
	case "notify":
		return runNotifyCLI(root, args[1:])
	case "autosend":
		return runAutosendCLI(root, args[1:])
	case "lang":
		return runLangCLI(root, args[1:])
	case "listen":
		return runListenCLI(root, args[1:])
	case "task":
		return runTaskCLI(root, args[1:])
	case "wake":
		return runWakeCLI(root, args[1:])
	case "web":
		return runWebCLI(root, args[1:])
	case "-h", "--help", "help":
		printRootUsage()
		return 0
	default:
		// Support top-level flags directly like `--home ...` or `-h` when launched via preview.sh.
		if strings.HasPrefix(args[0], "-") {
			fs := flag.NewFlagSet("preview", flag.ContinueOnError)
			homeFlag := fs.String("home", root, "autopilot data directory")
			if err := fs.Parse(args); err != nil {
				return 2
			}
			return runPreview(*homeFlag)
		}
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", args[0])
		printRootUsage()
		return 2
	}
}

func printRootUsage() {
	fmt.Println(`Usage: autopilot <command> [flags]

Commands:
  preview               Open the draft review TUI (default)
  web start [--no-open] Run the web console in the background and open it in the browser (unless its setting is off)
  web open [drafts|messages|settings]
                        Open the web console, starting it if needed
  web status|stop       Show whether it runs and its address (--json) / stop it
  web click-command     Print the command a clicked draft notification runs (for review-nag.sh)
  draft add             Add a pending draft to SQLite (--no-autosend: never auto-send it); it supersedes the other
                        pending drafts of its conversation (same thread, or a 1:1 DM's top level), unless --keep-others
  draft list            List drafts (--status pending|sent|skipped|all)
  draft show [id]       Show a draft (defaults to the current draft)
  draft current [id]    Get or set the current draft ID
  draft update [id]     Update a draft's body or metadata
  draft send [id]       Send a draft to Slack and mark it sent
  draft skip [id]       Mark a draft as skipped (also one stuck in sending)
  draft release <id>    Return a draft stuck in sending to pending (only after checking Slack shows no post)
  draft watch           Stream new pending drafts (for Monitor / reminders)
  notify [status]       Show reminder on/off and interval (--json for review-nag.sh)
  notify on|off         Turn reminders on / off
  notify interval <dur> Set reminder interval (90s, 5m or seconds; min 30 s)
  autosend [status]     Show auto-send switch, delay, rules and scheduled drafts (--json)
  autosend on|off       Turn auto-send on / off (rules are kept)
  autosend delay <dur>  Set the wait before an auto-send (90s, 2m or seconds; min 10 s)
  autosend add user <U…>|channel <C…|G…|D…>|all [--label <name>]
                        Send matching drafts automatically after the delay
  autosend remove user <U…>|channel <ID>|all
                        Remove a rule
  autosend cancel <id>  Stop one draft's countdown (it waits for your send again)
  autosend due          Send drafts whose countdown has ended (--json)
  notify message <kind> [<id> [<to>]]
                        Print a review-nag.sh notification in the console language
  lang [<code>]         Show or set the console and CLI language (en|zh-Hans|zh-Hant|ja|ko; --json)
  listen [status]       Show the Slack listener's connection state and last gap (--json)
  listen state <connected|disconnected|stopped|failed> [--detail text] [--pid N]
                        Record the listener state (written by listen.sh)
  listen checked --at <UTC>|--clear
                        Record the end of the last catch-up, or forget it on a deliberate stop
  listen relay --from <fifo> --listener <pid> [--poll <duration>]
                        listen.sh's only stdout writer: message lines plus autopilot_task lines
  task add <draft-id> [--note TEXT]
                        Hand a pending draft's task to the agent (refused while one is in progress)
  task claim <task-id> [--window T]
                        Take a queued task (fails if it is not queued, so only one agent works on it)
  task done|fail <task-id> --summary TEXT
                        Record the outcome (TEXT may be - for stdin)
  task list [--status queued,running|done|failed|active|all] · task show <task-id> (--json)
  task pending-events [--reset]
                        Print queued tasks not printed yet as autopilot_task lines
  task notify-due       Finished tasks not notified yet, marked notified (--json, for review-nag.sh)
  wake [list]           Show the wake words (--json); posting one in Slack asks the agent for a reply draft
  wake add|remove <word>
                        Add a wake word (no spaces, at most 32 characters) or remove one (any letter case)
  wake reset            Back to the default wake word, @autopilot`)
}

func parseFlagsAnyOrder(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	cur := args
	for len(cur) > 0 {
		if err := fs.Parse(cur); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		if rest[0] == "--" {
			pos = append(pos, rest[1:]...)
			break
		}
		pos = append(pos, rest[0])
		cur = rest[1:]
	}
	return pos, nil
}

func runDraftCLI(root string, args []string) int {
	if len(args) == 0 {
		printRootUsage()
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "add":
		return cmdDraftAdd(root, rest)
	case "list":
		return cmdDraftList(root, rest)
	case "show":
		return cmdDraftShow(root, rest)
	case "current":
		return cmdDraftCurrent(root, rest)
	case "update":
		return cmdDraftUpdate(root, rest)
	case "send":
		return cmdDraftSend(root, rest)
	case "skip":
		return cmdDraftSkip(root, rest)
	case "release":
		return cmdDraftRelease(root, rest)
	case "watch":
		return cmdDraftWatch(root, rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown draft subcommand: %s\n", sub)
		return 2
	}
}

func cmdDraftAdd(root string, args []string) int {
	fs := flag.NewFlagSet("draft add", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	to := fs.String("to", "", "recipient label")
	toUser := fs.String("to-user", "", "Slack user ID (U…) of the person this draft answers")
	channel := fs.String("channel", "", "Slack channel ID")
	threadTS := fs.String("thread-ts", "", "Slack thread_ts")
	source := fs.String("source", "", "source permalink")
	topic := fs.String("topic", "", "short topic slug")
	context := fs.String("context", "", "context section")
	evidence := fs.String("evidence", "", "evidence section")
	question := fs.String("question", "", "the triggering Slack message text, verbatim (may be multi-line, or - for stdin)")
	body := fs.String("body", "", "draft body text (or '-' for stdin)")
	file := fs.String("file", "", "read markdown draft from file (or '-' for stdin)")
	asJSON := fs.Bool("json", false, "output JSON")
	noAutosend := fs.Bool("no-autosend", false, "never auto-send this draft, whatever the rules (it waits for the user's send)")
	keepOthers := fs.Bool("keep-others", false, "keep the other pending drafts of this conversation (by default this draft supersedes them)")
	if _, err := parseFlagsAnyOrder(fs, args); err != nil {
		return 2
	}

	if *toUser != "" {
		if err := validateAutosendTarget("user", *toUser); err != nil {
			fmt.Fprintf(os.Stderr, "--to-user: %v\n", err)
			return 2
		}
	}

	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()

	var draft Draft
	if *file != "" {
		raw, err := readFileOrStdin(*file)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to read file: %v\n", err)
			return 1
		}
		pathHint := *file
		if pathHint == "-" {
			pathHint = ""
		}
		draft = parseMarkdownDraft(pathHint, "pending", time.Now(), raw)
		if *to != "" {
			draft.Meta.To = *to
		}
		if *channel != "" {
			draft.Meta.Channel = *channel
		}
		if *threadTS != "" {
			draft.Meta.ThreadTS = *threadTS
		}
		if *source != "" {
			draft.Meta.Source = *source
		}
		if *topic != "" {
			draft.Topic = *topic
		}
	} else {
		bodyText, err := readStdinOrValue(*body)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to read body: %v\n", err)
			return 1
		}
		ctxText, err := readStdinOrValue(*context)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to read context: %v\n", err)
			return 1
		}
		evText, err := readStdinOrValue(*evidence)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to read evidence: %v\n", err)
			return 1
		}
		draft = Draft{
			Topic:    *topic,
			Context:  ctxText,
			Evidence: evText,
			Body:     bodyText,
			Status:   "pending",
			Meta: DraftMeta{
				To:       *to,
				Channel:  *channel,
				ThreadTS: *threadTS,
				Source:   *source,
			},
		}
	}

	if *toUser != "" {
		draft.Meta.RecipientUser = *toUser
	}
	if *question != "" {
		v, err := readStdinOrValue(*question)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		draft.Question = strings.TrimRight(v, "\n")
	}
	// Saved with the insert, so no countdown ever starts, as after `autosend cancel`.
	draft.AutoSendCancelled = *noAutosend
	var created Draft
	res := supersedeResult{Superseded: []string{}, KeptForTask: []string{}}
	if *keepOthers {
		created, err = store.AddDraft(draft)
	} else {
		created, res, err = store.AddDraftSuperseding(draft)
		if res.Superseded == nil {
			res = supersedeResult{Superseded: []string{}, KeptForTask: []string{}}
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to save draft: %v\n", err)
		return 1
	}

	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(struct {
			Draft
			supersedeResult
		}{created, res})
		return 0
	}
	if left, ok := secondsUntil(created.AutoSendAt, time.Now()); ok {
		fmt.Println("⏱ " + T("cli.add.auto", secs(left), created.Meta.To, created.Topic, created.ID))
	} else {
		fmt.Println("📝 " + T("cli.add.queued", created.Meta.To, created.Topic, created.ID))
	}
	if len(res.Superseded) > 0 {
		fmt.Println("↪ " + T("cli.add.superseded", strings.Join(res.Superseded, ", ")))
	}
	if len(res.KeptForTask) > 0 {
		fmt.Println("⏳ " + T("cli.add.keptTask", strings.Join(res.KeptForTask, ", ")))
	}
	return 0
}

func readFileOrStdin(path string) (string, error) {
	if path == "-" {
		data, err := io.ReadAll(os.Stdin)
		return string(data), err
	}
	data, err := os.ReadFile(path)
	return string(data), err
}

func cmdDraftList(root string, args []string) int {
	fs := flag.NewFlagSet("draft list", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	status := fs.String("status", "pending", "filter status: pending|sent|skipped|all")
	asJSON := fs.Bool("json", false, "output JSON")
	if _, err := parseFlagsAnyOrder(fs, args); err != nil {
		return 2
	}

	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()

	drafts, err := store.ListDrafts(*status)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	if *asJSON {
		if drafts == nil {
			drafts = []Draft{}
		}
		_ = json.NewEncoder(os.Stdout).Encode(drafts)
		return 0
	}

	cur, _ := store.GetCurrentID()
	for i, d := range drafts {
		mark := " "
		if d.ID == cur {
			mark = "*"
		}
		fmt.Printf("%s %d. [%s] %s · %s (%s)\n", mark, i+1, d.ID, d.Meta.To, d.Topic, d.Status)
	}
	return 0
}

func cmdDraftShow(root string, args []string) int {
	fs := flag.NewFlagSet("draft show", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	asJSON := fs.Bool("json", false, "output JSON")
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

	var id string
	if len(pos) > 0 {
		id = pos[0]
	}
	if id == "" {
		id, err = store.GetCurrentID()
		if err != nil || id == "" {
			fmt.Fprintln(os.Stderr, "no draft ID given and no current draft selected")
			return 1
		}
	}

	d, err := store.GetDraft(id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to read draft: %v\n", err)
		return 1
	}

	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(d)
	} else {
		fmt.Print(d.RenderMarkdown())
	}
	return 0
}

func cmdDraftCurrent(root string, args []string) int {
	fs := flag.NewFlagSet("draft current", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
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

	if len(pos) == 0 {
		cur, err := store.GetCurrentID()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if cur == "" {
			return 1
		}
		fmt.Println(cur)
		return 0
	}

	target := pos[0]
	if target == "--clear" || target == "none" {
		if err := store.SetCurrentID(""); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}

	d, err := store.GetDraft(target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "draft not found: %s\n", target)
		return 1
	}
	if err := store.SetCurrentID(d.ID); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(d.ID)
	return 0
}

func cmdDraftUpdate(root string, args []string) int {
	fs := flag.NewFlagSet("draft update", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	to := fs.String("to", "", "new recipient")
	channel := fs.String("channel", "", "new channel")
	threadTS := fs.String("thread-ts", "", "new thread_ts")
	source := fs.String("source", "", "new source")
	context := fs.String("context", "", "new context")
	evidence := fs.String("evidence", "", "new evidence")
	question := fs.String("question", "", "new triggering message text, verbatim")
	body := fs.String("body", "", "new body (or '-' for stdin)")
	file := fs.String("file", "", "update from markdown file (or '-' for stdin)")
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

	var id string
	if len(pos) > 0 {
		id = pos[0]
	}
	if id == "" {
		id, err = store.GetCurrentID()
		if err != nil || id == "" {
			fmt.Fprintln(os.Stderr, "no draft ID given and no current draft selected")
			return 1
		}
	}

	d, err := store.GetDraft(id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "draft not found: %v\n", err)
		return 1
	}

	if *file != "" {
		raw, err := readFileOrStdin(*file)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to read file: %v\n", err)
			return 1
		}
		parsed := parseMarkdownDraft("", d.Status, time.Now(), raw)
		if parsed.Meta.To != "" {
			d.Meta.To = parsed.Meta.To
		}
		if parsed.Meta.Channel != "" {
			d.Meta.Channel = parsed.Meta.Channel
		}
		if parsed.Meta.ThreadTS != "" {
			d.Meta.ThreadTS = parsed.Meta.ThreadTS
		}
		if parsed.Meta.Source != "" {
			d.Meta.Source = parsed.Meta.Source
		}
		if parsed.Context != "" {
			d.Context = parsed.Context
		}
		if parsed.Evidence != "" {
			d.Evidence = parsed.Evidence
		}
		if parsed.Body != "" {
			d.Body = parsed.Body
		}
	}

	if *to != "" {
		d.Meta.To = *to
	}
	if *channel != "" {
		d.Meta.Channel = *channel
	}
	if *threadTS != "" {
		d.Meta.ThreadTS = *threadTS
	}
	if *source != "" {
		d.Meta.Source = *source
	}
	if *context != "" {
		v, err := readStdinOrValue(*context)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		d.Context = v
	}
	if *evidence != "" {
		v, err := readStdinOrValue(*evidence)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		d.Evidence = v
	}
	if *question != "" {
		v, err := readStdinOrValue(*question)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		d.Question = strings.TrimRight(v, "\n")
	}
	if *body != "" {
		v, err := readStdinOrValue(*body)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		d.Body = v
	}

	if err := store.UpdateDraft(d); err != nil {
		fmt.Fprintf(os.Stderr, "update failed: %v\n", err)
		return 1
	}
	fmt.Println(T("cli.updated", d.ID))
	return 0
}

func cmdDraftSend(root string, args []string) int {
	fs := flag.NewFlagSet("draft send", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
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

	var id string
	if len(pos) > 0 {
		id = pos[0]
	}

	sent, err := store.SendDraft(id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	threadLabel := sent.Meta.ThreadTS
	if threadLabel == "" {
		threadLabel = "none"
	}
	fmt.Println(T("cli.sent", sent.ID, sent.Meta.Channel, threadLabel, sent.SentTS))
	return 0
}

func cmdDraftSkip(root string, args []string) int {
	fs := flag.NewFlagSet("draft skip", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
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

	var id string
	if len(pos) > 0 {
		id = pos[0]
	}
	if id == "" {
		id, err = store.GetCurrentID()
		if err != nil || id == "" {
			fmt.Fprintln(os.Stderr, "no draft ID given and no current draft selected")
			return 1
		}
	}
	if err := store.MarkSkipped(id); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(T("cli.skipped", id))
	return 0
}

func cmdDraftRelease(root string, args []string) int {
	fs := flag.NewFlagSet("draft release", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	pos, err := parseFlagsAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		fmt.Fprintln(os.Stderr, "usage: autopilot draft release <id>")
		return 2
	}

	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()

	if err := store.ReleaseSending(pos[0]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(T("cli.released", pos[0]))
	return 0
}

func cmdDraftWatch(root string, args []string) int {
	fs := flag.NewFlagSet("draft watch", flag.ContinueOnError)
	homeFlag := fs.String("home", root, "autopilot data directory")
	interval := fs.Duration("interval", 2*time.Second, "poll fallback interval")
	once := fs.Bool("once", false, "emit current pending drafts and exit")
	if _, err := parseFlagsAnyOrder(fs, args); err != nil {
		return 2
	}

	store, err := openCLIStore(*homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer store.Close()

	seen := map[string]string{}
	emit := func() {
		drafts, err := store.ListDrafts("pending")
		if err != nil {
			return
		}
		for _, d := range drafts {
			if prev, ok := seen[d.ID]; ok && prev == d.UpdatedAt {
				continue
			}
			seen[d.ID] = d.UpdatedAt
			fmt.Printf("%s\t%s\t%s\t%s\n", d.ID, d.Meta.To, d.Topic, d.Meta.Created)
		}
	}

	emit()
	if *once {
		return 0
	}

	w, watchCh, err := startWatcher(*homeFlag)
	if err == nil {
		defer w.Close()
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()

	for {
		select {
		case <-sigCh:
			return 0
		case _, ok := <-watchCh:
			if !ok {
				watchCh = nil
				continue
			}
			emit()
		case <-ticker.C:
			emit()
		}
	}
}
