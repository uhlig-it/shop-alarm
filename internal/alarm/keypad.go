package alarm

import (
	"crypto/sha256"
	"crypto/subtle"
	"strconv"
	"time"
)

// Keypad result values, published on <root>/keypad/result and in the keypad
// audit event (ADR 0003 §2). They describe the attempt, not the alarm.
const (
	KeypadResultOK      = "ok"      // correct PIN, alarm disarmed
	KeypadResultDenied  = "denied"  // wrong PIN while armed
	KeypadResultLocked  = "locked"  // attempt while locked out, no comparison
	KeypadResultIgnored = "ignored" // disarmed; no comparison, no failure count
	KeypadResultInvalid = "invalid" // missing or unsupported action
)

// KeypadActionDisarm is the only action v1 accepts. The transport stays
// generic (the reader labels the action but does not decide it), so future
// actions are a policy and configuration change, not a protocol change.
const KeypadActionDisarm = "disarm"

// KeypadAttempt is one completed keypad input as published by the reader:
// {"pin":"...","device":"...","action":"disarm"}. Action is mandatory.
type KeypadAttempt struct {
	PIN    string `json:"pin"`
	Device string `json:"device,omitempty"`
	Action string `json:"action"`
}

// keypadAttribute returns the reader availability exposed as the `keypad`
// attribute. The zero value is reported as "unknown" until the retained
// availability topic arrives.
func (c *Core) keypadAttribute() string {
	if c.keypadAvailable == "" {
		return "unknown"
	}
	return c.keypadAvailable
}

// KeypadAvailable records the reader's retained online/offline availability.
// The offline grace and the keypad_offline fault live in the engine, which
// owns the timer; the core only exposes the attribute.
func (c *Core) KeypadAvailable(online bool) {
	c.commit(func(acts *[]func()) {
		v := "offline"
		if online {
			v = "online"
		}
		if c.keypadAvailable == v {
			return
		}
		c.keypadAvailable = v
		*acts = append(*acts, c.attributesAct())
	})
}

// Keypad handles one completed attempt. The policy is deliberately small and
// lives here, not in the reader: v1 accepts only `disarm`, ignores attempts
// while disarmed, and compares the PIN in constant time otherwise. Every
// accepted attempt produces one keypad audit event and one result message.
func (c *Core) Keypad(attempt KeypadAttempt) {
	c.commit(func(acts *[]func()) {
		if !c.cfg.KeypadEnabled {
			return
		}
		result := c.keypadPolicyLocked(acts, attempt)
		state := string(c.data.State)
		details := map[string]string{
			"action":   attempt.Action,
			"result":   result,
			"state":    state,
			"failures": strconv.Itoa(c.keypadFailures),
		}
		if attempt.Device != "" {
			details["device"] = attempt.Device
		}
		*acts = append(*acts, func() { c.out.Event("keypad", details) })
		*acts = append(*acts, func() { c.out.KeypadResult(result, state, attempt.Action) })
	})
}

// keypadPolicyLocked applies the v1 state matrix and returns the result.
// It never reveals whether a guess was correct while the alarm is disarmed.
func (c *Core) keypadPolicyLocked(acts *[]func(), attempt KeypadAttempt) string {
	if attempt.Action != KeypadActionDisarm {
		return KeypadResultInvalid
	}
	if c.data.State == StateDisarmed {
		// The keypad must not become a PIN oracle while the alarm is off:
		// no comparison, no failure count, no actor sequence.
		return KeypadResultIgnored
	}
	now := c.now()
	if HasDeadline(c.keypadLockedUntil) && now.Before(c.keypadLockedUntil) {
		return KeypadResultLocked
	}
	if keypadPINMatches(c.cfg.KeypadPIN, attempt.PIN) {
		c.keypadFailures = 0
		c.keypadLockedUntil = time.Time{}
		c.disarm(acts, "keypad")
		return KeypadResultOK
	}
	c.keypadFailures++
	switch {
	case c.keypadFailures >= c.cfg.KeypadLockoutHardAfter:
		c.keypadLockedUntil = now.Add(c.cfg.KeypadLockoutHard)
	case c.keypadFailures >= c.cfg.KeypadLockoutAfter:
		c.keypadLockedUntil = now.Add(c.cfg.KeypadLockout)
	}
	return KeypadResultDenied
}

// keypadPINMatches compares SHA-256 digests in constant time, so the
// comparison neither short-circuits on the first differing digit nor leaks the
// PIN length through an early length check.
func keypadPINMatches(want, got string) bool {
	w := sha256.Sum256([]byte(want))
	g := sha256.Sum256([]byte(got))
	return subtle.ConstantTimeCompare(w[:], g[:]) == 1
}
