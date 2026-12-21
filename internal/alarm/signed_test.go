package alarm

import (
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/uhlig-it/shop-alarm/internal/config"
)

// ---- signed command helpers (ADR 0009) ------------------------------------

func testSigner() (string, ed25519.PublicKey, ed25519.PrivateKey) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return "shop-keypad", priv.Public().(ed25519.PublicKey), priv
}

func testSignedCore(into *recorder) (*Core, *time.Time, string, ed25519.PrivateKey) {
	keyID, pub, priv := testSigner()
	cfg := config.Config{
		ExitDelay:              60 * time.Second,
		DoorEscalation:         60 * time.Second,
		EntryDelay:             30 * time.Second,
		PreArmSweep:            60 * time.Second,
		SupervisionBridgeDelay: 5 * time.Minute,
		FrigateCameraName:      "werkstatt",
		KeypadEnabled:          true,
		SignerKeys:             map[string]ed25519.PublicKey{keyID: pub},
		KeypadChannelTopic:     "werkstatt/keypad/channel",
		KeypadChannels:         []string{"2", "3"},
		ChallengeTTL:           30 * time.Second,
		ChallengeRateLimit:     10,
		ChallengeRateWindow:    60 * time.Second,
		ProofFailureLimit:      10,
		ProofFailureWindow:     60 * time.Second,
	}
	now, clock := testClock(time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC))
	return NewCore(cfg, into, now), clock, keyID, priv
}

func armAwayBaseline(c *Core) {
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)
}

func lastEventData(r *recorder, kind string) map[string]string {
	for i := len(r.events) - 1; i >= 0; i-- {
		if r.events[i] == kind {
			return r.eventData[i]
		}
	}
	return nil
}

