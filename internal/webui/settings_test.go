package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"wwan-proxy/internal/manager"
	"wwan-proxy/internal/store"
)

type recordingLogLevelSetter struct{ level string }

func (s *recordingLogLevelSetter) SetLevel(level string) error {
	s.level = level
	return nil
}

func TestRestartRequiredUsesPersistedStartupBaseline(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := manager.New(context.Background(), st, logger)
	ui := New("0.0.0.0:19090", st, mgr, logger) // Simulates a -web override.

	settings, err := st.SystemSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	settings.DatabasePath = st.Path()
	response := ui.settingsResponse(settings)
	if response.RestartRequired {
		t.Fatalf("CLI listen override produced a false restart warning: %+v", response)
	}
	if response.CurrentWebListen != "0.0.0.0:19090" {
		t.Fatalf("current listener=%q", response.CurrentWebListen)
	}

	settings.WebListen = "127.0.0.1:19091"
	if !ui.settingsResponse(settings).RestartRequired {
		t.Fatal("changed persisted WebUI listener did not require restart")
	}
	settings.WebListen = ui.startupWebListen
	settings.DatabasePath = filepath.Join(t.TempDir(), "next.db")
	if !ui.settingsResponse(settings).RestartRequired {
		t.Fatal("changed database path did not require restart")
	}
	settings.DatabasePath = st.Path()
	settings.Vohive.Enabled = !ui.startupVohive.Enabled
	if !ui.settingsResponse(settings).RestartRequired {
		t.Fatal("changed Vohive settings did not require restart")
	}
}

func TestSaveSettingsAppliesLogLevelImmediately(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := manager.New(context.Background(), st, logger)
	setter := new(recordingLogLevelSetter)
	ui := New("127.0.0.1:19090", st, mgr, logger, setter)

	payload := map[string]any{
		"web_listen": "127.0.0.1:19090", "database_path": st.Path(),
		"log_level": "ERROR", "log_retention_days": 30, "session_lifetime": "24h0m0s",
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	ui.saveSettings(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if setter.level != "ERROR" {
		t.Fatalf("runtime log level=%q", setter.level)
	}
	persisted, err := st.SystemSettings(context.Background())
	if err != nil || persisted.LogLevel != "ERROR" {
		t.Fatalf("persisted settings=%+v err=%v", persisted, err)
	}
}

func TestVohiveWriteOnlyPassword(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	settings, err := st.SystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.DatabasePath = st.Path()
	settings.Vohive.Enabled = true
	settings.Vohive.BaseURL, settings.Vohive.Username, settings.Vohive.Password = "https://example.test", "user", "initial-secret"
	if err := st.SaveSystemSettings(ctx, &settings); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := manager.New(ctx, st, logger)
	defer mgr.Close()
	ui := New(settings.WebListen, st, mgr, logger)
	data := map[string]any{"database_path": settings.DatabasePath, "web_listen": settings.WebListen,
		"log_retention_days": 30, "session_lifetime": "24h", "log_level": "INFO"}
	v := map[string]any{"enabled": true, "base_url": settings.Vohive.BaseURL, "username": settings.Vohive.Username}
	data["vohive"] = v
	check := func(method string, status int, wantPassword string, restart bool) {
		t.Helper()
		body, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		resp := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/settings", bytes.NewReader(body))
		if method == http.MethodGet {
			ui.getSettings(resp, req)
		} else {
			ui.saveSettings(resp, req)
		}
		if resp.Code != status {
			t.Fatalf("%s status = %d, want %d", method, resp.Code, status)
		}
		if status == http.StatusOK {
			var result struct {
				Vohive  map[string]any
				Set     bool `json:"vohive_password_set"`
				Restart bool `json:"restart_required"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if _, exposed := result.Vohive["password"]; exposed || result.Set != (wantPassword != "") || result.Restart != restart {
				t.Fatalf("unexpected response: password present %v, set %v, restart %v", exposed, result.Set, result.Restart)
			}
		}
		saved, err := st.SystemSettings(ctx)
		if err != nil || saved.Vohive.Password != wantPassword {
			t.Fatalf("persisted password mismatch, err = %v", err)
		}
	}
	check(http.MethodGet, 200, "initial-secret", false)
	check(http.MethodPut, 200, "initial-secret", false)
	v["base_url"] = "https://another.example.test"
	check(http.MethodPut, 400, "initial-secret", false)
	v["password"] = "replacement-secret"
	check(http.MethodPut, 200, "replacement-secret", true)
	check(http.MethodGet, 200, "replacement-secret", true)
	delete(data, "vohive")
	check(http.MethodPut, 200, "replacement-secret", true)
	data["vohive"] = v
	data["clear_vohive_password"] = true
	v["password"] = ""
	check(http.MethodPut, 400, "replacement-secret", true)
	v["enabled"] = false
	check(http.MethodPut, 200, "", true)
	v["enabled"] = true
	delete(data, "clear_vohive_password")
	check(http.MethodPut, 400, "", true)
}
