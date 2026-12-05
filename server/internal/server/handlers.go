package server

import (
	"io"
	"net/http"
	"strings"
	"time"

	"togo/server/internal/auth"
	"togo/server/store"
	"togo/shared"
)

// handleHealth reports that the process is up and which upstreams it has.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, shared.Health{
		OK:      true,
		Version: Version,
		AI:      s.cfg.AI != nil,
		ASR:     s.cfg.ASR != nil,
		Time:    s.now().UTC(),
	})
}

func (s *Server) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now()
	}
	return time.Now()
}

// handleRegister creates an account and signs it in.
//
// The first account may always be created, which lets a fresh deployment be
// set up from the app; after that, signup is open, closed, or needs the
// deployment's token, by Config.AllowSignup and Config.SignupToken.
func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req shared.RegisterRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "请求格式不正确。")
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	if !validEmail(req.Email) {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "邮箱格式不正确。")
		return
	}
	if len(req.Password) < 8 {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "密码至少 8 位。")
		return
	}

	ctx := r.Context()
	count, err := s.cfg.Store.CountUsers(ctx)
	if err != nil {
		s.fail(w, "count users", err)
		return
	}
	if count > 0 {
		switch {
		case !s.cfg.AllowSignup && s.cfg.SignupToken == "":
			writeError(w, http.StatusForbidden, shared.ErrCodeForbidden, "这个服务器不开放注册。")
			return
		case !s.cfg.AllowSignup || s.cfg.SignupToken != "":
			// Either the deployment is closed, or it wants a token: both check
			// the token the request carries.
			if subtleEqual(r.Header.Get("X-Signup-Token"), s.cfg.SignupToken) == false {
				writeError(w, http.StatusForbidden, shared.ErrCodeForbidden, "注册口令不正确。")
				return
			}
		}
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		s.fail(w, "hash password", err)
		return
	}
	user := store.User{
		ID:           auth.NewID(12),
		Email:        req.Email,
		Name:         strings.TrimSpace(req.Name),
		PasswordHash: hash,
		CreatedAt:    s.now().UTC(),
	}
	if err := s.cfg.Store.CreateUser(ctx, user); err != nil {
		if isConstraint(err) {
			writeError(w, http.StatusConflict, shared.ErrCodeConflict, "这个邮箱已经注册过了。")
			return
		}
		s.fail(w, "create user", err)
		return
	}
	s.issueSession(w, r, user, "")
}

// handleLogin signs an account in.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req shared.LoginRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "请求格式不正确。")
		return
	}
	ctx := r.Context()
	user, err := s.cfg.Store.UserByEmail(ctx, strings.TrimSpace(req.Email))
	if err != nil {
		// The same answer for an unknown account and a wrong password keeps
		// the API from telling which emails are registered.
		writeError(w, http.StatusUnauthorized, shared.ErrCodeUnauthorized, "邮箱或密码不正确。")
		return
	}
	if err := auth.Verify(user.PasswordHash, req.Password); err != nil {
		writeError(w, http.StatusUnauthorized, shared.ErrCodeUnauthorized, "邮箱或密码不正确。")
		return
	}
	s.issueSession(w, r, user, req.Device)
}

// handleLogout forgets the caller's token.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Store.DeleteToken(r.Context(), hashToken(bearerToken(r))); err != nil {
		s.fail(w, "delete token", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleMe returns the caller's account.
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, accountOf(authedUser(r)))
}

// issueSession makes a token and answers with it.
func (s *Server) issueSession(w http.ResponseWriter, r *http.Request, user store.User, device string) {
	token, digest, err := auth.NewToken()
	if err != nil {
		s.fail(w, "make token", err)
		return
	}
	now := s.now().UTC()
	if err := s.cfg.Store.CreateToken(r.Context(), store.Token{
		Hash: digest, UserID: user.ID, Device: strings.TrimSpace(device), Created: now, LastUsed: now,
	}); err != nil {
		s.fail(w, "store token", err)
		return
	}
	writeJSON(w, http.StatusOK, shared.Session{Token: token, User: accountOf(user)})
}

