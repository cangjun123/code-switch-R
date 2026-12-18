package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newAppSettingsTestService(t *testing.T) *AppSettingsService {
	t.Helper()
	return &AppSettingsService{path: filepath.Join(t.TempDir(), "app.json")}
}

func TestCodexGuardSettingsMigration(t *testing.T) {
	as := newAppSettingsTestService(t)
	checkDefaults := func() {
		t.Helper()
		s, err := as.GetAppSettings()
		if err != nil || !s.CodexPreflightModelGuardEnabled || !s.CodexSentinelEnabled ||
			s.CodexSentinelTriggerCount != 2 || !s.CodexSentinelAutoQuarantine || s.CodexSentinelQuarantineMinutes != 60 {
			t.Fatalf("unexpected defaults: %+v, err=%v", s, err)
		}
	}
	checkDefaults()
	legacy := `{"codex_degradation_resend_enabled":true,"codex_degradation_max_resend":4,"codex_degradation_reasoning_tokens":[516],"codex_capacity_preflight_max_wait_sec":30,"codex_trace_enabled":true}`
	if err := os.WriteFile(as.path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	checkDefaults()
	s := as.codexSettings()
	if !s.CodexSentinelEnabled || !s.CodexTraceEnabled {
		t.Fatal("legacy settings not applied to relay")
	}
	s.CodexPreflightModelGuardEnabled = false
	s.CodexSentinelEnabled = false
	s.CodexSentinelAutoQuarantine = false
	s.CodexSentinelTriggerCount = 4
	s.CodexSentinelQuarantineMinutes = 45
	if _, err := as.SaveAppSettings(s); err != nil {
		t.Fatal(err)
	}
	if got, err := as.GetAppSettings(); err != nil || got != s || as.codexSettings() != s {
		t.Fatalf("settings round trip: %+v, err=%v", got, err)
	}
	raw, err := os.ReadFile(as.path)
	if err != nil || strings.Contains(string(raw), "codex_degradation_") || strings.Contains(string(raw), "codex_capacity_preflight_") {
		t.Fatalf("legacy keys after save: %s, err=%v", raw, err)
	}
}

func TestCodexSentinelSettingsNormalization(t *testing.T) {
	as := newAppSettingsTestService(t)
	for _, tc := range []struct{ count, minutes, wantCount, wantMinutes int }{
		{0, 0, 2, 60}, {-1, -5, 2, 60}, {1, 1, 1, 5}, {5, 4320, 5, 4320}, {6, 4321, 5, 4320},
	} {
		s := as.defaultSettings()
		s.CodexSentinelTriggerCount, s.CodexSentinelQuarantineMinutes = tc.count, tc.minutes
		if err := as.saveLocked(s); err != nil {
			t.Fatal(err)
		}
		got, err := as.GetAppSettings()
		if err != nil || got.CodexSentinelTriggerCount != tc.wantCount || got.CodexSentinelQuarantineMinutes != tc.wantMinutes {
			t.Fatalf("load %+v: %+v, err=%v", tc, got, err)
		}
		if saved, err := as.SaveAppSettings(s); err != nil || saved != got {
			t.Fatalf("save %+v: %+v, err=%v", tc, saved, err)
		}
	}
}
