package alarm

import (
	"strings"
)

// Command result values, published on <root>/alarm/result and in the keypad
// audit event (ADR 0003, ADR 0006, ADR 0009). They describe the attempt, not
// the alarm.
const (
	KeypadResultOK      = "ok"      // accepted: disarm, arm started, or channel forwarded
	KeypadResultDenied  = "denied"  // kept for compatibility; PIN denial is local to the keypad
	KeypadResultLocked  = "locked"  // kept for compatibility; lockout is local to the keypad
	KeypadResultIgnored = "ignored" // no state change: disarmed disarm, or a command while armed
	KeypadResultInvalid = "invalid" // missing, unsupported or malformed action
	KeypadResultBlocked = "blocked" // arm command accepted but an arm precondition failed

	ResultExpired    = "expired"
	ResultReplayed   = "replayed"
	ResultUnknownKey = "unknown_key"
	ResultRateLimit  = "rate_limited"
)

// Keypad actions. The transport is generic: the signer labels the action and
// shop-alarm decides it. ADR 0003 defines disarm; ADR 0006 adds the arm
// command and the channel commands.
const (
	KeypadActionDisarm  = "disarm"
	KeypadActionArm     = "cmd:0"
	keypadCommandPrefix = "cmd:"
	keypadResolvedArm   = "arm"
)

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
// know which channel is radio or power; that mapping is the router's.
func (c *Core) keypadChannelLocked(acts *[]func(), action string) string {
	raw := strings.TrimPrefix(action, keypadCommandPrefix)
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