func lastKeypadEvent(r *recorder) map[string]string {
	return lastEventData(r, "keypad")
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func signProofBytes(priv ed25519.PrivateKey, keyID, action, nonce string, expires int64, device string) []byte {
	env, err := CanonicalEnvelope(action, keyID, nonce, expires)
	if err != nil {
		panic(err)
	}
	sig := ed25519.Sign(priv, env)
	return mustJSON(ProofMessage{
		V:         EnvelopeVersion,
		Envelope:  EncodeBase64URL(env),
		Signature: EncodeBase64URL(sig),
		Device:    device,
	})
}

// prove runs one full challenge/proof round trip and returns the alarm result.
func prove(t *testing.T, c *Core, r *recorder, priv ed25519.PrivateKey, keyID, action, device string) CommandResult {
	t.Helper()
	c.ChallengeRequest(mustJSON(ChallengeRequest{
		V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: action,
	}))
	if len(r.challenges) == 0 {
		t.Fatalf("no challenge issued for %s/%s (result %+v)", keyID, action, lastResult(r))
	}
	ch := r.challenges[len(r.challenges)-1]
	c.Proof(signProofBytes(priv, keyID, action, ch.Nonce, ch.Expires, device))
	return lastResult(r)
}

// ---- envelope -------------------------------------------------------------

func TestCanonicalEnvelopeRoundTrip(t *testing.T) {
	nonce := strings.Repeat("ab", 32)
	raw, err := CanonicalEnvelope("DISARM", "shop-keypad", nonce, 1766000000)
	if err != nil {
		t.Fatalf("CanonicalEnvelope() error = %v", err)
	}
	want := "shop-alarm-signed-command-v1\naction=DISARM\nkey_id=shop-keypad\nnonce=" + nonce + "\nexpires=1766000000\n"
	if string(raw) != want {
		t.Fatalf("canonical envelope = %q, want %q", raw, want)
	}
	env, err := ParseEnvelope(raw)
	if err != nil {
		t.Fatalf("ParseEnvelope() error = %v", err)
	}
	if env.Action != "DISARM" || env.KeyID != "shop-keypad" || env.Nonce != nonce || env.Expires != 1766000000 {
		t.Fatalf("parsed envelope = %+v", env)
	}
}

// The same fixed vector is asserted in mqtt-keypad's envelope_test.go; it pins
// the canonical envelope and Ed25519 signature across the two repositories.
func TestEnvelopeSharedVector(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	nonce := strings.Repeat("ab", 32)
	env, err := CanonicalEnvelope("disarm", "shop-keypad", nonce, 1766000000)
	if err != nil {
		t.Fatalf("CanonicalEnvelope() error = %v", err)
	}
	got := EncodeBase64URL(ed25519.Sign(priv, env))
	const want = "oF-NZZqQ4TGAXyaq6tBV9TZqVz7BdF48gLVpbhaMHjgSyhs4pjDH_HwibtZ_J74Jy2sK3VH0Ao9ArNsE6_E5DQ"
	if got != want {
		t.Fatalf("signature = %s, want %s", got, want)
	}
}

func FuzzParseEnvelope(f *testing.F) {
	nonce := strings.Repeat("ab", 32)
	good, _ := CanonicalEnvelope("disarm", "shop-keypad", nonce, 1766000000)
	f.Add(good)
	f.Add([]byte("shop-alarm-signed-command-v1\n"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		env, err := ParseEnvelope(raw)
		if err != nil {
			return
		}
		canon, err := CanonicalEnvelope(env.Action, env.KeyID, env.Nonce, env.Expires)
		if err != nil {
			t.Fatalf("parsed envelope does not canonicalize: %v", err)
		}
		if string(canon) != string(raw) {
			t.Fatalf("ParseEnvelope accepted non-canonical bytes: %q", raw)
		}
	})
}

func TestParseEnvelopeRejectsNonCanonicalAndBadFields(t *testing.T) {
	nonce := strings.Repeat("ab", 32)
	good, _ := CanonicalEnvelope("disarm", "shop-keypad", nonce, 1766000000)
	bad := [][]byte{
		[]byte(strings.Replace(string(good), "expires=1766000000", "expires=01766000000", 1)),
		[]byte(strings.Replace(string(good), "key_id=shop-keypad", "key_id=shop keypad", 1)),
		[]byte(strings.Replace(string(good), "nonce="+nonce, "nonce=short", 1)),
		[]byte(strings.Replace(string(good), "disarm", "disarm\nextra=1", 1)),
		[]byte(strings.Replace(string(good), "shop-alarm-signed-command-v1", "shop-alarm-signed-command-v2", 1)),
		[]byte(strings.TrimSuffix(string(good), "\n")),
	}
	for i, raw := range bad {
		if _, err := ParseEnvelope(raw); err == nil {
			t.Errorf("case %d: ParseEnvelope() error = nil, want error for %q", i, raw)
		}
	}
	if _, err := CanonicalEnvelope("bad action", "shop-keypad", nonce, 1); err == nil {
		t.Error("CanonicalEnvelope() accepted an action with a space")
	}
	if _, err := CanonicalEnvelope("disarm", "shop-keypad", strings.Repeat("AB", 32), 1); err == nil {
		t.Error("CanonicalEnvelope() accepted an uppercase nonce")
	}
}

// ---- signed command flow --------------------------------------------------

func TestSignedDisarmConsumesNonce(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	armAwayBaseline(c)

	c.ChallengeRequest(mustJSON(ChallengeRequest{V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: KeypadActionDisarm}))
	if len(r.challenges) != 1 {
		t.Fatalf("challenges = %v, want 1", r.challenges)
	}
	ch := r.challenges[0]
	if len(ch.Nonce) != 64 || ch.KeyID != keyID || ch.Action != KeypadActionDisarm {
		t.Fatalf("challenge = %+v", ch)
	}
	proof := signProofBytes(priv, keyID, KeypadActionDisarm, ch.Nonce, ch.Expires, "shop")
	c.Proof(proof)

	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
	if r.disarmSeq != 1 {
		t.Fatalf("DisarmSequence called %d times, want 1", r.disarmSeq)
	}
	res := lastResult(r)
	if res.Result != KeypadResultOK || res.State != "disarmed" || res.Action != KeypadActionDisarm || res.RequestID != "req-1" || res.KeyID != keyID {
		t.Fatalf("result = %+v", res)
	}
	if got := lastKeypadEvent(r); got == nil || got["result"] != KeypadResultOK || got["key_id"] != keyID || got["device"] != "shop" {
		t.Fatalf("keypad event = %v", got)
	}

	// The same proof a second time must be rejected as a replay.
	c.Proof(proof)
	if res := lastResult(r); res.Result != ResultReplayed {
		t.Fatalf("replay result = %+v, want replayed", res)
	}
	if r.disarmSeq != 1 {
		t.Fatalf("DisarmSequence called %d times after replay, want 1", r.disarmSeq)
	}
}

func TestSignedDisarmIgnoredWhileDisarmed(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)

	res := prove(t, c, r, priv, keyID, KeypadActionDisarm, "")
	if res.Result != KeypadResultIgnored || res.State != "disarmed" {
		t.Fatalf("result = %+v, want ignored/disarmed", res)
	}
	if r.disarmSeq != 0 {
		t.Fatalf("DisarmSequence called %d times, want 0", r.disarmSeq)
	}
}

