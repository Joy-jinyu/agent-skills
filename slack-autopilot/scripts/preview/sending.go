package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// stuckAfter: a 'sending' draft claimed longer ago than this counts as stuck. Before that a sender may still be
// posting it, so skip and release are refused: releasing an in-flight draft let it be posted twice. It is wall-clock
// time while slackctlTimeout is monotonic (it stops while the machine sleeps), hence the wide margin.
const stuckAfter = 5 * time.Minute

// slackctlTimeout bounds one post so a sender is surely gone before stuckAfter; a timeout is an ordinary failure.
// slackctlWaitDelay stops Wait from hanging on children that keep slackctl's pipes open after it is killed.
var (
	slackctlTimeout   = 60 * time.Second
	slackctlWaitDelay = 5 * time.Second
)

// postedUnrecordedError means Slack accepted the message but marking it sent failed; the draft stays in 'sending'.
type postedUnrecordedError struct {
	ts  string
	err error
}

func (e *postedUnrecordedError) Error() string {
	return fmt.Sprintf("posted to Slack (ts=%s) but not recorded as sent: %v; check Slack", e.ts, e.err)
}

func (e *postedUnrecordedError) Unwrap() error { return e.err }

// uncertainSendError means the message may or may not have reached Slack (timeout, crash, unreadable answer).
// The draft stays in 'sending' so nothing re-posts it; after stuckAfter the user checks Slack, then skips or releases it.
type uncertainSendError struct {
	err error
}

func (e *uncertainSendError) Error() string {
	return fmt.Sprintf("send uncertain: %v; check Slack before resending", e.err)
}

func (e *uncertainSendError) Unwrap() error { return e.err }

func checkSendable(d Draft) error {
	if strings.TrimSpace(d.Meta.Channel) == "" {
		return errors.New("draft has no channel")
	}
	if strings.TrimSpace(d.Body) == "" {
		return errors.New("draft body is empty")
	}
	return nil
}

func stuckCutoff(now time.Time) string {
	return now.UTC().Add(-stuckAfter).Format(autoSendLayout)
}

// sendingStuck reports whether a 'sending' draft was claimed long enough ago to count as stuck.
// A missing or unreadable claim time counts as stuck, since nothing shows a sender is still on it.
func sendingStuck(d Draft, now time.Time) bool {
	if d.Status != "sending" {
		return false
	}
	t, err := time.Parse(autoSendLayout, d.ClaimedAt)
	if err != nil {
		return true
	}
	return now.Sub(t) >= stuckAfter
}

func stillSendingError(d Draft, now time.Time) error {
	return fmt.Errorf("still sending (claimed %ds ago); wait", claimAge(d, now))
}

// claimAge is how many seconds ago a 'sending' draft was claimed.
func claimAge(d Draft, now time.Time) int {
	t, _ := time.Parse(autoSendLayout, d.ClaimedAt)
	return int(now.Sub(t).Seconds())
}

// refuseInFlight returns the "still sending" error for a draft a sender may still be posting, else nil.
func (s *Store) refuseInFlight(id string) error {
	d, err := s.GetDraft(id)
	if err != nil {
		return fmt.Errorf("draft does not exist: %s", id)
	}
	now := time.Now()
	if d.Status == "sending" && !sendingStuck(d, now) {
		return draftRefusal{stillSendingError(d, now)}
	}
	return nil
}

// claimForSend moves a pending draft to 'sending' so only one sender (TUI, CLI or review-nag) posts it, and returns
// the claim token that sender must present to record the outcome; "" means another sender or the user got there first.
// A non-empty dueBy (auto-send) also requires the draft to be scheduled within [staleBefore, dueBy].
func (s *Store) claimForSend(id, dueBy, staleBefore string) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("create claim token: %w", err)
	}
	token := hex.EncodeToString(raw)
	query := `UPDATE drafts SET status = 'sending', claimed_at = ?, claim_token = ? WHERE id = ? AND status = 'pending'`
	args := []any{time.Now().UTC().Format(autoSendLayout), token, id}
	if dueBy != "" {
		query += ` AND auto_send_at <> '' AND auto_send_at <= ? AND auto_send_at >= ?`
		args = append(args, dueBy, staleBefore)
	}
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return "", err
	}
	return token, nil
}

