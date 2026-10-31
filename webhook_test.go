package mgsdk

import (
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/donghquinn/mgsdk/signature"
)

func TestParseWebhook(t *testing.T) {
	key := []byte("signing-key")
	body := `{"event":"upload.completed","uploadId":"u1","kind":"video","path":"video/a.mp4","size":10}`
	now := time.Now()

	req := httptest.NewRequest("POST", "/hook", strings.NewReader(body))
	req.Header.Set(signature.TimestampHeader, strconv.FormatInt(now.Unix(), 10))
	req.Header.Set(signature.SignatureHeader, signature.SignWebhook(key, now, []byte(body)))
	event, err := ParseWebhook(req, key, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if event.Event != WebhookUploadCompleted || event.UploadID != "u1" || event.Size != 10 {
		t.Fatalf("unexpected event %+v", event)
	}

	req = httptest.NewRequest("POST", "/hook", strings.NewReader(body))
	req.Header.Set(signature.TimestampHeader, strconv.FormatInt(now.Unix(), 10))
	req.Header.Set(signature.SignatureHeader, signature.SignWebhook([]byte("other"), now, []byte(body)))
	if _, err := ParseWebhook(req, key, time.Minute); !errors.Is(err, signature.ErrWebhookSignature) {
		t.Fatalf("expected signature error, got %v", err)
	}

	old := now.Add(-time.Hour)
	req = httptest.NewRequest("POST", "/hook", strings.NewReader(body))
	req.Header.Set(signature.TimestampHeader, strconv.FormatInt(old.Unix(), 10))
	req.Header.Set(signature.SignatureHeader, signature.SignWebhook(key, old, []byte(body)))
	if _, err := ParseWebhook(req, key, time.Minute); !errors.Is(err, signature.ErrWebhookExpired) {
		t.Fatalf("expected expired error, got %v", err)
	}

	if _, err := ParseWebhook(req, nil, time.Minute); !errors.Is(err, signature.ErrEmptyKey) {
		t.Fatalf("expected empty key error, got %v", err)
	}
}
