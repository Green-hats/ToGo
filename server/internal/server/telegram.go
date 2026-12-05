package server

import (
	"net/http"
	"strings"
	"time"

	"togo/server/internal/telegram"
	"togo/shared"
)

const telegramCodeTTL = 15 * time.Minute

// handleTelegramConnect mints a one-time deep link. The user opens it, taps
// Start, and the bot's long poll binds that chat to this account.
func (s *Server) handleTelegramConnect(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.cfg.TelegramToken) == "" && s.cfg.BotUsername == nil {
		writeError(w, http.StatusServiceUnavailable, shared.ErrCodeUpstream, "服务器还没有配置 Telegram。")
		return
	}
	user := authedUser(r)
	code := telegram.NewLinkCode()
	expires := s.now().UTC().Add(telegramCodeTTL)
	if err := s.cfg.Store.CreateTelegramCode(r.Context(), user.ID, code, expires); err != nil {
		s.fail(w, "telegram code", err)
		return
	}
	status := shared.TelegramStatus{Code: code, ExpiresAt: expires, Bot: s.botUsername(r)}
	status.URL = telegram.StartURL(status.Bot, code)
	if link, ok, err := s.cfg.Store.TelegramLinkByUser(r.Context(), user.ID); err == nil && ok {
		status.Linked = true
		status.Chat = link.Username
	}
	writeJSON(w, http.StatusOK, status)
}

// handleTelegramStatus reports whether the account's chat is linked.
func (s *Server) handleTelegramStatus(w http.ResponseWriter, r *http.Request) {
	user := authedUser(r)
	status := shared.TelegramStatus{Bot: s.botUsername(r)}
	link, ok, err := s.cfg.Store.TelegramLinkByUser(r.Context(), user.ID)
	if err != nil {
		s.fail(w, "telegram link", err)
		return
	}
	if ok {
		status.Linked = true
		status.Chat = link.Username
	}
	writeJSON(w, http.StatusOK, status)
}

// handleTelegramDisconnect forgets the chat. Later messages from it are ignored.
func (s *Server) handleTelegramDisconnect(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Store.DeleteTelegramLink(r.Context(), authedUser(r).ID); err != nil {
		s.fail(w, "telegram unlink", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) botUsername(r *http.Request) string {
	if name, err := s.cfg.Store.Meta(r.Context(), "telegram.bot"); err == nil && name != "" {
		return name
	}
	if s.cfg.BotUsername == nil {
		return ""
	}
	name, err := s.cfg.BotUsername(r.Context())
	if err != nil || name == "" {
		return ""
	}
	_ = s.cfg.Store.SetMeta(r.Context(), "telegram.bot", name)
	return name
}

// rememberTZ keeps the zone a device sends on sync, so reminders step in that
// zone. An unknown name is ignored rather than replacing a good one.
func (s *Server) rememberTZ(r *http.Request, userID string) {
	tz := strings.TrimSpace(r.Header.Get("X-ToGo-TZ"))
	if tz == "" {
		return
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return
	}
	_ = s.cfg.Store.SetUserTZ(r.Context(), userID, tz)
}
