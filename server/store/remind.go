package store

import (
	"context"
	"strings"
	"time"

	"togo/shared"
)

// DueReminder is a task whose reminder time has arrived, plus the bits the
// scheduler needs that are not part of the synced task: who owns it, and the
// series slot a snooze should return to.
type DueReminder struct {
	UserID   string
	Task     shared.Task
	ResumeAt time.Time
}

// DueReminders returns tasks that should be considered now. A reminder already
// marked sent for this exact occurrence is left out, so a restart does not
// send it again. An unsent claim (a send that did not finish) is included.
func (s *Store) DueReminders(ctx context.Context, now time.Time, limit int) ([]DueReminder, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT t.user_id, t.id, t.title, t.notes, t.status, t.priority, t.due_at, t.remind_at, t.remind_repeat,
	t.tags, t.list, t.done_at, t.source, t.created_at, t.updated_at, t.deleted_at, t.remind_resume_at
FROM tasks t
WHERE t.deleted_at = 0
	AND t.status NOT IN ('done', 'archived')
	AND t.remind_at > 0
	AND t.remind_at <= ?
	AND NOT EXISTS (
		SELECT 1 FROM reminder_fires f
		WHERE f.user_id = t.user_id AND f.task_id = t.id AND f.occurrence = t.remind_at AND f.sent = 1
	)
ORDER BY t.remind_at, t.user_id, t.id
LIMIT ?`, millis(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DueReminder
	for rows.Next() {
		var item DueReminder
		var status, tags, source string
		var priority int
		var due, remind, done, created, updated, deleted, resume int64
		if err := rows.Scan(&item.UserID, &item.Task.ID, &item.Task.Title, &item.Task.Notes, &status, &priority,
			&due, &remind, &item.Task.RemindRepeat, &tags, &item.Task.List, &done, &source, &created, &updated, &deleted, &resume); err != nil {
			return nil, err
		}
		item.Task.Status = shared.Status(status)
		item.Task.Priority = shared.Priority(priority)
		item.Task.DueAt = fromMillis(due)
		item.Task.RemindAt = fromMillis(remind)
		item.Task.DoneAt = fromMillis(done)
		item.Task.Source = source
		item.Task.CreatedAt = fromMillis(created)
		item.Task.UpdatedAt = fromMillis(updated)
		item.Task.DeletedAt = fromMillis(deleted)
		item.ResumeAt = fromMillis(resume)
		if tags != "" {
			item.Task.Tags = splitTags(tags)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func splitTags(tags string) []string {
	if tags == "" {
		return nil
	}
	return strings.Split(tags, "\x1f")
}

// ClaimReminder inserts the occurrence if this process has not handled it.
// alreadySent is true when a previous run finished it, including across a
// restart. A claim left unsent (sent = 0) is a retry, and alreadySent is false.
func (s *Store) ClaimReminder(ctx context.Context, userID, taskID string, occurrence int64, now time.Time) (alreadySent bool, err error) {
	res, err := s.db.ExecContext(ctx, `
INSERT INTO reminder_fires (user_id, task_id, occurrence, sent, fired_at)
VALUES (?, ?, ?, 0, ?)
ON CONFLICT(user_id, task_id, occurrence) DO NOTHING`, userID, taskID, occurrence, millis(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 1 {
		return false, nil
	}
	var sent int
	err = s.db.QueryRowContext(ctx, `
SELECT sent FROM reminder_fires WHERE user_id = ? AND task_id = ? AND occurrence = ?`,
		userID, taskID, occurrence).Scan(&sent)
	if err != nil {
		return false, err
	}
	return sent == 1, nil
}

// CompleteReminder marks the occurrence sent and, when next is non-zero,
// moves the task's reminder forward. Both writes commit together, so a
// restart cannot send the occurrence again and also cannot skip the move.
//
// The task update matches the occurrence we fired. A newer edit of remind_at
// wins and is left alone.
func (s *Store) CompleteReminder(ctx context.Context, userID, taskID string, occurrence int64, next, resume, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
UPDATE reminder_fires SET sent = 1, fired_at = ?
WHERE user_id = ? AND task_id = ? AND occurrence = ?`, millis(now), userID, taskID, occurrence); err != nil {
		return err
	}
	if !next.IsZero() {
		task, clocks, found, err := loadTaskTx(ctx, tx, userID, taskID)
		if err != nil {
			return err
		}
		// A newer edit of the reminder, or a deletion, wins over this step.
		if found && !task.Deleted() && millis(task.RemindAt) == occurrence {
			rev, err := allocRevTx(ctx, tx, userID)
			if err != nil {
				return err
			}
			task.RemindAt = next
			task.Rev = rev
			task.UpdatedAt = bumpTime(s.Now(), task.UpdatedAt)
			clocks = shared.StampClocks(clocks, []string{shared.FieldRemindAt}, rev, true)
			if err := saveTaskTx(ctx, tx, userID, task, clocks, true); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET remind_resume_at = ? WHERE user_id = ? AND id = ?`, millis(resume), userID, taskID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// SnoozeReminder moves a reminder to next and remembers resume, the series
// slot the snooze should return to. resume may be zero for a one-shot.
func (s *Store) SnoozeReminder(ctx context.Context, userID, taskID string, next, resume, now time.Time) error {
	task, err := s.TaskByID(ctx, userID, taskID)
	if err != nil {
		return err
	}
	if task.Deleted() || task.Status == shared.StatusDone || task.Status == shared.StatusArchived {
		return ErrNoRows
	}
	_ = now
	return s.MoveReminder(ctx, userID, taskID, next, resume)
}

// SetUserTZ stores the IANA zone a client reported. An empty zone is ignored,
// so a device that does not know its zone does not wipe a good one.
func (s *Store) SetUserTZ(ctx context.Context, userID, tz string) error {
	if tz == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE users SET tz = ? WHERE id = ?`, tz, userID)
	return err
}

// UserTZ returns the user's zone, or "" when they have not sent one.
func (s *Store) UserTZ(ctx context.Context, userID string) (string, error) {
	var tz string
	err := s.db.QueryRowContext(ctx, `SELECT tz FROM users WHERE id = ?`, userID).Scan(&tz)
	return tz, err
}

// ListTasks returns a user's live tasks, tombstones left out.
func (s *Store) ListTasks(ctx context.Context, userID string) ([]shared.Task, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at, rev
FROM tasks WHERE user_id = ? AND deleted_at = 0
ORDER BY CASE WHEN due_at = 0 THEN 1 ELSE 0 END, due_at, created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []shared.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TaskResume returns the series slot a snooze is holding, or the zero time.
func (s *Store) TaskResume(ctx context.Context, userID, taskID string) (time.Time, error) {
	var ms int64
	err := s.db.QueryRowContext(ctx, `SELECT remind_resume_at FROM tasks WHERE user_id = ? AND id = ?`, userID, taskID).Scan(&ms)
	if err != nil {
		return time.Time{}, err
	}
	return fromMillis(ms), nil
}