func TestSignedDisarmClearsEntryDeadline(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	armAwayBaseline(c)
	c.Door(true)

	prove(t, c, r, priv, keyID, KeypadActionDisarm, "")
	d := c.Snapshot()
	if d.State != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", d.State)
	}
	if HasDeadline(d.EntryDeadline) {
		t.Fatal("entry deadline still set after signed disarm")
	}
}

func TestSignedExpiredProofRejected(t *testing.T) {
	r := &recorder{}
	c, clock, keyID, priv := testSignedCore(r)
	armAwayBaseline(c)

	c.ChallengeRequest(mustJSON(ChallengeRequest{V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: KeypadActionDisarm}))
	ch := r.challenges[0]
	*clock = clock.Add(31 * time.Second)
	c.Proof(signProofBytes(priv, keyID, KeypadActionDisarm, ch.Nonce, ch.Expires, ""))

	if res := lastResult(r); res.Result != ResultExpired {
		t.Fatalf("result = %+v, want expired", res)
	}
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
}

func TestSignedInvalidSignatureRejected(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	armAwayBaseline(c)

	c.ChallengeRequest(mustJSON(ChallengeRequest{V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: KeypadActionDisarm}))
	ch := r.challenges[0]
	env, _ := CanonicalEnvelope(KeypadActionDisarm, keyID, ch.Nonce, ch.Expires)
	sig := ed25519.Sign(priv, env)
	sig[0] ^= 0xff
	c.Proof(mustJSON(ProofMessage{V: EnvelopeVersion, Envelope: EncodeBase64URL(env), Signature: EncodeBase64URL(sig)}))

	if res := lastResult(r); res.Result != KeypadResultInvalid {
		t.Fatalf("result = %+v, want invalid", res)
	}
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
}

func TestSignedUnknownKeyRejected(t *testing.T) {
	r := &recorder{}
	c, _, _, priv := testSignedCore(r)
	armAwayBaseline(c)

	c.ChallengeRequest(mustJSON(ChallengeRequest{V: EnvelopeVersion, RequestID: "req-1", KeyID: "other-key", Action: KeypadActionDisarm}))
	if res := lastResult(r); res.Result != ResultUnknownKey {
		t.Fatalf("challenge result = %+v, want unknown_key", res)
	}
	if len(r.challenges) != 0 {
		t.Fatalf("challenges = %v, want none for unknown key", r.challenges)
	}

	// A proof from an unknown key is rejected without a challenge lookup.
	c.Proof(signProofBytes(priv, "other-key", KeypadActionDisarm, strings.Repeat("ab", 32), 9999999999, ""))
	if res := lastResult(r); res.Result != ResultUnknownKey {
		t.Fatalf("proof result = %+v, want unknown_key", res)
	}
}

func TestSignedActionAndKeyBinding(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	armAwayBaseline(c)

	// Challenge bound to disarm; the signer signs arm instead.
	c.ChallengeRequest(mustJSON(ChallengeRequest{V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: KeypadActionDisarm}))
	ch := r.challenges[0]
	c.Proof(signProofBytes(priv, keyID, KeypadActionArm, ch.Nonce, ch.Expires, ""))
	if res := lastResult(r); res.Result != KeypadResultInvalid {
		t.Fatalf("mismatched action result = %+v, want invalid", res)
	}
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
}

func TestSignedArmCommandStartsArming(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	armedBaseline(c)

	res := prove(t, c, r, priv, keyID, KeypadActionArm, "shop")
	if res.Result != KeypadResultOK || res.Action != keypadResolvedArm || res.State != string(StateArming) {
		t.Fatalf("result = %+v, want ok/arm/arming", res)
	}
	if got := c.Snapshot().State; got != StateArming {
		t.Fatalf("state = %s, want arming", got)
	}
	if r.armSeq != 1 {
		t.Fatalf("ArmSequence called %d times, want 1", r.armSeq)
	}
	if got := lastKeypadEvent(r); got == nil || got["result"] != KeypadResultOK || got["action"] != keypadResolvedArm || got["command"] != KeypadActionArm {
		t.Fatalf("keypad event = %v", got)
	}
	if got := lastEventData(r, "transition"); got == nil || got["to"] != string(StateArming) || got["source"] != "keypad" {
		t.Fatalf("arming transition = %v", got)
	}
}

