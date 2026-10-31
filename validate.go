package mgapi

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

var uploadIdPattern = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// ValidatePath 는 MEDIA_PATH 기준 상대경로인지 검사한다 (서버도 같은 경로를 거부함)
func ValidatePath(p string) error {
	if p == "" {
		return errors.New("mgapi: empty path")
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
		return fmt.Errorf("mgapi: path must be relative: %s", p)
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("mgapi: invalid path: %s", p)
	}
	return nil
}

// ValidateUploadId 는 REST 청크 업로드의 uploadId 형식 ([A-Za-z0-9-] 8~64자) 을 검사한다
func ValidateUploadId(uploadId string) error {
	if !uploadIdPattern.MatchString(uploadId) {
		return fmt.Errorf("mgapi: invalid upload id %q: must be 8-64 of [A-Za-z0-9-]", uploadId)
	}
	return nil
}

func validateKind(kind UploadKind) error {
	switch kind {
	case KindVideo, KindImage, KindAudio:
		return nil
	}
	return fmt.Errorf("mgapi: unknown upload kind %q", kind)
}
