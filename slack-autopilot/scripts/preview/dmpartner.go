package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// dmLookupTimeout bounds each slackctl call made while looking up who a DM is with.
var dmLookupTimeout = 15 * time.Second

const dmLookupMessages = 50

// errNoDMPartner means the recent messages in the DM are all from the user (or from bots).
var errNoDMPartner = fmt.Errorf("no message from the other person in the last %d", dmLookupMessages)

// lookupDMPartner returns the user a DM channel is with: the author of a recent message there who is not the user.
func lookupDMPartner(channel string) (string, error) {
	var me struct {
		UserID string `json:"user_id"`
	}
	if err := runSlackctlJSON(&me, "auth", "test"); err != nil {
		return "", err
	}
	if me.UserID == "" {
		return "", errors.New("slackctl auth test returned no user_id")
	}
	var msgs []struct {
		User string `json:"user"`
	}
	if err := runSlackctlJSON(&msgs, "message", "list", channel, "--limit", fmt.Sprint(dmLookupMessages)); err != nil {
		return "", err
	}
	for _, msg := range msgs {
		if msg.User != me.UserID && msg.User != "USLACKBOT" && reUserID.MatchString(msg.User) {
			return msg.User, nil
		}
	}
	return "", errNoDMPartner
}

func runSlackctlJSON(out any, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), dmLookupTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "slackctl", args...)
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("slackctl %s: %w %s", strings.Join(args[:2], " "), err, strings.TrimSpace(stderr.String()))
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("slackctl %s: unreadable output: %w", strings.Join(args[:2], " "), err)
	}
	return nil
}

// SetRecipientUser records who a draft answers when it has no user ID yet; an existing ID is never overwritten.
// It re-evaluates countdowns in the same transaction, so an existing rule for that person starts this draft's countdown.
func (s *Store) SetRecipientUser(id, user string) (Draft, countdownChanges, error) {
	if err := validateAutosendTarget("user", user); err != nil {
		return Draft{}, countdownChanges{}, err
	}
	changes, err := s.inAutosendTx(func(tx dbtx) error {
		_, err := tx.Exec(`UPDATE drafts SET recipient_user = ? WHERE id = ? AND recipient_user = ''`, user, id)
		return err
	})
	if err != nil {
		return Draft{}, countdownChanges{}, err
	}
	d, err := s.GetDraft(id)
	return d, changes, err
}
