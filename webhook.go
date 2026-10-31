package mgsdk

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/donghquinn/mgsdk/signature"
)

// Webhook event names.
const (
	WebhookUploadCompleted = "upload.completed"
	WebhookUploadFailed    = "upload.failed"
)

// maxWebhookBody bounds the webhook body ParseWebhook reads.
const maxWebhookBody = 1 << 20

// WebhookEvent is the body of the webhook the gateway sends to an upload's
// callback URL when the upload completes or fails.
//
// The gateway retries failed deliveries, so the same upload can be reported
// more than once; handle events idempotently.
type WebhookEvent struct {
	Event          string            `json:"event"` // WebhookUploadCompleted or WebhookUploadFailed
	UploadID       string            `json:"uploadId"`
	Kind           string            `json:"kind"`
	Path           string            `json:"path"`                     // Relative to the media root.
	URL            string            `json:"url,omitempty"`            // Gateway URL path (/media/...). Completed only.
	Size           int64             `json:"size,omitempty"`           // Completed only.
	ChecksumSHA256 string            `json:"checksumSha256,omitempty"` // Completed only.
	Error          string            `json:"error,omitempty"`          // Failure reason. Failed only.
	Metadata       map[string]string `json:"metadata,omitempty"`       // The upload token's metadata.
	CompletedAt    *time.Time        `json:"completedAt,omitempty"`
	FailedAt       *time.Time        `json:"failedAt,omitempty"`
}

// ParseWebhook verifies a webhook request's signature with signingKey (the
// gateway's UPLOAD_SIGNING_KEY) and decodes its body. When tolerance is > 0,
// requests whose timestamp is further than tolerance from now are rejected.
//
// A gateway without a signing key sends unsigned webhooks; decode those with
// [DecodeWebhook] only if the endpoint is otherwise protected.
func ParseWebhook(r *http.Request, signingKey []byte, tolerance time.Duration) (*WebhookEvent, error) {
	if len(signingKey) == 0 {
		return nil, signature.ErrEmptyKey
	}
	body, err := readWebhookBody(r)
	if err != nil {
		return nil, err
	}
	err = signature.VerifyWebhook(signingKey,
		r.Header.Get(signature.TimestampHeader), r.Header.Get(signature.SignatureHeader),
		body, time.Now(), tolerance)
	if err != nil {
		return nil, err
	}
	return DecodeWebhook(body)
}

// DecodeWebhook decodes a webhook body without verifying it.
func DecodeWebhook(body []byte) (*WebhookEvent, error) {
	var event WebhookEvent
	if err := json.Unmarshal(body, &event); err != nil {
		return nil, fmt.Errorf("mgsdk: decode webhook body: %w", err)
	}
	return &event, nil
}

func readWebhookBody(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody+1))
	if err != nil {
		return nil, fmt.Errorf("mgsdk: read webhook body: %w", err)
	}
	if len(body) > maxWebhookBody {
		return nil, errors.New("mgsdk: webhook body too large")
	}
	return body, nil
}
