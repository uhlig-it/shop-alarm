package config

import (
	"strings"
	"testing"
	"time"
)

const testSignerKey = "shop-keypad=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func TestKeypadDisabledNeedsNoSignerKeys(t *testing.T) {
	t.Setenv("KEYPAD_ENABLED", "")
	t.Setenv("SIGNER_KEYS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if cfg.KeypadEnabled {
		t.Fatal("keypad should be disabled by default")
	}
	if len(cfg.SignerKeys) != 0 {
		t.Fatalf("SignerKeys = %v, want empty", cfg.SignerKeys)
	}
}

func TestKeypadEnabledRequiresSignerKeys(t *testing.T) {
	t.Setenv("KEYPAD_ENABLED", "true")
	t.Setenv("SIGNER_KEYS", "")
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want an error when SIGNER_KEYS is empty")
	}

	t.Setenv("SIGNER_KEYS", testSignerKey)
	if _, err := Load(); err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
}

func TestSignerKeysParsing(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		ok   bool
	}{
		{"single", testSignerKey, true},
		{"two", testSignerKey + ",ha=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", true},
		{"empty", "", true},
		{"missing equals", "shop-keypad", false},
		{"bad key id", "shop keypad=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", false},
		{"bad base64", "shop-keypad=not-base64!", false},
		{"short key", "shop-keypad=AAAA", false},
		{"duplicate id", testSignerKey + "," + testSignerKey, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseSignerKeys(tc.raw)
			if tc.ok && err != nil {
				t.Fatalf("parseSignerKeys() error = %v, want nil", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("parseSignerKeys() error = nil, want an error")
			}
		})
	}
}

func TestSignedCommandDefaultsAndPrefix(t *testing.T) {
	t.Setenv("KEYPAD_ENABLED", "true")
	t.Setenv("SIGNER_KEYS", testSignerKey)
	t.Setenv("TOPIC_PREFIX", "werkstatt")
	t.Setenv("CHALLENGE_REQUEST_TOPIC", "")
	t.Setenv("CHALLENGE_TOPIC", "")
	t.Setenv("PROOF_TOPIC", "")
	t.Setenv("RESULT_TOPIC", "")
	t.Setenv("KEYPAD_AVAILABLE_TOPIC", "")
	t.Setenv("KEYPAD_CHANNEL_TOPIC", "")
	t.Setenv("KEYPAD_CHANNELS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ChallengeRequestTopic != "werkstatt/alarm/challenge/request" {
		t.Errorf("ChallengeRequestTopic = %q", cfg.ChallengeRequestTopic)
	}
	if cfg.ChallengeTopic != "werkstatt/alarm/challenge" {
		t.Errorf("ChallengeTopic = %q", cfg.ChallengeTopic)
	}
	if cfg.ProofTopic != "werkstatt/alarm/proof" {
		t.Errorf("ProofTopic = %q", cfg.ProofTopic)
	}
	if cfg.ResultTopic != "werkstatt/alarm/result" {
		t.Errorf("ResultTopic = %q", cfg.ResultTopic)
	}
	if cfg.KeypadAvailableTopic != "werkstatt/keypad/available" {
		t.Errorf("KeypadAvailableTopic = %q", cfg.KeypadAvailableTopic)
	}
	if cfg.KeypadChannelTopic != "werkstatt/keypad/channel" {
		t.Errorf("KeypadChannelTopic = %q", cfg.KeypadChannelTopic)
	}
	if got := strings.Join(cfg.KeypadChannels, ","); got != "2,3" {
		t.Errorf("KeypadChannels = %q, want 2,3", got)
	}
	if cfg.ChallengeTTL != 30*time.Second {
		t.Errorf("ChallengeTTL = %s", cfg.ChallengeTTL)
	}
	if cfg.ChallengeRateLimit != 10 || cfg.ChallengeRateWindow != 60*time.Second {
		t.Errorf("challenge rate = %d/%s", cfg.ChallengeRateLimit, cfg.ChallengeRateWindow)
	}
	if cfg.ProofFailureLimit != 10 || cfg.ProofFailureWindow != 60*time.Second {
		t.Errorf("proof failure rate = %d/%s", cfg.ProofFailureLimit, cfg.ProofFailureWindow)
	}
	if cfg.KeypadOfflineGrace != 60*time.Second {
		t.Errorf("offline grace = %s", cfg.KeypadOfflineGrace)
	}
}

func TestKeypadChannelsFromEnv(t *testing.T) {
	t.Setenv("KEYPAD_ENABLED", "true")
	t.Setenv("SIGNER_KEYS", testSignerKey)
	t.Setenv("KEYPAD_CHANNELS", "3")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := strings.Join(cfg.KeypadChannels, ","); got != "3" {
		t.Fatalf("KeypadChannels = %q, want 3", got)
	}
}
