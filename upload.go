package mgsdk

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dongmedia/mgsdk/signature"
)

// UploadKind selects a REST upload endpoint. Each kind has its own directory
// under the media root and its own accepted formats.
type UploadKind string

// Upload kinds.
const (
	KindVideo UploadKind = "video" // Stored under video/. Accepts .mp4 .mov .mkv .avi.
	KindImage UploadKind = "image" // Stored under img/. Content must be an image.
	KindAudio UploadKind = "audio" // Stored under audio/. Accepts .mp3 .m4a .aac .wav .flac .ogg.
)

// Chunk is one chunk of a REST upload.
//
// With an upload token, the token fixes the upload ID, file name, path and
// callback URL; leave those empty.
type Chunk struct {
	Kind        UploadKind
	UploadID    string // Groups the chunks of one file. See ValidateUploadID.
	FileName    string // Original file name. Its extension is checked against Kind.
	Path        string // Optional destination relative to the kind's directory. Defaults to "<UploadID>/<FileName>".
	ChunkNumber int    // 1 to TotalChunks.
	TotalChunks int
	Overwrite   bool   // Replace an existing file. Not allowed with a token.
	CallbackURL string // Optional result webhook URL. Needed on one chunk only. Not allowed with a token.
	Token       string // Upload token. Empty authenticates with the client's API key.
	Data        io.Reader
}

// ChunkResponse is the gateway's reply to a chunk. File is set once the last
// chunk arrives and the file is assembled.
type ChunkResponse struct {
	UploadID       string          `json:"uploadId"`
	ChunkNumber    int             `json:"chunkNumber"`
	TotalChunks    int             `json:"totalChunks"`
	ReceivedChunks int             `json:"receivedChunks"`
	Completed      bool            `json:"completed"`
	File           *StoredFile     `json:"file,omitempty"`
	Callback       *CallbackResult `json:"callback,omitempty"`
}

// StoredFile describes a file assembled from a REST upload.
type StoredFile struct {
	Path           string `json:"path"` // Relative to the media root, as used by the gRPC methods.
	URL            string `json:"url"`  // Gateway URL path (/media/...).
	Size           int64  `json:"size"`
	ChecksumSHA256 string `json:"checksumSha256"`
}

// CallbackResult is the outcome of the webhook the gateway calls while
// handling the last chunk.
type CallbackResult struct {
	Delivered  bool            `json:"delivered"`
	StatusCode int             `json:"statusCode,omitempty"`
	Response   json.RawMessage `json:"response,omitempty"` // The webhook's JSON response, if any.
	Error      string          `json:"error,omitempty"`
}

