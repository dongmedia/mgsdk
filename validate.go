package mgsdk

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

var uploadIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// ValidatePath reports whether p is a valid remote path: non-empty, relative,
// slash-separated and inside the gateway's media root. The gateway rejects
// the same paths.
func ValidatePath(p string) error {
	if p == "" {
		return errors.New("mgsdk: empty path")
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
		return fmt.Errorf("mgsdk: path must be relative and slash-separated: %q", p)
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("mgsdk: path escapes the media root: %q", p)
	}
	return nil
}

// ValidateUploadID reports whether id is a valid REST upload ID:
// 8 to 64 characters of [A-Za-z0-9-].
func ValidateUploadID(id string) error {
	if !uploadIDPattern.MatchString(id) {
		return fmt.Errorf("mgsdk: invalid upload ID %q: want 8-64 characters of [A-Za-z0-9-]", id)
	}
	return nil
}

func validateKind(kind UploadKind) error {
	switch kind {
	case KindVideo, KindImage, KindAudio:
		return nil
	}
	return fmt.Errorf("mgsdk: unknown upload kind %q", kind)
}
