// Package signature 는 업로드 토큰과 웹훅의 HMAC-SHA256 서명을 다룬다.
// 업로드 토큰을 발급하고 웹훅을 받는 쪽 (toonizia-api) 도 같은 형식으로 구현해야 한다.
//
// 업로드 토큰: "<payload>.<sig>"
//
//	payload = base64url(JSON(UploadClaims))           (패딩 없음)
//	sig     = base64url(HMAC(key, "upload-token." + payload))
//
// 웹훅: 요청 헤더
//
//	X-Gateway-Timestamp: <unix seconds>
//	X-Gateway-Signature: hex(HMAC(key, "webhook." + timestamp + "." + body))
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

const (
	TimestampHeader = "X-Gateway-Timestamp"
	SignatureHeader = "X-Gateway-Signature"
)

var (
	ErrMalformed = errors.New("malformed upload token")
	ErrSignature = errors.New("invalid upload token signature")
	ErrExpired   = errors.New("upload token expired")

	ErrWebhookMalformed = errors.New("malformed webhook signature")
	ErrWebhookSignature = errors.New("invalid webhook signature")
	ErrWebhookExpired   = errors.New("webhook timestamp out of tolerance")
)

// UploadClaims 는 업로드 토큰에 담기는 권한. 업로드 경로, 종류, 크기 제한을 발급자가 정한다
type UploadClaims struct {
	UploadId  string            `json:"uploadId"`
	Kind      string            `json:"kind"`              // video | image | audio
	Path      string            `json:"path"`              // kind 디렉토리 기준 저장 경로
	MaxSize   int64             `json:"maxSize,omitempty"` // 0 이면 서버 최대값
	ExpiresAt int64             `json:"exp"`               // unix seconds
	Metadata  map[string]string `json:"metadata,omitempty"`
	// 업로드가 완성되거나 실패하면 결과를 보낼 URL (발급자가 정함). 비어 있으면 웹훅 없음
	CallbackUrl string `json:"callbackUrl,omitempty"`
}

func SignToken(key []byte, claims UploadClaims) (string, error) {
	data, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(data)
	return payload + "." + base64.RawURLEncoding.EncodeToString(tokenMac(key, payload)), nil
}

func VerifyToken(key []byte, token string, now time.Time) (*UploadClaims, error) {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok {
		return nil, ErrMalformed
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return nil, ErrMalformed
	}
	if !hmac.Equal(gotSig, tokenMac(key, payload)) {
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

func tokenMac(key []byte, payload string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("upload-token." + payload))
	return mac.Sum(nil)
}

// SignWebhook 은 X-Gateway-Signature 헤더 값을 만든다
func SignWebhook(key []byte, timestamp time.Time, body []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("webhook." + strconv.FormatInt(timestamp.Unix(), 10) + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhook 은 웹훅 요청의 서명과 시각을 검증한다 (웹훅을 받는 쪽에서 사용)
// timestamp, sig 는 TimestampHeader, SignatureHeader 헤더 값. tolerance 가 0 보다 크면 그보다 오래된 요청은 거부
func VerifyWebhook(key []byte, timestamp, sig string, body []byte, now time.Time, tolerance time.Duration) error {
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
