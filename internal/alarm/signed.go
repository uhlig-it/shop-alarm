package alarm

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"strings"
	"time"
)

// ADR 0009: signed alarm commands.
//
// A signer (mqtt-keypad today) requests a fresh single-use challenge bound to
// its key id and the action, then publishes an Ed25519 proof over the canonical
// envelope. The alarm stores only public keys, consumes the nonce under the
// same lock as the state transition, and applies its existing policy.

const (
	maxChallengePending = 256
	maxProofPayload     = 4096
	nonceBytes          = 32
	consumedRetention   = 5 * time.Minute
)

// ChallengeRequest is published by a signer on <root>/alarm/challenge/request.
type ChallengeRequest struct {
	V         int    `json:"v"`
	RequestID string `json:"request_id"`
	KeyID     string `json:"key_id"`
	Action    string `json:"action"`
}

// ChallengeMessage is the alarm's response on <root>/alarm/challenge.
type ChallengeMessage struct {
	V         int    `json:"v"`
	RequestID string `json:"request_id,omitempty"`
	KeyID     string `json:"key_id,omitempty"`
	Action    string `json:"action,omitempty"`
	Nonce     string `json:"nonce,omitempty"`
	Expires   int64  `json:"expires,omitempty"`
}

// ProofMessage is published by a signer on <root>/alarm/proof. Device is
// informational (audit only) and is not part of the signed envelope.
type ProofMessage struct {
	V         int    `json:"v"`
	Envelope  string `json:"envelope"`
	Signature string `json:"signature"`
	Device    string `json:"device,omitempty"`
}

// CommandResult is published by the alarm on <root>/alarm/result. It is used
// both for accepted commands and for challenge/proof rejections.
type CommandResult struct {
	V         int    `json:"v"`
	RequestID string `json:"request_id,omitempty"`
	KeyID     string `json:"key_id,omitempty"`
	Action    string `json:"action,omitempty"`
	Result    string `json:"result"`
	State     string `json:"state,omitempty"`
}

type challengeEntry struct {
	keyID     string
	action    string
	requestID string
	expires   time.Time
}

type rateWindow struct {
	start time.Time
	count int
}

// ChallengeRequest handles one signer challenge request. Unknown keys and
// unsupported actions are rejected with a result; issuance is rate-limited per
// key id and the registry is bounded.
func (c *Core) ChallengeRequest(payload []byte) {
	var req ChallengeRequest
	parseErr := json.Unmarshal(payload, &req)

	c.commit(func(acts *[]func()) {
		if parseErr != nil {
			c.resultLocked(acts, CommandResult{Result: KeypadResultInvalid})
			return
		}
		if req.V != EnvelopeVersion || !validKeyID(req.RequestID) || !validKeyID(req.KeyID) || !validAction(req.Action) {
			c.resultLocked(acts, CommandResult{
				RequestID: req.RequestID, KeyID: req.KeyID, Action: req.Action, Result: KeypadResultInvalid,
			})
			return
		}
		if _, ok := c.signers[req.KeyID]; !ok {
			c.resultLocked(acts, CommandResult{
				RequestID: req.RequestID, KeyID: req.KeyID, Action: req.Action, Result: ResultUnknownKey,
			})
			return
		}
		if !supportedSignedAction(req.Action) {
			c.resultLocked(acts, CommandResult{
				RequestID: req.RequestID, KeyID: req.KeyID, Action: req.Action, Result: KeypadResultInvalid,
			})
			return
		}
		now := c.now()
		c.pruneLocked(now)
		if !allowWindow(c.challengeRate, req.KeyID, now, c.cfg.ChallengeRateLimit, c.cfg.ChallengeRateWindow) {
			c.resultLocked(acts, CommandResult{
				RequestID: req.RequestID, KeyID: req.KeyID, Action: req.Action, Result: ResultRateLimit,
			})
			return
		}
		if len(c.challenges) >= maxChallengePending {
			c.pruneLocked(now)
			if len(c.challenges) >= maxChallengePending {
				c.resultLocked(acts, CommandResult{
					RequestID: req.RequestID, KeyID: req.KeyID, Action: req.Action, Result: ResultRateLimit,
				})
				return
			}
		}
		nonce, err := newNonce()
		if err != nil {
			slog.Error("challenge nonce generation failed", "error", err)
			c.resultLocked(acts, CommandResult{
				RequestID: req.RequestID, KeyID: req.KeyID, Action: req.Action, Result: KeypadResultInvalid,
			})
			return
		}
		ttl := c.cfg.ChallengeTTL
		if ttl <= 0 {
			ttl = 30 * time.Second
		}
		expires := now.Add(ttl)
		c.challenges[nonce] = challengeEntry{
			keyID:     req.KeyID,
			action:    req.Action,
			requestID: req.RequestID,
			expires:   expires,
		}
		*acts = append(*acts, func() {
			c.out.Challenge(ChallengeMessage{
				V:         EnvelopeVersion,
				RequestID: req.RequestID,
				KeyID:     req.KeyID,
				Action:    req.Action,
				Nonce:     nonce,
				Expires:   expires.Unix(),
			})
		})
	})
}

