package mgsdk

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
)

var uploadIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// ValidatePath reports whether p is a valid remote path: non-empty, relative,
// slash-separated, inside the gateway's media root, and without a segment
// starting with ".". The gateway rejects the same paths.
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
	// The gateway keeps internal state in dot directories, such as .uploads.
	for segment := range strings.SplitSeq(cleaned, "/") {
		if strings.HasPrefix(segment, ".") {
			return fmt.Errorf("mgsdk: path segment starts with \".\": %q", p)
		}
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

// validateChunk checks a chunk the way the gateway does, before it is sent.
// With a token, the token supplies the upload ID, file name, path and
// callback URL, so only the fields that are set are checked.
func validateChunk(chunk Chunk) error {
	if err := validateKind(chunk.Kind); err != nil {
		return err
	}
	if chunk.TotalChunks < 1 || chunk.TotalChunks > MaxTotalChunks {
		return fmt.Errorf("mgsdk: total chunks must be between 1 and %d, got %d", MaxTotalChunks, chunk.TotalChunks)
	}
	if chunk.ChunkNumber < 1 || chunk.ChunkNumber > chunk.TotalChunks {
		return fmt.Errorf("mgsdk: chunk number must be between 1 and %d, got %d", chunk.TotalChunks, chunk.ChunkNumber)
	}
	if chunk.Token != "" && chunk.Overwrite {
		return errors.New("mgsdk: overwrite is not allowed with an upload token")
	}

	if chunk.Token == "" || chunk.UploadID != "" {
		if err := ValidateUploadID(chunk.UploadID); err != nil {
			return err
		}
	}
	if chunk.Token == "" || chunk.FileName != "" {
		if chunk.FileName == "" || strings.ContainsAny(chunk.FileName, `/\`) || strings.HasPrefix(chunk.FileName, ".") {
			return fmt.Errorf("mgsdk: invalid file name %q: want a base name not starting with \".\"", chunk.FileName)
		}
	}
	if chunk.Path != "" {
		if err := ValidatePath(chunk.Path); err != nil {
			return err
		}
	}
	if chunk.CallbackURL != "" {
		u, err := url.Parse(chunk.CallbackURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("mgsdk: callback URL must be an absolute http(s) URL: %q", chunk.CallbackURL)
		}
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