// UploadChunk sends one chunk. Chunks may be sent in any order, in parallel,
// and resent; the file is assembled when the last missing chunk arrives.
// The chunk is streamed, not buffered in memory.
func (c *Client) UploadChunk(ctx context.Context, chunk Chunk) (*ChunkResponse, error) {
	if c.restURL == "" {
		return nil, ErrNoREST
	}
	if err := validateChunk(chunk); err != nil {
		return nil, err
	}

	fields := [][2]string{
		{"chunkNumber", strconv.Itoa(chunk.ChunkNumber)},
		{"totalChunks", strconv.Itoa(chunk.TotalChunks)},
	}
	for _, field := range [][2]string{
		{"uploadId", chunk.UploadID},
		{"fileName", chunk.FileName},
		{"path", chunk.Path},
		{"callbackUrl", chunk.CallbackURL},
	} {
		if field[1] != "" {
			fields = append(fields, field)
		}
	}
	if chunk.Overwrite {
		fields = append(fields, [2]string{"overwrite", "true"})
	}

	body, writer := io.Pipe()
	form := multipart.NewWriter(writer)
	go func() {
		writer.CloseWithError(writeChunkForm(form, fields, chunk.FileName, chunk.Data))
	}()
	defer body.Close() // unblocks the writer if the request ends early

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.restURL+"/api/v1/upload/"+string(chunk.Kind), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", form.FormDataContentType())

	var resp ChunkResponse
	if err := c.do(req, chunk.Token, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func writeChunkForm(form *multipart.Writer, fields [][2]string, fileName string, data io.Reader) error {
	for _, field := range fields {
		if err := form.WriteField(field[0], field[1]); err != nil {
			return err
		}
	}
	if fileName == "" {
		fileName = "chunk"
	}
	part, err := form.CreateFormFile("file", fileName)
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, data); err != nil {
		return err
	}
	return form.Close()
}

// ChunkedUpload is a file to upload with [Client.UploadChunked]. The fields
// mean the same as in [Chunk].
type ChunkedUpload struct {
	Kind        UploadKind
	UploadID    string
	FileName    string
	Path        string
	Overwrite   bool
	CallbackURL string
	Token       string
	Reader      io.ReaderAt // Such as an *os.File.
	Size        int64
}

// UploadChunked splits a file into chunks (see [WithRESTChunkSize]), sends
// them in order, and returns the response to the last one.
//
// When the gateway still holds an upload with the same ID (UploadID, or the
// token's upload ID) and chunk count, chunks it already has are skipped, so
// calling UploadChunked again after a failure resumes the upload.
func (c *Client) UploadChunked(ctx context.Context, upload ChunkedUpload) (*ChunkResponse, error) {
	if upload.Size <= 0 || upload.Size > MaxFileSize {
		return nil, fmt.Errorf("mgsdk: upload size must be between 1 and %d, got %d", MaxFileSize, upload.Size)
	}
	totalChunks := int((upload.Size + c.restChunkSize - 1) / c.restChunkSize)
	if totalChunks > MaxTotalChunks {
		return nil, fmt.Errorf("mgsdk: %d chunks exceed the limit of %d; use a larger chunk size", totalChunks, MaxTotalChunks)
	}

	uploadID := upload.UploadID
	if uploadID == "" && upload.Token != "" {
		uploadID = tokenUploadID(upload.Token)
	}
	received := map[int]bool{}
	if uploadID != "" {
		status, err := c.UploadStatus(ctx, uploadID, upload.Token)
		switch {
		case err == nil && status.TotalChunks == totalChunks:
			for _, n := range status.ReceivedChunks {
				received[n] = true
			}
		case err != nil && !IsNotFound(err):
			return nil, err
		}
	}

	var last *ChunkResponse
	for n := 1; n <= totalChunks; n++ {
		if received[n] {
			continue
		}
		offset := int64(n-1) * c.restChunkSize
		size := min(c.restChunkSize, upload.Size-offset)

		resp, err := c.UploadChunk(ctx, Chunk{
			Kind:        upload.Kind,
			UploadID:    upload.UploadID,
			FileName:    upload.FileName,
			Path:        upload.Path,
			ChunkNumber: n,
			TotalChunks: totalChunks,
			Overwrite:   upload.Overwrite,
			CallbackURL: upload.CallbackURL,
			Token:       upload.Token,
			Data:        io.NewSectionReader(upload.Reader, offset, size),
		})
		if err != nil {
			return nil, fmt.Errorf("upload chunk %d/%d: %w", n, totalChunks, err)
		}
		last = resp
	}

	if last == nil || !last.Completed {
		return nil, errors.New("mgsdk: all chunks were sent but the upload did not complete")
	}
	return last, nil
}

// UploadSession is the state of an unfinished REST upload.
type UploadSession struct {
	UploadID       string    `json:"uploadId"`
	Kind           string    `json:"kind"`
	FileName       string    `json:"fileName"`
	Path           string    `json:"path"`
	TotalChunks    int       `json:"totalChunks"`
	Overwrite      bool      `json:"overwrite"`
	MaxSize        int64     `json:"maxSize,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	CallbackURL    string    `json:"callbackUrl,omitempty"`
	ReceivedChunks []int     `json:"receivedChunks"`
}

// UploadStatus returns the state of an unfinished upload, including the chunk
// numbers received so far. An empty token authenticates with the API key.
func (c *Client) UploadStatus(ctx context.Context, uploadID, token string) (*UploadSession, error) {
	if c.restURL == "" {
		return nil, ErrNoREST
	}
	if err := ValidateUploadID(uploadID); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restURL+"/api/v1/upload/"+url.PathEscape(uploadID), nil)
	if err != nil {
		return nil, err
	}
	var session UploadSession
	if err := c.do(req, token, &session); err != nil {
		return nil, err
	}
	return &session, nil
}

// AbortUpload cancels an unfinished upload and deletes its chunks.
// An empty token authenticates with the API key.
func (c *Client) AbortUpload(ctx context.Context, uploadID, token string) error {
	if c.restURL == "" {
		return ErrNoREST
	}
	if err := ValidateUploadID(uploadID); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.restURL+"/api/v1/upload/"+url.PathEscape(uploadID), nil)
	if err != nil {
		return err
	}
	return c.do(req, token, nil)
}

// tokenUploadID reads the upload ID from an upload token's payload, so a
// token upload can be resumed. It does not verify the token; the gateway
// does. It returns "" for a malformed token.
func tokenUploadID(token string) string {
	payload, _, _ := strings.Cut(token, ".")
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return ""
	}
	var claims signature.UploadClaims
	if json.Unmarshal(data, &claims) != nil {
		return ""
	}
	return claims.UploadID
}
