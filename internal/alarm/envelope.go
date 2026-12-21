package alarm

import (
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

// Signed command envelope (ADR 0009).
//
// The canonical bytes are fixed and versioned so that any signer (the Go
// keypad, a future HA signer or an operator tool) produces exactly the same
// input for Ed25519. JSON is used only for transport; the signature is always
// over the canonical envelope bytes below, never over a JSON serialisation.
//
//	v1:
//	shop-alarm-signed-command-v1\n
//	action=<action>\n
//	key_id=<key_id>\n
//	nonce=<64 lowercase hex>\n
//	expires=<unix seconds>\n
const (
	EnvelopeVersion = 1
	envelopePrefix  = "shop-alarm-signed-command-v1"
	maxEnvelopeLen  = 512
	maxActionLen    = 64
	maxKeyIDLen     = 64
	nonceLen        = 64
)

// Envelope is one parsed signed command.
type Envelope struct {
	Action  string
	KeyID   string
	Nonce   string
	Expires int64
}

// CanonicalEnvelope returns the exact bytes a signer signs and the alarm
// verifies. It rejects fields that would make the encoding ambiguous.
func CanonicalEnvelope(action, keyID, nonce string, expires int64) ([]byte, error) {
	if !validAction(action) || !validKeyID(keyID) || !validNonce(nonce) || expires <= 0 {
		return nil, errors.New("invalid envelope fields")
	}
	var b strings.Builder
	b.WriteString(envelopePrefix)
	b.WriteByte('\n')
	b.WriteString("action=")
	b.WriteString(action)
	b.WriteByte('\n')
	b.WriteString("key_id=")
	b.WriteString(keyID)
	b.WriteByte('\n')
	b.WriteString("nonce=")
	b.WriteString(nonce)
	b.WriteByte('\n')
	b.WriteString("expires=")
	b.WriteString(strconv.FormatInt(expires, 10))
	b.WriteByte('\n')
	return []byte(b.String()), nil
}

// ParseEnvelope parses canonical envelope bytes and re-canonicalises them to
// reject any non-canonical spelling. The returned Envelope is what the alarm
// binds against its challenge registry.
func ParseEnvelope(raw []byte) (Envelope, error) {
	if len(raw) == 0 || len(raw) > maxEnvelopeLen {
		return Envelope{}, errors.New("envelope size")
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) != 6 || lines[5] != "" || lines[0] != envelopePrefix {
		return Envelope{}, errors.New("envelope format")
	}
	if !strings.HasPrefix(lines[1], "action=") ||
		!strings.HasPrefix(lines[2], "key_id=") ||
		!strings.HasPrefix(lines[3], "nonce=") ||
		!strings.HasPrefix(lines[4], "expires=") {
		return Envelope{}, errors.New("envelope fields")
	}
	expiresRaw := strings.TrimPrefix(lines[4], "expires=")
	expires, err := strconv.ParseInt(expiresRaw, 10, 64)
	if err != nil || strconv.FormatInt(expires, 10) != expiresRaw {
		return Envelope{}, errors.New("envelope expires")
	}
	env := Envelope{
		Action:  strings.TrimPrefix(lines[1], "action="),
		KeyID:   strings.TrimPrefix(lines[2], "key_id="),
		Nonce:   strings.TrimPrefix(lines[3], "nonce="),
		Expires: expires,
	}
	canon, err := CanonicalEnvelope(env.Action, env.KeyID, env.Nonce, env.Expires)
	if err != nil || string(canon) != string(raw) {
		return Envelope{}, errors.New("envelope not canonical")
	}
	return env, nil
}

func validAction(action string) bool {
	if len(action) == 0 || len(action) > maxActionLen {
		return false
	}
	for i := 0; i < len(action); i++ {
		c := action[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == ':' || c == '+' || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

func validKeyID(keyID string) bool {
	if len(keyID) == 0 || len(keyID) > maxKeyIDLen {
		return false
	}
	for i := 0; i < len(keyID); i++ {
		c := keyID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validNonce(nonce string) bool {
	if len(nonce) != nonceLen {
		return false
	}
	for i := 0; i < len(nonce); i++ {
		c := nonce[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			continue
		}
		return false
	}
	return true
}

// EncodeBase64URL and DecodeBase64URL use unpadded base64url everywhere on the
// wire so proofs are stable across implementations.
func EncodeBase64URL(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func DecodeBase64URL(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(s)
}
