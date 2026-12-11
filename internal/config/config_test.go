package config

import (
	"strings"
	"testing"
	"time"
)

func TestKeypadDisabledNeedsNoPIN(t *testing.T) {
	t.Setenv("KEYPAD_ENABLED", "")
	t.Setenv("KEYPAD_PIN", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if cfg.KeypadEnabled {
		t.Fatal("keypad should be disabled by default")
	}
}

func TestKeypadEnabledRequiresValidPIN(t *testing.T) {
	cases := []struct {
		name string
		pin  string
		ok   bool
	}{
		{"missing", "", false},
		{"too short", "12345", false},
		{"non-numeric", "12345a", false},
		{"space", "123 456", false},
		{"six digits", "123456", true},
		{"long digits", "1234567890", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KEYPAD_ENABLED", "true")
			t.Setenv("KEYPAD_PIN", tc.pin)
			_, err := Load()
			if tc.ok && err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("Load() error = nil, want an error")
			}
			if !tc.ok && err != nil && stringContains(err.Error(), tc.pin) && tc.pin != "" {
				t.Fatalf("validation error leaks the PIN: %q", err)
			}
		})
	}
}

func TestKeypadDefaultsAndPrefix(t *testing.T) {
	t.Setenv("KEYPAD_ENABLED", "true")
	t.Setenv("KEYPAD_PIN", "123456")
	t.Setenv("TOPIC_PREFIX", "werkstatt")
	t.Setenv("KEYPAD_TOPIC", "")
	t.Setenv("KEYPAD_RESULT_TOPIC", "")
	t.Setenv("KEYPAD_AVAILABLE_TOPIC", "")
	t.Setenv("KEYPAD_CHANNEL_TOPIC", "")
	t.Setenv("KEYPAD_CHANNELS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.KeypadTopic != "werkstatt/keypad/input" {
		t.Errorf("KeypadTopic = %q", cfg.KeypadTopic)
	}
	if cfg.KeypadResultTopic != "werkstatt/keypad/result" {
		t.Errorf("KeypadResultTopic = %q", cfg.KeypadResultTopic)
	}
	if cfg.KeypadAvailableTopic != "werkstatt/keypad/available" {
		t.Errorf("KeypadAvailableTopic = %q", cfg.KeypadAvailableTopic)
	}
	if cfg.KeypadChannelTopic != "werkstatt/keypad/channel" {
		t.Errorf("KeypadChannelTopic = %q", cfg.KeypadChannelTopic)
	}
	if got := strings.Join(cfg.KeypadChannels, ","); got != "1,2,3" {
		t.Errorf("KeypadChannels = %q, want 1,2,3", got)
	}
	if cfg.KeypadLockoutAfter != 3 || cfg.KeypadLockout != 60*time.Second {
		t.Errorf("soft lockout = %d/%s", cfg.KeypadLockoutAfter, cfg.KeypadLockout)
	}
	if cfg.KeypadLockoutHardAfter != 6 || cfg.KeypadLockoutHard != 5*time.Minute {
		t.Errorf("hard lockout = %d/%s", cfg.KeypadLockoutHardAfter, cfg.KeypadLockoutHard)
	}
	if cfg.KeypadOfflineGrace != 60*time.Second {
		t.Errorf("offline grace = %s", cfg.KeypadOfflineGrace)
	}
}

func TestKeypadChannelsFromEnv(t *testing.T) {
	t.Setenv("KEYPAD_ENABLED", "true")
	t.Setenv("KEYPAD_PIN", "123456")
	t.Setenv("KEYPAD_CHANNELS", "1,3")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := strings.Join(cfg.KeypadChannels, ","); got != "1,3" {
		t.Fatalf("KeypadChannels = %q, want 1,3", got)
	}
}

func stringContains(haystack, needle string) bool {
	return strings.Contains(haystack, needle)
}
