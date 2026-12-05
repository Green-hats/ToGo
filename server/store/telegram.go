package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ErrCodeExpired is a link code that was already used or is past its time.
var ErrCodeExpired = errors.New("store: telegram link code expired")

// TelegramLink is one account bound to one chat.
type TelegramLink struct {
	UserID   string
	ChatID   int64
	Username string
	LinkedAt time.Time
}

// Meta reads a small server-side value, or "" when it was never set.
func (s *Store) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetMeta writes a small server-side value.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// CreateTelegramCode stores a one-time start code. A user only has one live
// code: asking again replaces the previous one.
func (s *Store) CreateTelegramCode(ctx context.Context, userID, code string, expires time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_codes WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO telegram_codes (code, user_id, expires_at) VALUES (?, ?, ?)`,
		code, userID, millis(expires)); err != nil {
		return err
	}
	return tx.Commit()
}

// TelegramLinkByUser returns the chat bound to the account.
func (s *Store) TelegramLinkByUser(ctx context.Context, userID string) (TelegramLink, bool, error) {
	link, err := s.scanLink(s.db.QueryRowContext(ctx, `
SELECT user_id, chat_id, username, linked_at FROM telegram_links WHERE user_id = ?`, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return TelegramLink{}, false, nil
	}
	if err != nil {
		return TelegramLink{}, false, err
	}
	return link, true, nil
}

// UserByTelegramChat returns the account bound to a chat, or ok false when
// the chat has never linked.
func (s *Store) UserByTelegramChat(ctx context.Context, chatID int64) (string, bool, error) {
	var userID string
	err := s.db.QueryRowContext(ctx, `SELECT user_id FROM telegram_links WHERE chat_id = ?`, chatID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return userID, true, nil
}

// RedeemTelegramCode binds chatID to the user who minted code. The code works
// once. A chat that was linked to someone else moves; an account that was
// linked to another chat replaces that chat.
func (s *Store) RedeemTelegramCode(ctx context.Context, code string, chatID int64, username string, now time.Time) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var userID string
	var expires int64
	err = tx.QueryRowContext(ctx, `SELECT user_id, expires_at FROM telegram_codes WHERE code = ?`, code).Scan(&userID, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrCodeExpired
	}
	if err != nil {
		return "", err
	}
	if fromMillis(expires).Before(now) {
		_, _ = tx.ExecContext(ctx, `DELETE FROM telegram_codes WHERE code = ?`, code)
		_ = tx.Commit()
		return "", ErrCodeExpired
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_codes WHERE code = ?`, code); err != nil {
		return "", err
	}
	// One chat, one account, and one account, one chat.
	if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_links WHERE user_id = ? OR chat_id = ?`, userID, chatID); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO telegram_links (user_id, chat_id, username, linked_at) VALUES (?, ?, ?, ?)`,
		userID, chatID, strings.TrimPrefix(username, "@"), millis(now)); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return userID, nil
}

// DeleteTelegramLink unbinds the account. The chat is ignored afterwards.
func (s *Store) DeleteTelegramLink(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM telegram_links WHERE user_id = ?`, userID)
	return err
}

// SeenUpdate reports whether this Telegram update was already handled, and
// records it when it was not. The bot calls this before acting, so a replay
// after a restart does not create the task twice.
func (s *Store) SeenUpdate(ctx context.Context, updateID int64, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
INSERT INTO telegram_updates (update_id, seen_at) VALUES (?, ?)
ON CONFLICT(update_id) DO NOTHING`, updateID, millis(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 0, nil
}

// Pending is a chat waiting for a follow-up, such as a new time.
type Pending struct {
	ChatID    int64
	UserID    string
	Action    string
	TaskID    string
	ExpiresAt time.Time
}

// SetPending remembers that the next message in the chat answers action.
func (s *Store) SetPending(ctx context.Context, p Pending) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO telegram_pending (chat_id, user_id, action, task_id, expires_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(chat_id) DO UPDATE SET
	user_id = excluded.user_id, action = excluded.action, task_id = excluded.task_id, expires_at = excluded.expires_at`,
		p.ChatID, p.UserID, p.Action, p.TaskID, millis(p.ExpiresAt))
	return err
}

// TakePending returns the chat's pending action and deletes it. An expired
// row is deleted and reported as absent.
func (s *Store) TakePending(ctx context.Context, chatID int64, now time.Time) (Pending, bool, error) {
	var p Pending
	var expires int64
	err := s.db.QueryRowContext(ctx, `
SELECT chat_id, user_id, action, task_id, expires_at FROM telegram_pending WHERE chat_id = ?`, chatID).
		Scan(&p.ChatID, &p.UserID, &p.Action, &p.TaskID, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Pending{}, false, nil
	}
	if err != nil {
		return Pending{}, false, err
	}
	p.ExpiresAt = fromMillis(expires)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM telegram_pending WHERE chat_id = ?`, chatID)
	if p.ExpiresAt.Before(now) {
		return Pending{}, false, nil
	}
	return p, true, nil
}

func (s *Store) scanLink(row *sql.Row) (TelegramLink, error) {
	var link TelegramLink
	var linked int64
	if err := row.Scan(&link.UserID, &link.ChatID, &link.Username, &linked); err != nil {
		return TelegramLink{}, err
	}
	link.LinkedAt = fromMillis(linked)
	return link, nil
}
