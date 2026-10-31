package mgapi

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

var errNoRest = errors.New("mgapi: rest url is not configured")

// UploadKind 는 REST 청크 업로드 종류. 종류별로 저장 디렉토리와 허용 형식이 다름
type UploadKind string

const (
	KindVideo UploadKind = "video" // video/ (.mp4 .mov .mkv .avi)
	KindImage UploadKind = "image" // img/ (내용이 이미지여야 함)
	KindAudio UploadKind = "audio" // audio/ (.mp3 .m4a .aac .wav .flac .ogg)
)

// APIError 는 REST API 의 에러 응답 ({"status", "code", "message"})
type APIError struct {
	StatusCode int
	Code       string `json:"code"`
	Message    string `json:"message"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("mediagateway: %d %s: %s", e.StatusCode, e.Code, e.Message)
}

// IsNotFound 는 err 가 REST 404 응답인지 확인
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// ================= Chunk upload =================

// Chunk 는 청크 업로드 요청 하나
type Chunk struct {
	Kind        UploadKind
	UploadId    string // 같은 파일의 청크를 묶는 키. 토큰 업로드면 생략 (토큰 값 사용)
	FileName    string // 원본 파일명. 토큰 업로드면 생략
	Path        string // 선택. 종류별 디렉토리 기준 저장 경로. 기본값 {uploadId}/{fileName}
	ChunkNumber int    // 1 부터 TotalChunks 까지
	TotalChunks int
	Overwrite   bool   // API 키 업로드만 가능
	CallbackUrl string // 선택. 완성/실패 결과 웹훅 URL (API 키 업로드만. 첫 청크에만 보내도 됨)
	Token       string // 업로드 토큰. 비어 있으면 API 키로 인증
	Data        io.Reader
}

// ChunkResponse 는 청크 업로드 응답. 마지막 청크 (Completed) 면 File 이 채워짐
type ChunkResponse struct {
	UploadId       string          `json:"uploadId"`
	ChunkNumber    int             `json:"chunkNumber"`
	TotalChunks    int             `json:"totalChunks"`
	ReceivedChunks int             `json:"receivedChunks"`
	Completed      bool            `json:"completed"`
	File           *FileResponse   `json:"file,omitempty"`
	Callback       *CallbackResult `json:"callback,omitempty"`
}

type FileResponse struct {
	Path           string `json:"path"` // MEDIA_PATH 기준 경로 (gRPC API 의 path 와 같음)
	Url            string `json:"url"`  // 게이트웨이 기준 URL (/media/...)
	Size           int64  `json:"size"`
	ChecksumSha256 string `json:"checksumSha256"`
}

// CallbackResult 는 마지막 청크 요청 안에서 호출한 웹훅 결과
type CallbackResult struct {
	Delivered  bool            `json:"delivered"`
	StatusCode int             `json:"statusCode,omitempty"`
	Response   json.RawMessage `json:"response,omitempty"` // 웹훅 응답 본문 (JSON 일 때만)
	Error      string          `json:"error,omitempty"`
}

// UploadChunk 는 청크 하나를 업로드한다. 청크는 순서 상관없이, 병렬로, 재전송 가능
func (c *Client) UploadChunk(ctx context.Context, chunk Chunk) (*ChunkResponse, error) {
	if c.restUrl == "" {
		return nil, errNoRest
	}
	if err := validateKind(chunk.Kind); err != nil {
		return nil, err
	}
	if chunk.Token == "" {
		if err := ValidateUploadId(chunk.UploadId); err != nil {
			return nil, err
		}
	}

	fields := map[string]string{
		"chunkNumber": strconv.Itoa(chunk.ChunkNumber),
		"totalChunks": strconv.Itoa(chunk.TotalChunks),
	}
	setIf := func(key, value string) {
		if value != "" {
			fields[key] = value
		}
	}
	setIf("uploadId", chunk.UploadId)
	setIf("fileName", chunk.FileName)
	setIf("path", chunk.Path)
	setIf("callbackUrl", chunk.CallbackUrl)
	if chunk.Overwrite {
		fields["overwrite"] = "true"
	}

	// 청크 (최대 100MB) 를 메모리에 올리지 않도록 multipart 본문을 파이프로 스트리밍
	body, writer := io.Pipe()
	form := multipart.NewWriter(writer)
	go func() {
		writer.CloseWithError(writeChunkForm(form, fields, chunk.FileName, chunk.Data))
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.restUrl+"/api/v1/upload/"+string(chunk.Kind), body)
	if err != nil {
		body.Close()
		return nil, err
	}
	req.Header.Set("Content-Type", form.FormDataContentType())

	var resp ChunkResponse
	if err := c.do(req, chunk.Token, &resp); err != nil {
		body.Close()
		return nil, err
	}
	return &resp, nil
}

func writeChunkForm(form *multipart.Writer, fields map[string]string, fileName string, data io.Reader) error {
	for key, value := range fields {
		if err := form.WriteField(key, value); err != nil {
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

// ChunkedUpload 는 UploadChunked 로 올릴 파일
type ChunkedUpload struct {
	Kind        UploadKind
	UploadId    string // 토큰 업로드면 생략
	FileName    string // 토큰 업로드면 생략
	Path        string
	Overwrite   bool
	CallbackUrl string
	Token       string
	Reader      io.ReaderAt // *os.File 등
	Size        int64
}

// UploadChunked 는 파일을 청크로 나눠 순서대로 업로드하고 마지막 청크의 응답을 반환한다
// 같은 uploadId 의 업로드가 서버에 남아 있으면 이미 받은 청크는 건너뜀 (이어올리기)
func (c *Client) UploadChunked(ctx context.Context, upload ChunkedUpload) (*ChunkResponse, error) {
	if upload.Size <= 0 {
		return nil, errors.New("mgapi: upload size must be greater than 0")
	}
	totalChunks := int((upload.Size + c.restChunkSize - 1) / c.restChunkSize)
	if totalChunks > MaxTotalChunks {
		return nil, fmt.Errorf("mgapi: %d chunks exceed the limit of %d. increase the chunk size", totalChunks, MaxTotalChunks)
	}

	received := map[int]bool{}
	if upload.UploadId != "" {
		status, err := c.UploadStatus(ctx, upload.UploadId, upload.Token)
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
			UploadId:    upload.UploadId,
			FileName:    upload.FileName,
			Path:        upload.Path,
			ChunkNumber: n,
			TotalChunks: totalChunks,
			Overwrite:   upload.Overwrite,
			CallbackUrl: upload.CallbackUrl,
			Token:       upload.Token,
			Data:        io.NewSectionReader(upload.Reader, offset, size),
		})
		if err != nil {
			return nil, fmt.Errorf("upload chunk %d/%d: %w", n, totalChunks, err)
		}
		last = resp
	}

	if last == nil || !last.Completed {
		return nil, errors.New("mgapi: all chunks were sent but the upload did not complete")
	}
	return last, nil
}

// UploadStatus 는 업로드 세션 정보 (받은 청크 번호 목록)
type UploadStatus struct {
	UploadId       string `json:"uploadId"`
	Kind           string `json:"kind"`
	FileName       string `json:"fileName"`
	Path           string `json:"path"`
	TotalChunks    int    `json:"totalChunks"`
	Overwrite      bool   `json:"overwrite"`
	MaxSize        int64  `json:"maxSize,omitempty"`
	CallbackUrl    string `json:"callbackUrl,omitempty"`
	ReceivedChunks []int  `json:"receivedChunks"`
}

// UploadStatus 는 진행 중인 업로드의 상태를 조회한다. token 이 비어 있으면 API 키로 인증
func (c *Client) UploadStatus(ctx context.Context, uploadId, token string) (*UploadStatus, error) {
	if c.restUrl == "" {
		return nil, errNoRest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restUrl+"/api/v1/upload/"+url.PathEscape(uploadId), nil)
	if err != nil {
		return nil, err
	}
	var status UploadStatus
	if err := c.do(req, token, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// AbortUpload 는 업로드를 중단하고 받은 청크를 삭제한다
func (c *Client) AbortUpload(ctx context.Context, uploadId, token string) error {
	if c.restUrl == "" {
		return errNoRest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.restUrl+"/api/v1/upload/"+url.PathEscape(uploadId), nil)
	if err != nil {
		return err
	}
	return c.do(req, token, nil)
}

// ================= Media =================

// MediaQuery 는 미디어 목록 조회 조건. 빈 값은 조건 없음
type MediaQuery struct {
	Name      string // 파일명
	Type      string // video | image | audio
	UserId    string
	Extension string // "mp4" 또는 ".mp4"
}

type MediaItem struct {
	Id        string    `json:"file_id"`
	Name      string    `json:"file_name"`
	Type      string    `json:"file_type"`
	Size      int64     `json:"file_size"`
	Path      string    `json:"file_path"`
	UserId    *string   `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ListMedia 는 저장된 미디어 목록을 조회한다 (GET /media/list)
func (c *Client) ListMedia(ctx context.Context, query MediaQuery) ([]MediaItem, error) {
	if c.restUrl == "" {
		return nil, errNoRest
	}
	params := url.Values{}
	for key, value := range map[string]string{"name": query.Name, "type": query.Type, "user": query.UserId, "ext": query.Extension} {
		if value != "" {
			params.Set(key, value)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restUrl+"/media/list?"+params.Encode(), nil)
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

// MediaUrl 은 MEDIA_PATH 기준 경로의 재생/다운로드 URL (e.g. "trans/video/<id>/master.m3u8")
func (c *Client) MediaUrl(mediaPath string) (string, error) {
	if c.restUrl == "" {
		return "", errNoRest
	}
	if err := ValidatePath(mediaPath); err != nil {
		return "", err
	}
	segments := strings.Split(mediaPath, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return c.restUrl + "/media/" + strings.Join(segments, "/"), nil
}

// Health 는 게이트웨이 HTTP 서버 상태를 확인한다
func (c *Client) Health(ctx context.Context) error {
	if c.restUrl == "" {
		return errNoRest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restUrl+"/health", nil)
	if err != nil {
		return err
	}
	return c.do(req, "", nil)
}

// do 는 요청을 보내고 JSON 응답을 out 에 담는다. 2xx 가 아니면 *APIError
// token 이 있으면 토큰, 없으면 API 키를 Authorization 헤더로 보냄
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
		return fmt.Errorf("decode %s %s response: %w", req.Method, req.URL.Path, err)
	}
	return nil
}
