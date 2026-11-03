package signature

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

var key = []byte("test-signing-key")

func TestToken(t *testing.T) {
	now := time.Now()
	claims := UploadClaims{UploadID: "u1", Kind: "video", Path: "u1/a.mp4", ExpiresAt: now.Add(time.Hour).Unix(), Metadata: map[string]string{"userId": "7"}}

	token, err := SignToken(key, claims)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyToken(key, token, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.UploadID != "u1" || got.Path != "u1/a.mp4" || got.Metadata["userId"] != "7" {
		t.Fatalf("unexpected claims %+v", got)
	}

	if _, err := VerifyToken(key, token, now.Add(2*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("expected ErrExpired, got %v", err)
	}
	if _, err := VerifyToken([]byte("other"), token, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("expected ErrSignature, got %v", err)
	}
	payload, sig, _ := strings.Cut(token, ".")
	if _, err := VerifyToken(key, payload+"x."+sig, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("expected ErrSignature for tampered payload, got %v", err)
	}
	if _, err := VerifyToken(key, "no-dot", now); !errors.Is(err, ErrMalformed) {
		t.Fatalf("expected ErrMalformed, got %v", err)
	}
	if _, err := SignToken(nil, claims); !errors.Is(err, ErrEmptyKey) {
		t.Fatalf("expected ErrEmptyKey, got %v", err)
	}
	if _, err := SignToken(key, UploadClaims{UploadID: "u1", Kind: "video"}); !errors.Is(err, ErrNoExpiry) {
		t.Fatalf("expected ErrNoExpiry, got %v", err)
	}
}

func TestWebhook(t *testing.T) {
	now := time.Now()
	body := []byte(`{"event":"upload.completed"}`)
	ts := strconv.FormatInt(now.Unix(), 10)
	sig := SignWebhook(key, now, body)

	if err := VerifyWebhook(key, ts, sig, body, now, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := VerifyWebhook(key, ts, sig, []byte("{}"), now, time.Minute); !errors.Is(err, ErrWebhookSignature) {
		t.Fatalf("expected ErrWebhookSignature, got %v", err)
	}
	if err := VerifyWebhook(key, ts, sig, body, now.Add(time.Hour), time.Minute); !errors.Is(err, ErrWebhookExpired) {
		t.Fatalf("expected ErrWebhookExpired, got %v", err)
	}
	if err := VerifyWebhook(key, ts, sig, body, now.Add(time.Hour), 0); err != nil {
		t.Fatalf("zero tolerance should skip the time check, got %v", err)
	}
	if err := VerifyWebhook(key, "abc", sig, body, now, 0); !errors.Is(err, ErrWebhookMalformed) {
		t.Fatalf("expected ErrWebhookMalformed, got %v", err)
	}
}
