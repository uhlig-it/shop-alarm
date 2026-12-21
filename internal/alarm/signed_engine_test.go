package alarm

import (
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/uhlig-it/shop-alarm/internal/metrics"
)

func newSignedTestEngine(t *testing.T, grace time.Duration) (*Engine, *fakeClient, *metrics.Recorder, string, ed25519.PrivateKey) {
	t.Helper()
	keyID, pub, priv := testSigner()
	cfg := testEngineConfig(t)
	cfg.StateFile = t.TempDir() + "/state.json"
	cfg.KeypadEnabled = true
	cfg.SignerKeys = map[string]ed25519.PublicKey{keyID: pub}
	cfg.ChallengeRequestTopic = "werkstatt/alarm/challenge/request"
	cfg.ChallengeTopic = "werkstatt/alarm/challenge"
	cfg.ProofTopic = "werkstatt/alarm/proof"
	cfg.ResultTopic = "werkstatt/alarm/result"
	cfg.ChallengeTTL = 30 * time.Second
	cfg.ChallengeRateLimit = 10
	cfg.ChallengeRateWindow = 60 * time.Second
	cfg.ProofFailureLimit = 10
	cfg.ProofFailureWindow = 60 * time.Second
	cfg.KeypadAvailableTopic = "werkstatt/keypad/available"
	cfg.KeypadChannelTopic = "werkstatt/keypad/channel"
	cfg.KeypadChannels = []string{"2", "3"}
	cfg.KeypadOfflineGrace = grace
	client := newFakeClient()
	rec := metrics.NewRecorder()
	core := NewCore(cfg, nil, nil)
	e := NewEngine(cfg, client, core, rec)
	core.SetSink(e)
	return e, client, rec, keyID, priv
}

func bootstrapSignedEngine(t *testing.T, e *Engine, client *fakeClient) {
	t.Helper()
	e.Start()
	client.deliver("frigate/available", "online")
	client.deliver("frigate/werkstatt/detect/state", "OFF")
	client.deliver("frigate/werkstatt/recordings/state", "OFF")
	client.deliver("werkstatt/door", "closed")
	client.deliver("$SYS/broker/connection/shop.shop/state", "1")
	waitFor(t, time.Second, func() bool { return client.pubCount("frigate/profile/set") > 0 }, "bootstrap")
}

// signedViaMQTT performs a challenge request and proof over the fake broker
// and waits for the result publication.
func signedViaMQTT(t *testing.T, client *fakeClient, priv ed25519.PrivateKey, keyID, action, device string) CommandResult {
	t.Helper()
	beforeCh := client.pubCount("werkstatt/alarm/challenge")
	beforeRes := client.pubCount("werkstatt/alarm/result")
	client.deliver("werkstatt/alarm/challenge/request", string(mustJSON(ChallengeRequest{
		V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: action,
	})))
	waitFor(t, time.Second, func() bool { return client.pubCount("werkstatt/alarm/challenge") > beforeCh }, "challenge")
	chPubs := client.pubsOn("werkstatt/alarm/challenge")
	var ch ChallengeMessage
	if err := json.Unmarshal([]byte(chPubs[len(chPubs)-1].payload), &ch); err != nil {
		t.Fatalf("challenge not JSON: %v", err)
	}
	client.deliver("werkstatt/alarm/proof", string(signProofBytes(priv, keyID, action, ch.Nonce, ch.Expires, device)))
	waitFor(t, time.Second, func() bool { return client.pubCount("werkstatt/alarm/result") > beforeRes }, "result")
	resPubs := client.pubsOn("werkstatt/alarm/result")
	var res CommandResult
	if err := json.Unmarshal([]byte(resPubs[len(resPubs)-1].payload), &res); err != nil {
		t.Fatalf("result not JSON: %v", err)
	}
	return res
}

func armSignedEngine(t *testing.T, e *Engine, client *fakeClient, priv ed25519.PrivateKey, keyID string) {
	t.Helper()
	bootstrapSignedEngine(t, e, client)
	if res := signedViaMQTT(t, client, priv, keyID, CmdArmAway, ""); res.Result != KeypadResultOK {
		t.Fatalf("ARM_AWAY result = %+v", res)
	}
	client.deliver("werkstatt/door", "closed")
	waitFor(t, time.Second, func() bool {
		pubs := client.pubsOn("werkstatt/alarm/state")
		return len(pubs) > 0 && pubs[len(pubs)-1].payload == "armed_away"
	}, "armed_away")
}

func TestSignedEngineDisarms(t *testing.T) {
	e, client, rec, keyID, priv := newSignedTestEngine(t, time.Second)
	armSignedEngine(t, e, client, priv, keyID)

	res := signedViaMQTT(t, client, priv, keyID, KeypadActionDisarm, "shop")
	if res.Result != KeypadResultOK || res.State != "disarmed" || res.Action != KeypadActionDisarm {
		t.Fatalf("result = %+v, want ok/disarmed/disarm", res)
	}
	waitFor(t, time.Second, func() bool {
		pubs := client.pubsOn("werkstatt/alarm/state")
		return len(pubs) > 0 && pubs[len(pubs)-1].payload == "disarmed"
	}, "disarmed publish")
	waitFor(t, time.Second, func() bool {
		return strings.Contains(rec.Render(), `werkstatt_keypad_attempts_total{result="ok"}`)
	}, "ok attempt counter")
	waitFor(t, time.Second, func() bool {
		return strings.Contains(rec.Render(), `werkstatt_alarm_transitions_total{to="disarmed",source="keypad"} 1`)
	}, "keypad disarm transition")
}