// Proof verifies one signed command and, only after the signature and the
// challenge binding are valid, consumes the nonce and applies the policy.
func (c *Core) Proof(payload []byte) {
	var msg ProofMessage
	parseErr := json.Unmarshal(payload, &msg)
	tooBig := len(payload) > maxProofPayload

	c.commit(func(acts *[]func()) {
		if parseErr != nil || tooBig || msg.V != EnvelopeVersion {
			c.resultLocked(acts, CommandResult{Result: KeypadResultInvalid})
			return
		}
		envBytes, err := DecodeBase64URL(msg.Envelope)
		if err != nil {
			c.resultLocked(acts, CommandResult{Result: KeypadResultInvalid})
			return
		}
		sig, err := DecodeBase64URL(msg.Signature)
		if err != nil || len(sig) != ed25519.SignatureSize {
			c.resultLocked(acts, CommandResult{Result: KeypadResultInvalid})
			return
		}
		env, err := ParseEnvelope(envBytes)
		if err != nil {
			c.resultLocked(acts, CommandResult{Result: KeypadResultInvalid})
			return
		}
		pub, ok := c.signers[env.KeyID]
		if !ok {
			c.resultLocked(acts, CommandResult{
				KeyID: env.KeyID, Action: env.Action, Result: ResultUnknownKey,
			})
			return
		}
		now := c.now()
		if windowBlocked(c.proofFailureRate, env.KeyID, now, c.cfg.ProofFailureLimit, c.cfg.ProofFailureWindow) {
			c.resultLocked(acts, CommandResult{
				KeyID: env.KeyID, Action: env.Action, Result: ResultRateLimit,
			})
			return
		}
		if !ed25519.Verify(pub, envBytes, sig) {
			recordWindow(c.proofFailureRate, env.KeyID, now, c.cfg.ProofFailureWindow)
			c.resultLocked(acts, CommandResult{
				KeyID: env.KeyID, Action: env.Action, Result: KeypadResultInvalid,
			})
			return
		}
		ch, ok := c.challenges[env.Nonce]
		if !ok {
			if _, wasConsumed := c.consumed[env.Nonce]; wasConsumed {
				c.resultLocked(acts, CommandResult{
					KeyID: env.KeyID, Action: env.Action, Result: ResultReplayed,
				})
				return
			}
			recordWindow(c.proofFailureRate, env.KeyID, now, c.cfg.ProofFailureWindow)
			c.resultLocked(acts, CommandResult{
				KeyID: env.KeyID, Action: env.Action, Result: KeypadResultInvalid,
			})
			return
		}
		if ch.keyID != env.KeyID || ch.action != env.Action || ch.expires.Unix() != env.Expires {
			recordWindow(c.proofFailureRate, env.KeyID, now, c.cfg.ProofFailureWindow)
			c.resultLocked(acts, CommandResult{
				RequestID: ch.requestID, KeyID: env.KeyID, Action: env.Action, Result: KeypadResultInvalid,
			})
			return
		}
		if !now.Before(ch.expires) {
			delete(c.challenges, env.Nonce)
			c.resultLocked(acts, CommandResult{
				RequestID: ch.requestID, KeyID: env.KeyID, Action: env.Action, Result: ResultExpired,
			})
			return
		}
		// Consume the nonce and apply the state transition in one critical
		// section, so a replay racing the first proof cannot also succeed.
		delete(c.challenges, env.Nonce)
		c.consumed[env.Nonce] = ch.expires.Add(consumedRetention)
		result, label := c.applySignedLocked(acts, env.Action, env.KeyID, msg.Device)
		c.resultLocked(acts, CommandResult{
			RequestID: ch.requestID, KeyID: env.KeyID, Action: label, Result: result,
		})
	})
}