func TestSignedArmCommandBlockedByPreconditions(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)

	res := prove(t, c, r, priv, keyID, KeypadActionArm, "")
	if res.Result != KeypadResultBlocked || res.State != "disarmed" {
		t.Fatalf("result = %+v, want blocked/disarmed", res)
	}
	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
	if !hasEvent(r, "arm_failed") {
		t.Fatalf("events = %v, want arm_failed", r.events)
	}
	if got := lastEventData(r, "arm_failed"); got == nil || got["source"] != "keypad" {
		t.Fatalf("arm_failed = %v", got)
	}
}

func TestSignedArmCommandIgnoredWhileArmed(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	armAwayBaseline(c)
	before := r.armSeq

	res := prove(t, c, r, priv, keyID, KeypadActionArm, "")
	if res.Result != KeypadResultIgnored {
		t.Fatalf("result = %+v, want ignored", res)
	}
	if r.armSeq != before {
		t.Fatalf("ArmSequence called %d times, want %d", r.armSeq, before)
	}
}

func TestSignedChannelCommandForwards(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)

	res := prove(t, c, r, priv, keyID, "cmd:3-", "shop")
	if res.Result != KeypadResultOK || res.Action != "cmd:3-" || res.State != "disarmed" {
		t.Fatalf("result = %+v, want ok/cmd:3-/disarmed", res)
	}
	if len(r.publishes) != 1 {
		t.Fatalf("publishes = %v, want 1", r.publishes)
	}
	p := r.publishes[0]
	if p.topic != "werkstatt/keypad/channel" || p.payload != "3-" || p.qos != 0 || p.retained {
		t.Fatalf("publish = %+v, want 3- on keypad/channel qos0 not retained", p)
	}
	if got := lastKeypadEvent(r); got == nil || got["action"] != "cmd:3-" || got["result"] != KeypadResultOK {
		t.Fatalf("keypad event = %v", got)
	}
}

func TestSignedChannelCommandIgnoredWhileArmed(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	armAwayBaseline(c)

	res := prove(t, c, r, priv, keyID, "cmd:3-", "")
	if res.Result != KeypadResultIgnored {
		t.Fatalf("result = %+v, want ignored", res)
	}
	if len(r.publishes) != 0 {
		t.Fatalf("publishes = %v, want none while armed", r.publishes)
	}
}

func TestSignedChannelCommandInvalid(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	for _, action := range []string{"cmd:9+", "cmd:1+", "cmd:1", "cmd:1-extra", "cmd:"} {
		res := prove(t, c, r, priv, keyID, action, "")
		if res.Result != KeypadResultInvalid {
			t.Errorf("action %q: result = %+v, want invalid", action, res)
		}
	}
	// Characters outside the canonical action alphabet never get a challenge.
	c.ChallengeRequest(mustJSON(ChallengeRequest{V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: "cmd:1*"}))
	if res := lastResult(r); res.Result != KeypadResultInvalid {
		t.Fatalf("bad action result = %+v, want invalid", res)
	}
	if len(r.publishes) != 0 {
		t.Fatalf("publishes = %v, want none for invalid channels", r.publishes)
	}
}

func TestSignedAlarmCommands(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	armedBaseline(c)

	// ARM_AWAY through a signed proof.
	if res := prove(t, c, r, priv, keyID, CmdArmAway, ""); res.Result != KeypadResultOK {
		t.Fatalf("ARM_AWAY result = %+v", res)
	}
	c.Door(false)
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
	// DISARM.
	if res := prove(t, c, r, priv, keyID, CmdDisarm, ""); res.Result != KeypadResultOK {
		t.Fatalf("DISARM result = %+v", res)
	}
	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
	// ACK and REARM are ignored while disarmed.
	if res := prove(t, c, r, priv, keyID, CmdAck, ""); res.Result != KeypadResultIgnored {
		t.Fatalf("ACK while disarmed result = %+v, want ignored", res)
	}
	if res := prove(t, c, r, priv, keyID, CmdRearm, ""); res.Result != KeypadResultIgnored {
		t.Fatalf("REARM while disarmed result = %+v, want ignored", res)
	}
}

