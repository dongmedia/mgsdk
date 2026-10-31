package mgapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	pb "github.com/donghquinn/mgapi/protobuf"
)

var errNoGrpc = errors.New("mgapi: grpc address is not configured")

// apiKeyCredentials 는 API 키를 "authorization: Bearer <key>" 메타데이터로 보낸다
type apiKeyCredentials struct {
	key        string
	requireTLS bool
}

func (a apiKeyCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + a.key}, nil
}

// RequireTransportSecurity 는 내부망 평문 (h2c) 접속도 허용하기 위해 TLS 설정을 따름
func (a apiKeyCredentials) RequireTransportSecurity() bool {
	return a.requireTLS
}

// ================= Download =================

// OpenDownload 는 path 의 다운로드 스트림을 연다. offset 부터 이어받기 가능
// 반환된 reader 는 받은 크기가 FileInfo.Size - offset 과 다르면 io.EOF 대신 에러를 반환
// 다 읽지 않고 그만두려면 Close 로 스트림을 취소해야 함
func (c *Client) OpenDownload(ctx context.Context, remotePath string, offset int64) (io.ReadCloser, *FileInfo, error) {
	if c.grpc == nil {
		return nil, nil, errNoGrpc
	}
	if err := ValidatePath(remotePath); err != nil {
		return nil, nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	stream, err := c.grpc.DownloadFile(ctx, &pb.DownloadFileRequest{Path: remotePath, Offset: offset})
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("download %s: %w", remotePath, err)
	}

	first, err := stream.Recv()
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("download %s: %w", remotePath, err)
	}
	info := first.GetInfo()
	if info == nil {
		cancel()
		return nil, nil, fmt.Errorf("download %s: gateway did not send file info first", remotePath)
	}

	reader := &downloadReader{stream: stream, remaining: info.GetSize() - offset, cancel: cancel}
	return reader, &FileInfo{
		Path:       info.GetPath(),
		Size:       info.GetSize(),
		ModifiedAt: time.Unix(info.GetModifiedUnix(), 0),
	}, nil
}

// Download 는 path 의 파일 전체를 w 에 쓴다
func (c *Client) Download(ctx context.Context, remotePath string, w io.Writer) (*FileInfo, error) {
	reader, info, err := c.OpenDownload(ctx, remotePath, 0)
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	if _, err := io.Copy(w, reader); err != nil {
		return nil, fmt.Errorf("download %s: %w", remotePath, err)
	}
	return info, nil
}

// DownloadToFile 은 path 의 파일을 localPath 에 저장한다
// 임시 파일에 받은 뒤 rename 하므로 실패해도 불완전한 파일이 남지 않음
func (c *Client) DownloadToFile(ctx context.Context, remotePath, localPath string) (*FileInfo, error) {
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(localPath), filepath.Base(localPath)+".*.part")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name()) // rename 성공 후에는 아무 일도 없음

	info, err := c.Download(ctx, remotePath, tmp)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), localPath); err != nil {
		return nil, err
	}
	return info, nil
}

type downloadReader struct {
	stream    pb.GatewayService_DownloadFileClient
	remaining int64
	pending   []byte
	cancel    context.CancelFunc
}

func (r *downloadReader) Read(buf []byte) (int, error) {
	for len(r.pending) == 0 {
		msg, err := r.stream.Recv()
		if errors.Is(err, io.EOF) {
			if r.remaining != 0 {
				return 0, fmt.Errorf("download ended with %d bytes missing", r.remaining)
			}
			return 0, io.EOF
		}
		if err != nil {
			return 0, err
		}
		r.pending = msg.GetChunk()
	}

	n := copy(buf, r.pending)
	r.pending = r.pending[n:]
	r.remaining -= int64(n)
	return n, nil
}

func (r *downloadReader) Close() error {
	r.cancel()
	return nil
}

// ================= Upload =================

// Upload 는 gRPC 업로드 할 파일
type Upload struct {
	Path        string    // MEDIA_PATH 기준 저장 경로 (e.g. "video/<userId>/<file>")
	Reader      io.Reader // 업로드할 내용
	Size        int64     // 0 보다 크면 서버가 실제 크기와 비교
	ContentType string
	Overwrite   bool // false 면 이미 있는 파일에 대해 ALREADY_EXISTS
}

// UploadFile 은 하나의 파일을 업로드한다. 보낸 내용의 SHA-256 을 서버에 함께 보내 검증함
func (c *Client) UploadFile(ctx context.Context, upload Upload) (*UploadResult, error) {
	if c.grpc == nil {
		return nil, errNoGrpc
	}
	if err := ValidatePath(upload.Path); err != nil {
		return nil, err
	}

	// 로컬 읽기 에러에서 스트림을 닫으면 (CloseSend) 서버가 받은 데까지를 저장하므로 취소해야 함
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := c.grpc.UploadFile(ctx)
	if err != nil {
		return nil, fmt.Errorf("upload %s: %w", upload.Path, err)
	}

	if err := stream.Send(&pb.UploadFileRequest{Payload: &pb.UploadFileRequest_Metadata{Metadata: fileMetadata(upload)}}); err != nil {
		return nil, uploadError(stream, upload.Path, err)
	}

	sum := sha256.New()
	err = sendChunks(io.TeeReader(upload.Reader, sum), func(chunk []byte) error {
		return stream.Send(&pb.UploadFileRequest{Payload: &pb.UploadFileRequest_Chunk{Chunk: chunk}})
	})
	if err != nil {
		return nil, uploadError(stream, upload.Path, err)
	}

	resp, err := stream.CloseAndRecv()
	if err != nil {
		return nil, fmt.Errorf("upload %s: %w", upload.Path, err)
	}
	if checksum := hex.EncodeToString(sum.Sum(nil)); !strings.EqualFold(resp.GetChecksumSha256(), checksum) {
		return nil, fmt.Errorf("upload %s: gateway stored checksum %s, sent %s", upload.Path, resp.GetChecksumSha256(), checksum)
	}

	return uploadResult(resp), nil
}