func accountOf(u store.User) shared.Account {
	return shared.Account{ID: u.ID, Email: u.Email, Name: u.Name, CreatedAt: u.CreatedAt}
}

// handlePush stores the changes a device made.
func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	var req shared.PushRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "请求格式不正确。")
		return
	}
	if len(req.Tasks) > s.cfg.MaxPull || len(req.Memories) > s.cfg.MaxPull {
		writeError(w, http.StatusRequestEntityTooLarge, shared.ErrCodeTooLarge, "一次提交的条目太多，请分批同步。")
		return
	}
	user := authedUser(r)
	ctx := r.Context()
	now := s.now().UTC()
	s.rememberTZ(r, user.ID)

	// The server clock is authoritative for the cursor. A device whose clock
	// runs ahead would otherwise skip what others wrote.
	result := shared.PushResult{ServerTime: now}
	for _, task := range req.Tasks {
		task.Normalize()
		if task.ID == "" {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "任务缺少 id。")
			return
		}
		if task.CreatedAt.IsZero() {
			task.CreatedAt = now
		}
		if task.UpdatedAt.IsZero() {
			task.UpdatedAt = now
		}
		applied, err := s.cfg.Store.UpsertTask(ctx, user.ID, task)
		if err != nil {
			s.fail(w, "upsert task", err)
			return
		}
		if applied {
			result.TasksApplied++
		} else {
			// The cloud already had a newer edit; the next pull brings it back
			// so that the device can adopt it.
			result.TasksRejected = append(result.TasksRejected, task.ID)
		}
	}
	for _, m := range req.Memories {
		m.Text = strings.TrimSpace(m.Text)
		if m.ID == "" || m.Text == "" {
			continue
		}
		if !m.Kind.Valid() {
			m.Kind = shared.MemoryFact
		}
		if m.CreatedAt.IsZero() {
			m.CreatedAt = now
		}
		if m.UpdatedAt.IsZero() {
			m.UpdatedAt = now
		}
		applied, err := s.cfg.Store.UpsertMemory(ctx, user.ID, m)
		if err != nil {
			s.fail(w, "upsert memory", err)
			return
		}
		if applied {
			result.MemoriesApplied++
		} else {
			result.MemoriesRejected = append(result.MemoriesRejected, m.ID)
		}
	}
	writeJSON(w, http.StatusOK, result)
}

// handlePull returns what changed after the request's cursor.
func (s *Server) handlePull(w http.ResponseWriter, r *http.Request) {
	var q shared.PullQuery
	// A pull with no body is a pull from the beginning, which a device does
	// when it signs in again.
	if r.ContentLength > 0 {
		if err := readJSON(w, r, &q); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "请求格式不正确。")
			return
		}
	}
	var since time.Time
	if strings.TrimSpace(q.Since) != "" {
		t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(q.Since))
		if err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "同步游标格式不正确。")
			return
		}
		since = t
	}
	limit := q.Limit
	if limit <= 0 || limit > s.cfg.MaxPull {
		limit = s.cfg.MaxPull
	}

	user := authedUser(r)
	ctx := r.Context()
	now := s.now().UTC()
	s.rememberTZ(r, user.ID)

	// One extra row tells whether more wait without guessing at the count.
	tasks, err := s.cfg.Store.TasksSince(ctx, user.ID, since, limit+1)
	if err != nil {
		s.fail(w, "list tasks", err)
		return
	}
	memories, err := s.cfg.Store.MemoriesSince(ctx, user.ID, since, limit+1)
	if err != nil {
		s.fail(w, "list memories", err)
		return
	}
	snap := shared.Snapshot{ServerTime: now, Tasks: []shared.Task{}, Memories: []shared.Memory{}}
	if len(tasks) > limit {
		snap.Tasks = tasks[:limit]
		snap.MoreTasks = true
	} else {
		snap.Tasks = tasks
	}
	if len(memories) > limit {
		snap.Memories = memories[:limit]
		snap.MoreMemories = true
	} else {
		snap.Memories = memories
	}
	writeJSON(w, http.StatusOK, snap)
}