func TestUnsignedCommandRejected(t *testing.T) {
	r := &recorder{}
	c, _, _, _ := testSignedCore(r)
	armAwayBaseline(c)

	c.UnsignedCommand(CmdDisarm)

	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
	if got := lastEventData(r, "command"); got == nil || got["result"] != "rejected_unsigned" {
		t.Fatalf("command event = %v, want rejected_unsigned", got)
	}
	if r.disarmSeq != 0 {
		t.Fatalf("DisarmSequence called %d times, want 0", r.disarmSeq)
	}
}

func TestChallengeRateLimit(t *testing.T) {
	r := &recorder{}
	c, _, keyID, _ := testSignedCore(r)
	c.cfg.ChallengeRateLimit = 2

	for i := 0; i < 2; i++ {
		c.ChallengeRequest(mustJSON(ChallengeRequest{V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: KeypadActionDisarm}))
	}
	if len(r.challenges) != 2 {
		t.Fatalf("challenges = %d, want 2", len(r.challenges))
	}
	c.ChallengeRequest(mustJSON(ChallengeRequest{V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: KeypadActionDisarm}))
	if res := lastResult(r); res.Result != ResultRateLimit {
		t.Fatalf("result = %+v, want rate_limited", res)
	}
}

func TestProofFailureRateLimit(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	c.cfg.ProofFailureLimit = 2
	armAwayBaseline(c)

	c.ChallengeRequest(mustJSON(ChallengeRequest{V: EnvelopeVersion, RequestID: "req-1", KeyID: keyID, Action: KeypadActionDisarm}))
	ch := r.challenges[0]
	badProof := signProofBytes(priv, keyID, KeypadActionDisarm, ch.Nonce, ch.Expires, "")
	var pm ProofMessage
	if err := json.Unmarshal(badProof, &pm); err != nil {
		t.Fatal(err)
	}
	env, _ := DecodeBase64URL(pm.Envelope)
	sig, _ := DecodeBase64URL(pm.Signature)
	sig[0] ^= 0xff
	badProof = mustJSON(ProofMessage{V: EnvelopeVersion, Envelope: EncodeBase64URL(env), Signature: EncodeBase64URL(sig)})

	for i := 0; i < 2; i++ {
		c.Proof(badProof)
		if res := lastResult(r); res.Result != KeypadResultInvalid {
			t.Fatalf("attempt %d result = %+v, want invalid", i, res)
		}
	}
	c.Proof(badProof)
	if res := lastResult(r); res.Result != ResultRateLimit {
		t.Fatalf("third attempt result = %+v, want rate_limited", res)
	}
	// Even the valid proof is refused while the failure window is exhausted.
	c.Proof(signProofBytes(priv, keyID, KeypadActionDisarm, ch.Nonce, ch.Expires, ""))
	if res := lastResult(r); res.Result != ResultRateLimit {
		t.Fatalf("valid proof during rate limit = %+v, want rate_limited", res)
	}
}

func TestSignedProofWithoutChallengeInvalid(t *testing.T) {
	r := &recorder{}
	c, _, keyID, priv := testSignedCore(r)
	armAwayBaseline(c)

	c.Proof(signProofBytes(priv, keyID, KeypadActionDisarm, strings.Repeat("cd", 32), 9999999999, ""))
	if res := lastResult(r); res.Result != KeypadResultInvalid {
		t.Fatalf("result = %+v, want invalid", res)
	}
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
}

func TestKeypadAvailabilityAttribute(t *testing.T) {
	r := &recorder{}
	c, _, _, _ := testSignedCore(r)

	if got := c.keypadAttribute(); got != "unknown" {
		t.Fatalf("initial keypad attribute = %q, want unknown", got)
	}
	c.KeypadAvailable(true)
	if got := lastAttrs(r).Keypad; got != "online" {
		t.Fatalf("keypad attribute = %q, want online", got)
	}
	c.KeypadAvailable(false)
	if got := lastAttrs(r).Keypad; got != "offline" {
		t.Fatalf("keypad attribute = %q, want offline", got)
	}
}
