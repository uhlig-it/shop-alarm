package alarm

import (
	"crypto/sha256"
	"crypto/subtle"
	"strconv"
	"strings"
	"time"
)

// Keypad result values, published on <root>/keypad/result and in the keypad
// audit event (ADR 0003 and ADR 0006). They describe the attempt, not the alarm.
const (
	KeypadResultOK      = "ok"      // accepted: correct PIN disarmed, arm started, or channel forwarded
	KeypadResultDenied  = "denied"  // wrong PIN while armed
	KeypadResultLocked  = "locked"  // attempt while locked out, no comparison
	KeypadResultIgnored = "ignored" // no comparison: disarmed, or a command while armed
	KeypadResultInvalid = "invalid" // missing, unsupported or malformed action
	KeypadResultBlocked = "blocked" // arm command accepted but an arm precondition failed
)

// Keypad actions. The transport is generic: the reader labels the action and
// shop-alarm decides it. ADR 0003 defines disarm; ADR 0006 adds the arm
// command and the channel commands.
const (
	KeypadActionDisarm  = "disarm"
	KeypadActionArm     = "cmd:0"
	keypadCommandPrefix = "cmd:"
	keypadResolvedArm   = "arm"
)

// KeypadAttempt is one completed keypad input as published by the reader:
// {"pin":"...","device":"...","action":"disarm"}, or
// {"pin":"","device":"...","action":"cmd:0|cmd:<channel><sign>"}.
// Action is mandatory.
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

// Keypad handles one completed attempt. The policy lives here, not in the
// reader: a plain PIN disarms while armed, `cmd:0` arms while disarmed, and a
// `cmd:<channel><sign>` command is gated to disarmed and forwarded to
// mqtt-router. Every attempt produces one keypad audit event and one result.
func (c *Core) Keypad(attempt KeypadAttempt) {
	c.commit(func(acts *[]func()) {
		if !c.cfg.KeypadEnabled {
			return
		}
		result, action := c.keypadPolicyLocked(acts, attempt)
		state := string(c.data.State)
		details := map[string]string{
			"action": action,
			"result": result,
			"state":  state,
		}
		// The raw wire action matters when the resolved label differs (`cmd:0`
		// resolves to `arm`). Channel commands keep their raw action.
		if attempt.Action != action {
			details["command"] = attempt.Action
		}
		// The failure counter belongs to the disarm PIN only; an arm or channel
		// command must not look like a failed PIN in the audit.
		if action == KeypadActionDisarm {
			details["failures"] = strconv.Itoa(c.keypadFailures)
		}
		if attempt.Device != "" {
			details["device"] = attempt.Device
		}
		*acts = append(*acts, func() { c.out.Event("keypad", details) })
		*acts = append(*acts, func() { c.out.KeypadResult(result, state, action) })
	})
}

// keypadPolicyLocked dispatches on the action and returns both the result and
// the action label used in the audit and result message.
func (c *Core) keypadPolicyLocked(acts *[]func(), attempt KeypadAttempt) (result, action string) {
	switch {
	case attempt.Action == KeypadActionDisarm:
		return c.keypadDisarmLocked(acts, attempt), KeypadActionDisarm
	case attempt.Action == KeypadActionArm:
		return c.keypadArmLocked(acts), keypadResolvedArm
	case strings.HasPrefix(attempt.Action, keypadCommandPrefix):
		return c.keypadChannelLocked(acts, attempt), attempt.Action
	default:
		return KeypadResultInvalid, attempt.Action
	}
}

// keypadDisarmLocked applies the ADR 0003 policy: while disarmed it does not
// compare the PIN, so the keypad cannot become a PIN oracle while the shop is
// open. While armed it compares, counts failures and locks out.
func (c *Core) keypadDisarmLocked(acts *[]func(), attempt KeypadAttempt) string {
	if c.data.State == StateDisarmed {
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

// keypadArmLocked runs the existing arm path without a PIN, but only while the
// alarm is disarmed. The arm preconditions are the same as for ARM_AWAY; a
// precondition failure is reported as `blocked`, not `denied`.
func (c *Core) keypadArmLocked(acts *[]func()) string {
	if c.data.State != StateDisarmed {
		return KeypadResultIgnored
	}
	switch c.arm(acts, "keypad") {
	case armStarted:
		return KeypadResultOK
	case armRefusedPreconditions:
		return KeypadResultBlocked
	default:
		return KeypadResultIgnored
	}
}

// keypadChannelLocked validates a channel command, gates it to disarmed and
// forwards the raw <channel><sign> payload to mqtt-router. The alarm does not
// know which channel is lights, radio or power; that mapping is the router's.
func (c *Core) keypadChannelLocked(acts *[]func(), attempt KeypadAttempt) string {
	raw := strings.TrimPrefix(attempt.Action, keypadCommandPrefix)
	channel, sign, ok := splitKeypadChannel(raw)
	if !ok || !c.keypadChannelAllowed(channel) {
		return KeypadResultInvalid
	}
	if c.data.State != StateDisarmed {
		return KeypadResultIgnored
	}
	payload := []byte(channel + string(sign))
	*acts = append(*acts, func() { c.out.Publish(c.cfg.KeypadChannelTopic, payload, 0, false) })
	return KeypadResultOK
}

// splitKeypadChannel splits "1-" into channel "1" and sign '-'. The channel is
// digits only; the sign must be the final '+' or '-'.
func splitKeypadChannel(raw string) (channel string, sign byte, ok bool) {
	if len(raw) < 2 {
		return "", 0, false
	}
	sign = raw[len(raw)-1]
	if sign != '+' && sign != '-' {
		return "", 0, false
	}
	channel = raw[:len(raw)-1]
	for i := 0; i < len(channel); i++ {
		if channel[i] < '0' || channel[i] > '9' {
			return "", 0, false
		}
	}
	return channel, sign, true
}

func (c *Core) keypadChannelAllowed(channel string) bool {
	for _, allowed := range c.cfg.KeypadChannels {
		if channel == allowed {
			return true
		}
	}
	return false
}

// keypadPINMatches compares SHA-256 digests in constant time, so the
// comparison neither short-circuits on the first differing digit nor leaks the
// PIN length through an early length check.
func keypadPINMatches(want, got string) bool {
	w := sha256.Sum256([]byte(want))
	g := sha256.Sum256([]byte(got))
	return subtle.ConstantTimeCompare(w[:], g[:]) == 1
}