// handleAnalyze turns text into drafts, through the configured model or the
// rule-based fallback.
func (s *Server) handleAnalyze(w http.ResponseWriter, r *http.Request) {
	var req shared.AnalyzeRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "请求格式不正确。")
		return
	}
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "没有要解析的文字。")
		return
	}
	if len([]rune(req.Text)) > 2000 {
		writeError(w, http.StatusRequestEntityTooLarge, shared.ErrCodeTooLarge, "一次最多解析 2000 字。")
		return
	}
	if req.Now.IsZero() {
		req.Now = s.now().UTC()
	}

	user := authedUser(r)
	ctx := r.Context()
	n, err := s.cfg.Store.BumpUsage(ctx, user.ID, s.now().UTC().Format("2006-01-02"), "analyze")
	if err != nil {
		s.fail(w, "count usage", err)
		return
	}
	if n > s.limits.analyze {
		writeError(w, http.StatusTooManyRequests, shared.ErrCodeRateLimited, "今天的 AI 解析次数用完了，明天再来。")
		return
	}
	if s.cfg.AI == nil {
		writeError(w, http.StatusServiceUnavailable, shared.ErrCodeUpstream, "服务器还没有配置 AI。")
		return
	}
	result, err := s.cfg.AI.Analyze(ctx, req)
	if err != nil {
		s.log.Warn("analyze failed", "err", err)
		writeError(w, http.StatusBadGateway, shared.ErrCodeUpstream, "AI 解析失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, shared.AnalyzeResponse{Result: result})
}

// handleTranscribe accepts a WAV upload and returns its transcript.
func (s *Server) handleTranscribe(w http.ResponseWriter, r *http.Request) {
	if s.cfg.ASR == nil {
		writeError(w, http.StatusServiceUnavailable, shared.ErrCodeUpstream, "服务器还没有配置语音识别。")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, shared.ErrCodeTooLarge, "录音太大，最多 8 MB。")
		return
	}
	defer r.MultipartForm.RemoveAll()
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "缺少录音文件。")
		return
	}
	defer file.Close()
	wav := make([]byte, header.Size)
	if _, err := io.ReadFull(file, wav); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "读取录音失败。")
		return
	}

	user := authedUser(r)
	ctx := r.Context()
	day := s.now().UTC().Format("2006-01-02")
	n, err := s.cfg.Store.BumpUsage(ctx, user.ID, day, "transcribe")
	if err != nil {
		s.fail(w, "count usage", err)
		return
	}
	if n > s.limits.transcribe {
		writeError(w, http.StatusTooManyRequests, shared.ErrCodeRateLimited, "今天的语音识别次数用完了，明天再来。")
		return
	}

	result, err := s.cfg.ASR.Transcribe(ctx, wav, r.FormValue("language"))
	if err != nil {
		s.log.Warn("transcribe failed", "err", err)
		writeError(w, http.StatusBadGateway, shared.ErrCodeUpstream, "语音识别失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, shared.Transcript{
		Text: result.Text, DurationMs: result.DurationMs, Service: result.Service,
	})
}

// fail logs a server error and answers 500.
func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	s.log.Error(what, "err", err)
	writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, "服务器出错了，请稍后再试。")
}

// validEmail is a deliberately loose check: the server is not the place to
// decide what an address may look like, only that it can be one.
func validEmail(email string) bool {
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at == len(email)-1 {
		return false
	}
	local, domain := email[:at], email[at+1:]
	if len(local) > 64 || len(domain) > 255 {
		return false
	}
	if !strings.Contains(domain, ".") || strings.Contains(domain, "..") {
		return false
	}
	return !strings.ContainsAny(email, " \t\r\n")
}

func isConstraint(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "constraint") || strings.Contains(err.Error(), "UNIQUE"))
}

// subtleEqual compares two strings in constant time.
func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range len(a) {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}