// applySignedLocked applies one verified action through the existing policy
// functions and emits the audit event. Keypad-style actions (disarm, cmd:*) use
// the keypad audit kind and source; alarm commands use the command kind.
func (c *Core) applySignedLocked(acts *[]func(), action, keyID, device string) (result, label string) {
	keypadAction := action == KeypadActionDisarm || strings.HasPrefix(action, keypadCommandPrefix)
	source := "command"
	if keypadAction {
		source = "keypad"
	}

	switch {
	case action == KeypadActionDisarm:
		label = KeypadActionDisarm
		if c.data.State == StateDisarmed {
			result = KeypadResultIgnored
		} else {
			c.disarm(acts, source)
			result = KeypadResultOK
		}
	case action == KeypadActionArm:
		label = keypadResolvedArm
		result = c.keypadArmLocked(acts)
	case strings.HasPrefix(action, keypadCommandPrefix):
		label = action
		result = c.keypadChannelLocked(acts, action)
	case action == CmdArmAway:
		label = action
		result = armOutcomeResult(c.arm(acts, source))
	case action == CmdDisarm:
		label = action
		c.disarm(acts, source)
		result = KeypadResultOK
	case action == CmdAck:
		label = action
		if c.data.State == StateTriggered {
			c.ack(acts)
			result = KeypadResultOK
		} else {
			result = KeypadResultIgnored
		}
	case action == CmdRearm:
		label = action
		if c.data.State == StateTriggered {
			c.rearm(acts)
			result = KeypadResultOK
		} else {
			result = KeypadResultIgnored
		}
	default:
		label = action
		result = KeypadResultInvalid
	}

	details := map[string]string{
		"action": label,
		"result": result,
		"state":  string(c.data.State),
		"key_id": keyID,
	}
	if action != label {
		details["command"] = action
	}
	if device != "" {
		details["device"] = device
	}
	kind := "command"
	if keypadAction {
		kind = "keypad"
	}
	*acts = append(*acts, func() { c.out.Event(kind, details) })
	return result, label
}

func armOutcomeResult(o armOutcome) string {
	switch o {
	case armStarted:
		return KeypadResultOK
	case armRefusedPreconditions:
		return KeypadResultBlocked
	default:
		return KeypadResultIgnored
	}
}

func supportedSignedAction(action string) bool {
	switch action {
	case KeypadActionDisarm, KeypadActionArm, CmdArmAway, CmdDisarm, CmdAck, CmdRearm:
		return true
	}
	return strings.HasPrefix(action, keypadCommandPrefix)
}

func (c *Core) resultLocked(acts *[]func(), r CommandResult) {
	r.V = EnvelopeVersion
	if r.State == "" {
		r.State = string(c.data.State)
	}
	*acts = append(*acts, func() { c.out.CommandResult(r) })
}

func (c *Core) pruneLocked(now time.Time) {
	for nonce, ch := range c.challenges {
		if !now.Before(ch.expires) {
			delete(c.challenges, nonce)
		}
	}
	for nonce, until := range c.consumed {
		if !now.Before(until) {
			delete(c.consumed, nonce)
		}
	}
}

func newNonce() (string, error) {
	b := make([]byte, nonceBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func allowWindow(m map[string]*rateWindow, key string, now time.Time, limit int, window time.Duration) bool {
	if limit <= 0 || window <= 0 {
		return true
	}
	w := m[key]
	if w == nil || now.Sub(w.start) >= window {
		w = &rateWindow{start: now}
		m[key] = w
	}
	if w.count >= limit {
		return false
	}
	w.count++
	return true
}

func windowBlocked(m map[string]*rateWindow, key string, now time.Time, limit int, window time.Duration) bool {
	if limit <= 0 || window <= 0 {
		return false
	}
	w := m[key]
	if w == nil {
		return false
	}
	if now.Sub(w.start) >= window {
		delete(m, key)
		return false
	}
	return w.count >= limit
}

func recordWindow(m map[string]*rateWindow, key string, now time.Time, window time.Duration) {
	if window <= 0 {
		return
	}
	w := m[key]
	if w == nil || now.Sub(w.start) >= window {
		w = &rateWindow{start: now}
		m[key] = w
	}
	w.count++
}