func TestSignedEngineArmCommandArmsThroughEngine(t *testing.T) {
	e, client, _, keyID, priv := newSignedTestEngine(t, time.Second)
	bootstrapSignedEngine(t, e, client)

	res := signedViaMQTT(t, client, priv, keyID, KeypadActionArm, "shop")
	if res.Result != KeypadResultOK || res.Action != keypadResolvedArm {
		t.Fatalf("result = %+v, want ok/arm", res)
	}
	waitFor(t, time.Second, func() bool {
		pubs := client.pubsOn("werkstatt/alarm/state")
		return len(pubs) > 0 && pubs[len(pubs)-1].payload == "arming"
	}, "arming publish")
	if n := client.pubCount("werkstatt/keypad/channel"); n != 0 {
		t.Fatalf("keypad/channel published %d times for arm, want 0", n)
	}
}

func TestSignedEngineChannelCommandForwardsToRouter(t *testing.T) {
	e, client, _, keyID, priv := newSignedTestEngine(t, time.Second)
	bootstrapSignedEngine(t, e, client)

	res := signedViaMQTT(t, client, priv, keyID, "cmd:3-", "shop")
	if res.Result != KeypadResultOK || res.State != "disarmed" || res.Action != "cmd:3-" {
		t.Fatalf("result = %+v, want ok/disarmed/cmd:3-", res)
	}
	waitFor(t, time.Second, func() bool { return client.pubCount("werkstatt/keypad/channel") > 0 }, "keypad channel publish")
	if pubs := client.pubsOn("werkstatt/keypad/channel"); pubs[0].payload != "3-" {
		t.Fatalf("keypad/channel payload = %q, want 3-", pubs[0].payload)
	}
}

func TestUnsignedMQTTCommandRejected(t *testing.T) {
	e, client, _, keyID, priv := newSignedTestEngine(t, time.Second)
	armSignedEngine(t, e, client, priv, keyID)

	client.deliver("werkstatt/alarm/cmnd", CmdDisarm)

	waitFor(t, time.Second, func() bool {
		for _, p := range client.pubsOn("werkstatt/alarm/events") {
			if strings.Contains(p.payload, "rejected_unsigned") {
				return true
			}
		}
		return false
	}, "rejected_unsigned audit event")
	pubs := client.pubsOn("werkstatt/alarm/state")
	if pubs[len(pubs)-1].payload != "armed_away" {
		t.Fatalf("state = %q, want armed_away (unsigned DISARM must not apply)", pubs[len(pubs)-1].payload)
	}
}

func TestSignedEngineIgnoredAttemptIsCounted(t *testing.T) {
	e, client, rec, keyID, priv := newSignedTestEngine(t, time.Second)
	bootstrapSignedEngine(t, e, client)

	res := signedViaMQTT(t, client, priv, keyID, KeypadActionDisarm, "")
	if res.Result != KeypadResultIgnored {
		t.Fatalf("result = %+v, want ignored", res)
	}
	waitFor(t, time.Second, func() bool {
		return strings.Contains(rec.Render(), `werkstatt_keypad_attempts_total{result="ignored"} 1`)
	}, "ignored attempt counter")
	if pubs := client.pubsOn("werkstatt/alarm/state"); len(pubs) > 0 && pubs[len(pubs)-1].payload != "disarmed" {
		t.Fatalf("state = %q, want disarmed", pubs[len(pubs)-1].payload)
	}
}

func TestKeypadOfflineFaultAfterGraceAndClear(t *testing.T) {
	e, client, _, _, _ := newSignedTestEngine(t, 10*time.Millisecond)
	bootstrapSignedEngine(t, e, client)

	client.deliver("werkstatt/keypad/available", "offline")
	waitFor(t, time.Second, func() bool {
		return strings.Contains(lastFaultPayload(client), "keypad_offline")
	}, "keypad_offline fault")

	attrs := client.pubsOn("werkstatt/alarm/attributes")
	var a struct {
		Keypad string `json:"keypad"`
	}
	if err := json.Unmarshal([]byte(attrs[len(attrs)-1].payload), &a); err != nil {
		t.Fatalf("attributes not JSON: %v", err)
	}
	if a.Keypad != "offline" {
		t.Fatalf("keypad attribute = %q, want offline", a.Keypad)
	}

	client.deliver("werkstatt/keypad/available", "online")
	waitFor(t, time.Second, func() bool {
		pubs := client.pubsOn("werkstatt/alarm/fault")
		return len(pubs) > 0 && pubs[len(pubs)-1].payload == ""
	}, "fault cleared")
}

// A trigger strobes blink1 only: powering the strip to reach the Feinstaub
// LED would energize the workshop, which the decision owner rejected.
func TestTriggeredStrobeUsesBlink1Only(t *testing.T) {
	e, client, _ := newTestEngine(t)

	e.controlFlash(Data{State: StateTriggered, Flashing: true})

	if n := len(client.pubsOn("werkstatt/strom/cmnd")); n != 0 {
		t.Fatalf("power publishes = %d, want 0", n)
	}
	blink := client.pubsOn("werkstatt/blink1/cmnd")
	red := `{"color":{"r":255,"g":0,"b":0}}`
	black := `{"color":{"r":0,"g":0,"b":0}}`
	if len(blink) != 1 || blink[0].payload != red {
		t.Fatalf("blink1 publishes = %v, want one red", blink)
	}

	e.controlFlash(Data{State: StateTriggered, Flashing: false})
	blink = client.pubsOn("werkstatt/blink1/cmnd")
	if len(blink) != 2 || blink[1].payload != black {
		t.Fatalf("blink1 publishes = %v, want red then black", blink)
	}
	if n := len(client.pubsOn("werkstatt/strom/cmnd")); n != 0 {
		t.Fatalf("power publishes after stop = %d, want 0", n)
	}
}
