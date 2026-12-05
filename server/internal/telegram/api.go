// Package telegram talks to the Bot API and turns a linked chat into a second
// way to read and write tasks.
//
// Updates are read with getUpdates long polling. A self-hosted ToGo server is
// one process and one SQLite file, often on a machine with no public HTTPS
// address, so a webhook would need a tunnel and a certificate. Long polling
// only needs outbound access to api.telegram.org, and it survives a restart
// by remembering the update offset.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"togo/server/internal/remind"
)

// Client is a Bot API caller. Base is api.telegram.org unless a test points
// it at a local server. Token is never written into errors.
type Client struct {
	Token string
	Base  string
	HTTP  *http.Client
	// Poll is the client for getUpdates. It has no deadline of its own; the
	// request context carries one, because a long poll outlives a normal call.
	Poll *http.Client
}

// NewClient returns a client for token.
func NewClient(token string) *Client {
	return &Client{
		Token: strings.TrimSpace(token),
		Base:  "https://api.telegram.org",
		HTTP:  &http.Client{Timeout: 30 * time.Second},
		Poll:  &http.Client{},
	}
}

// User is a Telegram account, as getMe and message.from describe it.
type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

// Chat is where a message arrived.
type Chat struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"`
	Username string `json:"username"`
}

// Voice is an audio attachment.
type Voice struct {
	FileID   string `json:"file_id"`
	Duration int    `json:"duration"`
	MimeType string `json:"mime_type"`
}

// Message is one incoming or referenced message.
type Message struct {
	MessageID int64  `json:"message_id"`
	From      User   `json:"from"`
	Chat      Chat   `json:"chat"`
	Text      string `json:"text"`
	Voice     *Voice `json:"voice"`
	Audio     *Voice `json:"audio"`
}

// CallbackQuery is a button press.
type CallbackQuery struct {
	ID      string  `json:"id"`
	From    User    `json:"from"`
	Message Message `json:"message"`
	Data    string  `json:"data"`
}

// Update is one getUpdates element.
type Update struct {
	UpdateID int64          `json:"update_id"`
	Message  *Message       `json:"message"`
	Callback *CallbackQuery `json:"callback_query"`
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
}

// GetMe returns the bot's own user, which is how deep links learn the username.
func (c *Client) GetMe(ctx context.Context) (User, error) {
	var user User
	err := c.call(ctx, c.HTTP, "getMe", nil, &user)
	return user, err
}

// GetUpdates long-polls. timeout is the server-side wait, in seconds.
func (c *Client) GetUpdates(ctx context.Context, offset int64, timeout time.Duration) ([]Update, error) {
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	if timeout > 50*time.Second {
		timeout = 50 * time.Second
	}
	body := map[string]any{
		"timeout":         int(timeout.Seconds()),
		"allowed_updates": []string{"message", "callback_query"},
	}
	if offset > 0 {
		body["offset"] = offset
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+15*time.Second)
	defer cancel()
	var updates []Update
	err := c.call(ctx, c.Poll, "getUpdates", body, &updates)
	return updates, err
}

// Send delivers text and an inline keyboard. It implements remind.Sender.
func (c *Client) Send(ctx context.Context, chatID int64, msg remind.Message) error {
	return c.SendMessage(ctx, chatID, msg.Text, msg.Rows)
}

// SendMessage delivers text. rows may be nil.
func (c *Client) SendMessage(ctx context.Context, chatID int64, text string, rows [][]remind.Button) error {
	body := map[string]any{"chat_id": chatID, "text": text}
	if len(rows) > 0 {
		keyboard := make([][]map[string]string, 0, len(rows))
		for _, row := range rows {
			line := make([]map[string]string, 0, len(row))
			for _, button := range row {
				if button.Text == "" || len(button.Data) > 64 {
					continue
				}
				line = append(line, map[string]string{"text": button.Text, "callback_data": button.Data})
			}
			if len(line) > 0 {
				keyboard = append(keyboard, line)
			}
		}
		if len(keyboard) > 0 {
			body["reply_markup"] = map[string]any{"inline_keyboard": keyboard}
		}
	}
	return c.call(ctx, c.HTTP, "sendMessage", body, nil)
}

// AnswerCallback stops the button's loading state. text is a small toast.
func (c *Client) AnswerCallback(ctx context.Context, id, text string) error {
	body := map[string]any{"callback_query_id": id}
	if text != "" {
		body["text"] = text
	}
	return c.call(ctx, c.HTTP, "answerCallbackQuery", body, nil)
}

// FilePath asks where to download a voice note.
func (c *Client) FilePath(ctx context.Context, fileID string) (string, error) {
	var file struct {
		FilePath string `json:"file_path"`
	}
	err := c.call(ctx, c.HTTP, "getFile", map[string]any{"file_id": fileID}, &file)
	return file.FilePath, err
}

// Download fetches a file_path from getFile. The token stays in the URL and
// out of the error text.
func (c *Client) Download(ctx context.Context, filePath string) ([]byte, error) {
	if strings.TrimSpace(filePath) == "" {
		return nil, fmt.Errorf("telegram: empty file")
	}
	endpoint := c.base() + "/file/bot" + c.Token + "/" + strings.TrimPrefix(filePath, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.client(c.HTTP).Do(req)
	if err != nil {
		return nil, fmt.Errorf("telegram: download: %w", err)
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(res.Body, 8<<20+1))
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, fmt.Errorf("telegram: download: %s", res.Status)
	}
	if len(payload) > 8<<20 {
		return nil, fmt.Errorf("telegram: file is over 8 MiB")
	}
	return payload, nil
}

func (c *Client) call(ctx context.Context, hc *http.Client, method string, body any, dest any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	endpoint := c.base() + "/bot" + c.Token + "/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.client(hc).Do(req)
	if err != nil {
		return fmt.Errorf("telegram: %s: %w", method, err)
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	var envelope apiResponse
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return fmt.Errorf("telegram: %s: %s", method, res.Status)
	}
	if !envelope.OK {
		desc := envelope.Description
		if desc == "" {
			desc = res.Status
		}
		return fmt.Errorf("telegram: %s: %s", method, desc)
	}
	if dest == nil || len(envelope.Result) == 0 || string(envelope.Result) == "null" {
		return nil
	}
	if err := json.Unmarshal(envelope.Result, dest); err != nil {
		return fmt.Errorf("telegram: %s: decode: %w", method, err)
	}
	return nil
}

func (c *Client) base() string {
	if strings.TrimSpace(c.Base) == "" {
		return "https://api.telegram.org"
	}
	return strings.TrimRight(c.Base, "/")
}

func (c *Client) client(hc *http.Client) *http.Client {
	if hc != nil {
		return hc
	}
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// FileName is the base name of a Telegram file path, for the recognizer.
func FileName(filePath string) string {
	name := path.Base(strings.TrimSpace(filePath))
	if name == "" || name == "." || name == "/" {
		return "voice.ogg"
	}
	// path.Base does not understand a query, and getFile paths have none.
	if i := strings.IndexByte(name, '?'); i >= 0 {
		name = name[:i]
	}
	if !strings.Contains(name, ".") {
		return name + ".ogg"
	}
	return name
}

// StartURL is the deep link a user opens to link a chat.
func StartURL(username, code string) string {
	username = strings.TrimPrefix(strings.TrimSpace(username), "@")
	if username == "" || code == "" {
		return ""
	}
	return "https://t.me/" + url.PathEscape(username) + "?start=" + url.QueryEscape(code)
}
