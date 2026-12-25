package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Deleting what the autopilot stored on this machine. Nothing here touches Slack, the settings or local.md.

// stateDraftSeqFloor is "<YYYYMMDD>-<n>": the highest draft number deleted that day. New drafts count on from it, so a
// deleted draft's id is never given to another one while the agent or a notification still refers to it.
const stateDraftSeqFloor = "draft_seq_floor"

// deletableDraft leaves out drafts being posted and drafts whose task is with the agent, which still need their row.
const deletableDraft = `status <> 'sending' AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.draft_id = drafts.id AND t.status IN ('queued', 'running'))`

func draftSeqFloor(q dbtx, datePrefix string) (int, error) {
	raw, err := readState(q, stateDraftSeqFloor)
	if err != nil {
		return 0, err
	}
	day, n, _ := strings.Cut(raw, "-")
	if day != datePrefix {
		return 0, nil
	}
	return strconv.Atoi(n)
}

// deleteDrafts deletes the deletable drafts matching where, with their tasks, and reports how many went.
func deleteDrafts(tx dbtx, where string, args ...any) (int, error) {
	today := time.Now().Format("20060102")
	floor, err := draftSeqFloor(tx, today)
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(`SELECT id, seq FROM drafts WHERE `+deletableDraft+` AND `+where, args...)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		var seq int
		if err := rows.Scan(&id, &seq); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
		if strings.HasPrefix(id, today+"-") {
			floor = max(floor, seq)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		for _, stmt := range []string{
			`DELETE FROM tasks WHERE draft_id = ?`,
			`DELETE FROM drafts WHERE id = ?`,
			`DELETE FROM app_state WHERE key = 'current_draft_id' AND value = ?`,
		} {
			if _, err := tx.Exec(stmt, id); err != nil {
				return 0, err
			}
		}
	}
	if floor > 0 {
		if err := writeState(tx, stateDraftSeqFloor, fmt.Sprintf("%s-%d", today, floor)); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

func (s *Store) DeleteDraft(id string) error {
	return s.immediateTx(func(tx dbtx) error {
		n, err := deleteDrafts(tx, `id = ?`, id)
		if err == nil && n == 0 {
			err = errors.New(T("web.err.busyDraft"))
		}
		return err
	})
}

func (s *Store) DeleteMessages(ids ...int64) error {
	return s.immediateTx(func(tx dbtx) error {
		for _, id := range ids {
			if _, err := tx.Exec(`DELETE FROM messages WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// ClearData deletes every message, every deletable draft and the cached names of people. It reports how many drafts
// had to stay.
func (s *Store) ClearData() (kept int, err error) {
	// Overwrite the deleted rows, so their text does not linger in the file.
	if _, err := s.db.Exec(`PRAGMA secure_delete = ON`); err != nil {
		return 0, err
	}
	err = s.immediateTx(func(tx dbtx) error {
		if _, err := deleteDrafts(tx, `1 = 1`); err != nil {
			return err
		}
		for _, table := range []string{"messages", "user_names"} {
			if _, err := tx.Exec(`DELETE FROM ` + table); err != nil {
				return err
			}
		}
		return tx.QueryRow(`SELECT COUNT(*) FROM drafts`).Scan(&kept)
	})
	if err != nil {
		return 0, err
	}
	// The write-ahead log still holds old pages; another process using the database may keep it from being emptied now,
	// and it is then overwritten in normal use.
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return kept, nil
}
