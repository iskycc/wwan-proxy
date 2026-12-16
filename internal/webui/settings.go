package webui

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"wwan-proxy/internal/config"
)

type settingsResponse struct {
	config.SystemSettings
	CurrentWebListen    string `json:"current_web_listen"`
	CurrentDatabasePath string `json:"current_database_path"`
	StartupDatabasePath string `json:"startup_database_path"`
	VohivePasswordSet   bool   `json:"vohive_password_set"`
	RestartRequired     bool   `json:"restart_required"`
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.SystemSettings(r.Context())
	if err != nil {
		s.internalError(w, r, "load system settings", err)
		return
	}
	if settings.DatabasePath == "" {
		settings.DatabasePath = s.store.Path()
	}
	writeJSON(w, http.StatusOK, s.settingsResponse(settings))
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var req struct {
		config.SystemSettings
		Vohive              *config.VohiveSettings `json:"vohive"`
		ClearVohivePassword bool                   `json:"clear_vohive_password"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 64*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request: " + err.Error()})
		return
	}
	s.configurationMu.Lock()
	defer s.configurationMu.Unlock()
	stored, err := s.store.SystemSettings(r.Context())
	if err != nil {
		s.internalError(w, r, "load saved Vohive settings", err)
		return
	}
	settings := req.SystemSettings
	settings.Vohive = stored.Vohive
	settings.Vohive.Password = ""
	if req.Vohive != nil {
		settings.Vohive = *req.Vohive
	}
	switch {
	case req.ClearVohivePassword:
		if settings.Vohive.Enabled || settings.Vohive.Password != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "关闭 Vohive 并留空密码后才能清除已保存的密码"})
			return
		}
	case settings.Vohive.Password == "" && stored.Vohive.Password != "":
		if settings.Vohive.BaseURL != stored.Vohive.BaseURL || settings.Vohive.Username != stored.Vohive.Username {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "修改 Vohive 地址或用户名时，请重新输入密码或清除已保存的密码"})
			return
		}
		settings.Vohive.Password = stored.Vohive.Password
	}
	settings.DatabasePath = filepath.Clean(settings.DatabasePath)
	if err := settings.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if settings.DatabasePath != s.store.Path() {
		if _, err := os.Stat(settings.DatabasePath); err == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "目标数据库文件已存在，请选择一个尚不存在的路径"})
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无法检查目标数据库路径: " + err.Error()})
			return
		}
	}
	if err := s.store.SaveSystemSettings(r.Context(), &settings); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.store.ApplySessionLifetime(r.Context(), time.Now(), time.Duration(settings.SessionLifetime)); err != nil {
		s.internalError(w, r, "apply login session lifetime", err)
		return
	}
	s.invalidateAllWebSocketSessions()
	s.refreshSessionCookie(w, r)
	if s.logLevelSetter != nil {
		// Validation above guarantees this update cannot fail for the built-in
		// persistent handler. Apply it only after SQLite accepts the setting so a
		// failed save never creates a runtime/persistent split.
		if err := s.logLevelSetter.SetLevel(settings.LogLevel); err != nil {
			s.internalError(w, r, "apply log level", err)
			return
		}
	}
	_ = s.store.PruneLogs(r.Context(), time.Now().AddDate(0, 0, -settings.LogRetentionDays))
	response := s.settingsResponse(settings)
	s.log.Info("system settings saved", "remote", clientIP(r), "restart_required", response.RestartRequired)
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) settingsResponse(settings config.SystemSettings) settingsResponse {
	response := settingsResponse{
		SystemSettings:      settings,
		VohivePasswordSet:   settings.Vohive.Password != "",
		CurrentWebListen:    s.http.Addr,
		CurrentDatabasePath: s.store.Path(),
		StartupDatabasePath: s.store.BootstrapPath(),
		RestartRequired: settings.WebListen != s.startupWebListen ||
			filepath.Clean(settings.DatabasePath) != s.startupDatabasePath ||
			settings.Vohive != s.startupVohive,
	}
	response.Vohive.Password = ""
	return response
}

type updateAdminRequest struct {
	CurrentPassword string `json:"current_password"`
	Username        string `json:"username"`
	NewPassword     string `json:"new_password"`
}

func (s *Server) updateAdmin(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var req updateAdminRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 16*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求格式错误"})
		return
	}
	s.adminMu.Lock()
	defer s.adminMu.Unlock()
	admin, err := s.store.Admin(r.Context())
	if err != nil || bcrypt.CompareHashAndPassword(admin.PasswordHash, []byte(req.CurrentPassword)) != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "当前密码错误"})
		return
	}
	username := strings.TrimSpace(req.Username)
	if utf8.RuneCountInString(username) < 3 || utf8.RuneCountInString(username) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "管理员用户名长度必须为 3–64 个字符"})
		return
	}
	hash := admin.PasswordHash
	if req.NewPassword != "" {
		if err := validateCredentials(authRequest{Username: username, Password: req.NewPassword}); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		hash, err = bcrypt.GenerateFromPassword([]byte(req.NewPassword), 12)
		if err != nil {
			s.internalError(w, r, "hash updated administrator password", err)
			return
		}
	}
	current := currentSessionHash(r)
	if err := s.store.UpdateAdmin(r.Context(), username, hash, current); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "当前会话已失效"})
			return
		}
		s.internalError(w, r, "update administrator", err)
		return
	}
	s.invalidateWebSocketSessionsExcept(current)
	s.log.Warn("administrator credentials updated", "username", username, "remote", clientIP(r))
	writeJSON(w, http.StatusOK, map[string]string{"username": username})
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	_ = s.store.PruneSessions(r.Context(), time.Now())
	sessions, err := s.store.ListSessions(r.Context())
	if err != nil {
		s.internalError(w, r, "list WebUI sessions", err)
		return
	}
	current := currentSessionHash(r)
	result := make([]map[string]any, 0, len(sessions))
	for _, session := range sessions {
		result = append(result, map[string]any{
			"id": session.TokenHash, "created_at": session.CreatedAt, "expires_at": session.ExpiresAt,
			"remote_addr": session.RemoteAddr, "user_agent": session.UserAgent, "current": session.TokenHash == current,
		})
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	decoded, err := hex.DecodeString(id)
	if err != nil || len(decoded) != 32 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	if err := s.store.DeleteSession(r.Context(), id); err != nil {
		s.internalError(w, r, "revoke WebUI session", err)
		return
	}
	s.invalidateWebSocketSession(id)
	if id == currentSessionHash(r) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
	}
	s.log.Warn("WebUI session revoked", "remote", clientIP(r), "current", id == currentSessionHash(r))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) revokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	current := currentSessionHash(r)
	if err := s.store.DeleteOtherSessions(r.Context(), current); err != nil {
		s.internalError(w, r, "revoke other WebUI sessions", err)
		return
	}
	s.invalidateWebSocketSessionsExcept(current)
	s.log.Warn("other WebUI sessions revoked", "remote", clientIP(r))
	w.WriteHeader(http.StatusNoContent)
}