// ReleaseSending is for a stuck 'sending' draft after the user checked Slack and found it was not posted.
func (s *Store) ReleaseSending(id string) error {
	res, err := s.db.Exec(`
		UPDATE drafts SET status = 'pending', auto_send_at = '', auto_send_cancelled = 1, updated_at = ?
		WHERE id = ? AND status = 'sending' AND (claimed_at = '' OR claimed_at <= ?)
	`, nowTimestamp(), id, stuckCutoff(time.Now()))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	if err := s.refuseInFlight(id); err != nil {
		return err
	}
	return fmt.Errorf("draft %s is not stuck in sending", id)
}

// releaseFailedSend returns the draft to Pending with auto-send cancelled, so it is not retried on its own; it only
// touches the row while this sender still owns the claim, so a late failure cannot reset someone else's claim.
func (s *Store) releaseFailedSend(id, token string, cause error) error {
	if _, err := s.db.Exec(`
		UPDATE drafts SET status = 'pending', auto_send_at = '', auto_send_cancelled = 1, updated_at = ?
		WHERE id = ? AND status = 'sending' AND claim_token = ?
	`, nowTimestamp(), id, token); err != nil {
		return fmt.Errorf("%w (and returning the draft to pending failed: %v)", cause, err)
	}
	return cause
}

// postClaimed posts a draft claimed by claimForSend under token and marks it sent.
func (s *Store) postClaimed(d Draft, token string) (Draft, error) {
	if err := checkSendable(d); err != nil {
		return Draft{}, s.releaseFailedSend(d.ID, token, err)
	}
	args := []string{"message", "send", d.Meta.Channel, d.Body}
	if d.Meta.ThreadTS != "" {
		args = append(args, "--thread-ts", d.Meta.ThreadTS)
	}
	// Parse stdout only: warnings on stderr would break JSON parsing, so a sent message would look failed and a retry would post it twice.
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), slackctlTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "slackctl", args...)
	cmd.WaitDelay = slackctlWaitDelay
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		// slackctl never ran, so nothing reached Slack.
		return Draft{}, s.releaseFailedSend(d.ID, token, fmt.Errorf("slackctl could not start: %w", err))
	}
	runErr := cmd.Wait()
	detail := strings.TrimSpace(strings.TrimSpace(stderr.String()) + " " + strings.TrimSpace(stdout.String()))

	var resp struct {
		OK    *bool  `json:"ok"`
		TS    string `json:"ts"`
		Error string `json:"error"`
	}
	parsed := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp) == nil
	switch {
	case parsed && resp.OK != nil && !*resp.OK:
		// Slack answered and refused: definitely not posted.
		return Draft{}, s.releaseFailedSend(d.ID, token, fmt.Errorf("send failed: %s", detail))
	case ctx.Err() != nil:
		return Draft{}, &uncertainSendError{err: fmt.Errorf("slackctl timed out after %s", slackctlTimeout)}
	case runErr != nil:
		return Draft{}, &uncertainSendError{err: fmt.Errorf("slackctl failed: %v: %s", runErr, detail)}
	case !parsed || resp.OK == nil:
		// Without an explicit ok we cannot tell whether Slack took the message.
		return Draft{}, &uncertainSendError{err: fmt.Errorf("unreadable slackctl output: %s", detail)}
	}

	// Record even if the machine slept and the claim now looks stuck: the token guard rejects us if it was released.
	if err := s.MarkSent(d.ID, token, resp.TS); err != nil {
		return Draft{}, &postedUnrecordedError{ts: resp.TS, err: err}
	}
	d.Status = "sent"
	d.SentTS = resp.TS
	d.SentAt = nowTimestamp()
	return d, nil
}