// UploadLocalFile 은 로컬 파일 localPath 를 remotePath 에 업로드한다
func (c *Client) UploadLocalFile(ctx context.Context, localPath, remotePath string, overwrite bool) (*UploadResult, error) {
	file, err := os.Open(localPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}

	return c.UploadFile(ctx, Upload{Path: remotePath, Reader: file, Size: info.Size(), Overwrite: overwrite})
}

// UploadMultipleFiles 는 여러 파일을 하나의 스트림으로 업로드한다 (최대 MaxBatchFiles 개)
// 서버는 모든 파일 검증이 끝난 뒤 한꺼번에 저장하므로 하나라도 실패하면 아무것도 저장되지 않음
func (c *Client) UploadMultipleFiles(ctx context.Context, uploads []Upload) ([]UploadResult, error) {
	if c.grpc == nil {
		return nil, errNoGrpc
	}
	if len(uploads) == 0 || len(uploads) > MaxBatchFiles {
		return nil, fmt.Errorf("mgapi: batch must have 1 to %d files", MaxBatchFiles)
	}

	files := make([]*pb.FileMetadata, len(uploads))
	for i, upload := range uploads {
		if err := ValidatePath(upload.Path); err != nil {
			return nil, err
		}
		files[i] = fileMetadata(upload)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := c.grpc.UploadMultipleFiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("upload batch: %w", err)
	}

	if err := stream.Send(&pb.UploadMultipleFilesRequest{Payload: &pb.UploadMultipleFilesRequest_Metadata{
		Metadata: &pb.BatchMetadata{Files: files},
	}}); err != nil {
		return nil, uploadError(stream, "batch", err)
	}

	checksums := make([]string, len(uploads))
	for i, upload := range uploads {
		sum := sha256.New()
		err := sendChunks(io.TeeReader(upload.Reader, sum), func(chunk []byte) error {
			return stream.Send(&pb.UploadMultipleFilesRequest{Payload: &pb.UploadMultipleFilesRequest_Chunk{
				Chunk: &pb.BatchFileChunk{FileIndex: int32(i), Data: chunk},
			}})
		})
		if err != nil {
			return nil, uploadError(stream, upload.Path, err)
		}
		checksums[i] = hex.EncodeToString(sum.Sum(nil))
	}

	resp, err := stream.CloseAndRecv()
	if err != nil {
		return nil, fmt.Errorf("upload batch: %w", err)
	}
	uploaded := resp.GetUploadedFiles()
	if len(uploaded) != len(uploads) {
		return nil, fmt.Errorf("upload batch: gateway stored %d of %d files", len(uploaded), len(uploads))
	}

	results := make([]UploadResult, len(uploaded))
	for i, file := range uploaded {
		if !strings.EqualFold(file.GetChecksumSha256(), checksums[i]) {
			return nil, fmt.Errorf("upload %s: gateway stored checksum %s, sent %s", file.GetPath(), file.GetChecksumSha256(), checksums[i])
		}
		results[i] = *uploadResult(file)
	}
	return results, nil
}

func fileMetadata(upload Upload) *pb.FileMetadata {
	return &pb.FileMetadata{
		Path:         upload.Path,
		ContentType:  upload.ContentType,
		ExpectedSize: upload.Size,
		Overwrite:    upload.Overwrite,
	}
}

func uploadResult(resp *pb.UploadFileResponse) *UploadResult {
	return &UploadResult{Path: resp.GetPath(), Size: resp.GetTotalBytes(), ChecksumSha256: resp.GetChecksumSha256()}
}

// errLocalRead 는 스트림이 아니라 업로드할 내용을 읽다가 난 에러
var errLocalRead = errors.New("read upload source")

// sendChunks 는 reader 를 GrpcChunkSize 단위로 send 한다
// Send 는 반환 전에 메시지를 직렬화하므로 버퍼 하나를 재사용
func sendChunks(reader io.Reader, send func([]byte) error) error {
	buf := make([]byte, GrpcChunkSize)
	for {
		n, readErr := io.ReadFull(reader, buf)
		if n > 0 {
			if err := send(buf[:n]); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("%w: %w", errLocalRead, readErr)
		}
	}
}

// uploadError 는 업로드가 멈춘 이유를 반환한다
// Send 가 io.EOF 면 서버가 스트림을 끝낸 것이고, 실제 에러는 CloseAndRecv 로 받아야 함
func uploadError[T any](stream interface{ CloseAndRecv() (T, error) }, name string, err error) error {
	if errors.Is(err, io.EOF) {
		if _, recvErr := stream.CloseAndRecv(); recvErr != nil {
			err = recvErr
		}
	}
	return fmt.Errorf("upload %s: %w", name, err)
}
