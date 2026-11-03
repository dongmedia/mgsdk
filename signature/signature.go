// Package signature signs and verifies mediagateway upload tokens and webhooks
// with HMAC-SHA256 and a key shared between the gateway and your service
// (the gateway's UPLOAD_SIGNING_KEY).
//
// An upload token lets a browser upload one file directly to the gateway.
// Your service issues it with [SignToken]; the claims fix the destination,
// kind, size limit and expiry, so the browser cannot change them:
//
//	token   = payload + "." + sig
//	payload = base64url(JSON(UploadClaims))                    (no padding)
//	sig     = base64url(HMAC(key, "upload-token." + payload))  (no padding)
//
// When an upload completes or fails, the gateway POSTs a webhook to the
// upload's callback URL, signed in two headers:
//
//	X-Gateway-Timestamp: <unix seconds>
//	X-Gateway-Signature: hex(HMAC(key, "webhook." + timestamp + "." + body))
//
// Verify it with [VerifyWebhook], or use mgsdk.ParseWebhook which also decodes
// the body.
package signature

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Webhook signature headers.
const (
	TimestampHeader = "X-Gateway-Timestamp"
	SignatureHeader = "X-Gateway-Signature"
)

// Errors returned by [VerifyToken], [SignToken] and [VerifyWebhook].
var (
	ErrEmptyKey  = errors.New("signature: empty signing key")
	ErrMalformed = errors.New("signature: malformed upload token")
	ErrSignature = errors.New("signature: invalid upload token signature")
	ErrExpired   = errors.New("signature: upload token expired")
	ErrNoExpiry  = errors.New("signature: upload token has no expiry")

	ErrWebhookMalformed = errors.New("signature: malformed webhook signature headers")
	ErrWebhookSignature = errors.New("signature: invalid webhook signature")
	ErrWebhookExpired   = errors.New("signature: webhook timestamp outside tolerance")
)

// UploadClaims are the permissions carried by an upload token.
// The issuer decides them; the gateway rejects chunks that disagree.
type UploadClaims struct {
	UploadID  string            `json:"uploadId"`
	Kind      string            `json:"kind"`              // "video", "image" or "audio"
	Path      string            `json:"path"`              // Destination, relative to the kind's directory.
	MaxSize   int64             `json:"maxSize,omitempty"` // Byte limit. 0 uses the server's maximum.
	ExpiresAt int64             `json:"exp"`               // Unix seconds.
	Metadata  map[string]string `json:"metadata,omitempty"`
	// CallbackURL receives the upload's result webhook. Empty sends none.
	CallbackURL string `json:"callbackUrl,omitempty"`
}

// SignToken returns an upload token for claims, signed with key.
func SignToken(key []byte, claims UploadClaims) (string, error) {
	if len(key) == 0 {
		return "", ErrEmptyKey
	}
	// The gateway treats a token without exp as expired.
	if claims.ExpiresAt <= 0 {
		return "", ErrNoExpiry
	}
	data, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(data)
	return payload + "." + base64.RawURLEncoding.EncodeToString(tokenMAC(key, payload)), nil
}

// VerifyToken checks token's signature and expiry at now and returns its claims.
func VerifyToken(key []byte, token string, now time.Time) (*UploadClaims, error) {
	if len(key) == 0 {
		return nil, ErrEmptyKey
	}
	payload, sig, ok := strings.Cut(token, ".")
	if !ok {
		return nil, ErrMalformed
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return nil, ErrMalformed
	}
	if !hmac.Equal(gotSig, tokenMAC(key, payload)) {
		return nil, ErrSignature
	}

	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, ErrMalformed
	}
	var claims UploadClaims
	if err := json.Unmarshal(data, &claims); err != nil {
		return nil, ErrMalformed
	}
	if now.Unix() >= claims.ExpiresAt {
		return nil, ErrExpired
	}
	return &claims, nil
}

func tokenMAC(key []byte, payload string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("upload-token." + payload))
	return mac.Sum(nil)
}

// SignWebhook returns the X-Gateway-Signature value for a webhook body sent at timestamp.
func SignWebhook(key []byte, timestamp time.Time, body []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("webhook." + strconv.FormatInt(timestamp.Unix(), 10) + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhook checks a received webhook. timestamp and sig are the values of
// the [TimestampHeader] and [SignatureHeader] headers. When tolerance is > 0,
// a timestamp further than tolerance from now is rejected, which limits replays.
func VerifyWebhook(key []byte, timestamp, sig string, body []byte, now time.Time, tolerance time.Duration) error {
	if len(key) == 0 {
		return ErrEmptyKey
	}
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return ErrWebhookMalformed
	}
	gotSig, err := hex.DecodeString(sig)
	if err != nil {
		return ErrWebhookMalformed
	}
	sent := time.Unix(unix, 0)
	wantSig, _ := hex.DecodeString(SignWebhook(key, sent, body))
	if !hmac.Equal(gotSig, wantSig) {
		return ErrWebhookSignature
	}
	if tolerance > 0 && (now.Sub(sent) > tolerance || sent.Sub(now) > tolerance) {
		return ErrWebhookExpired
	}
	return nil
}
