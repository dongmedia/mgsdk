package mgsdk

import (
	"context"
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
)

// ErrNoREST is returned by REST methods when the client has no REST URL.
var ErrNoREST = errors.New("mgsdk: REST URL is not configured")

// UploadKind selects a REST upload endpoint. Each kind has its own directory
// under the media root and its own accepted formats.
type UploadKind string

// Upload kinds.
const (
	KindVideo UploadKind = "video" // Stored under video/. Accepts .mp4 .mov .mkv .avi.
	KindImage UploadKind = "image" // Stored under img/. Content must be an image.
	KindAudio UploadKind = "audio" // Stored under audio/. Accepts .mp3 .m4a .aac .wav .flac .ogg.
)

// APIError is a non-2xx response from the REST API.
type APIError struct {
	StatusCode int    `json:"-"`
	Code       string `json:"code"`    // gRPC-style code name, such as "NotFound", or an API-specific code.
	Message    string `json:"message"` // Human-readable reason.
}

func (e *APIError) Error() string {
	return fmt.Sprintf("mgsdk: %d %s: %s", e.StatusCode, e.Code, e.Message)
}

// IsNotFound reports whether err is a REST 404 response.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// ================= Chunk upload =================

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
	if err := validateKind(chunk.Kind); err != nil {
		return nil, err
	}
	if chunk.Token == "" {
		if err := ValidateUploadID(chunk.UploadID); err != nil {
			return nil, err
		}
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
// When UploadID is set and the gateway still holds an upload with that ID and
// the same chunk count, chunks it already has are skipped, so calling
// UploadChunked again after a failure resumes the upload.
func (c *Client) UploadChunked(ctx context.Context, upload ChunkedUpload) (*ChunkResponse, error) {
	if upload.Size <= 0 {
		return nil, errors.New("mgsdk: upload size must be greater than 0")
	}
	totalChunks := int((upload.Size + c.restChunkSize - 1) / c.restChunkSize)
	if totalChunks > MaxTotalChunks {
		return nil, fmt.Errorf("mgsdk: %d chunks exceed the limit of %d; use a larger chunk size", totalChunks, MaxTotalChunks)
	}

	received := map[int]bool{}
	if upload.UploadID != "" {
		status, err := c.UploadStatus(ctx, upload.UploadID, upload.Token)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.restURL+"/api/v1/upload/"+url.PathEscape(uploadID), nil)
	if err != nil {
		return err
	}
	return c.do(req, token, nil)
}

// ================= Media =================

// MediaQuery filters [Client.ListMedia]. Empty fields match everything.
type MediaQuery struct {
	Name      string // Exact file name.
	Type      string // "video", "image" or "audio".
	UserID    string
	Extension string // "mp4" or ".mp4".
}

// MediaItem is a stored file.
type MediaItem struct {
	ID        string    `json:"file_id"`
	Name      string    `json:"file_name"`
	Type      string    `json:"file_type"`
	Size      int64     `json:"file_size"`
	Path      string    `json:"file_path"`
	UserID    *string   `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ListMedia lists stored files, newest first.
func (c *Client) ListMedia(ctx context.Context, query MediaQuery) ([]MediaItem, error) {
	if c.restURL == "" {
		return nil, ErrNoREST
	}
	params := url.Values{}
	for key, value := range map[string]string{"name": query.Name, "type": query.Type, "user": query.UserID, "ext": query.Extension} {
		if value != "" {
			params.Set(key, value)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restURL+"/media/list?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Result []MediaItem `json:"result"`
	}
	if err := c.do(req, "", &resp); err != nil {
		return nil, err
	}
	return resp.Result, nil
}

// MediaURL returns the public URL of a stored file, such as an HLS playlist
// ("trans/video/<id>/master.m3u8"). Media URLs need no authentication.
func (c *Client) MediaURL(mediaPath string) (string, error) {
	if c.restURL == "" {
		return "", ErrNoREST
	}
	if err := ValidatePath(mediaPath); err != nil {
		return "", err
	}
	segments := strings.Split(mediaPath, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return c.restURL + "/media/" + strings.Join(segments, "/"), nil
}

// Health checks that the gateway's HTTP server is up.
func (c *Client) Health(ctx context.Context) error {
	if c.restURL == "" {
		return ErrNoREST
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restURL+"/health", nil)
	if err != nil {
		return err
	}
	return c.do(req, "", nil)
}

// do sends req, authenticating with token or else the API key, and decodes a
// JSON response into out. Non-2xx responses become *APIError.
func (c *Client) do(req *http.Request, token string, out any) error {
	credential := token
	if credential == "" {
		credential = c.apiKey
	}
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &APIError{StatusCode: resp.StatusCode}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		if json.Unmarshal(data, apiErr) != nil || apiErr.Code == "" {
			apiErr.Code = http.StatusText(resp.StatusCode)
			apiErr.Message = strings.TrimSpace(string(data))
		}
		return apiErr
	}

	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("mgsdk: decode %s %s response: %w", req.Method, req.URL.Path, err)
	}
	return nil
}
