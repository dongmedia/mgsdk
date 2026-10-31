package mgapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/donghquinn/mgsdk/signature"
)

const (
	WebhookUploadCompleted = "upload.completed"
	WebhookUploadFailed    = "upload.failed"
)

// WebhookEvent 는 업로드가 완성되거나 실패했을 때 callbackUrl 로 오는 웹훅 본문
// 같은 uploadId 의 웹훅이 여러 번 올 수 있으므로 받는 쪽은 멱등하게 처리해야 함
type WebhookEvent struct {
	Event          string            `json:"event"` // upload.completed | upload.failed
	UploadId       string            `json:"uploadId"`
	Kind           string            `json:"kind"`
	Path           string            `json:"path"`                     // MEDIA_PATH 기준 경로
	Url            string            `json:"url,omitempty"`            // /media/... (completed)
	Size           int64             `json:"size,omitempty"`           // completed
	ChecksumSha256 string            `json:"checksumSha256,omitempty"` // completed
	Error          string            `json:"error,omitempty"`          // failed 사유
	Metadata       map[string]string `json:"metadata,omitempty"`       // 업로드 토큰의 metadata 그대로
	CompletedAt    *time.Time        `json:"completedAt,omitempty"`
	FailedAt       *time.Time        `json:"failedAt,omitempty"`
}

// ParseWebhook 은 웹훅 요청의 서명을 검증하고 본문을 읽는다
// signingKey 는 UPLOAD_SIGNING_KEY. 비어 있으면 서명 검증 없이 읽음 (서버도 서명 없이 보냄)
// tolerance 가 0 보다 크면 그보다 오래된 요청은 거부 (재전송 공격 방지)
func ParseWebhook(r *http.Request, signingKey []byte, tolerance time.Duration) (*WebhookEvent, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1024*1024))
	if err != nil {
		return nil, fmt.Errorf("read webhook body: %w", err)
	}

	if len(signingKey) > 0 {
		err := signature.VerifyWebhook(signingKey,
			r.Header.Get(signature.TimestampHeader), r.Header.Get(signature.SignatureHeader),
			body, time.Now(), tolerance)
		if err != nil {
			return nil, err
		}
	}

	var event WebhookEvent
	if err := json.Unmarshal(body, &event); err != nil {
		return nil, fmt.Errorf("decode webhook body: %w", err)
	}
	return &event, nil
}
