package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uhlig-it/shop-alarm/internal/alarm"
	"github.com/uhlig-it/shop-alarm/internal/config"
)

func TestCommandEndpoint(t *testing.T) {
	core := alarm.NewCore(config.Config{}, nil, nil)
	core.Restore(alarm.Data{State: alarm.StateArmedAway})
	h := commandHandler(core, "s3cret")

	t.Run("disabled without token", func(t *testing.T) {
		rec := httptest.NewRecorder()
		commandHandler(core, "")(rec, httptest.NewRequest(http.MethodPost, "/command", strings.NewReader(`{"action":"DISARM"}`)))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("rejects missing token", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/command", strings.NewReader(`{"action":"DISARM"}`))
		h(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		if got := core.Snapshot().State; got != alarm.StateArmedAway {
			t.Fatalf("state = %s, want armed_away", got)
		}
	})

	t.Run("rejects wrong method", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/command", nil)
		req.Header.Set("Authorization", "Bearer s3cret")
		h(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
	})

	t.Run("rejects unsupported action", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/command", strings.NewReader(`{"action":"REBOOT"}`))
		req.Header.Set("Authorization", "Bearer s3cret")
		h(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("disarms with token", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/command", strings.NewReader(`{"action":"DISARM"}`))
		req.Header.Set("Authorization", "Bearer s3cret")
		h(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rec.Code)
		}
		if got := core.Snapshot().State; got != alarm.StateDisarmed {
			t.Fatalf("state = %s, want disarmed", got)
		}
	})
}
