package mgsdk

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

	pb "github.com/dongmedia/mgsdk/gatewaypb"
)

// apiKeyCredentials sends the API key as "authorization: Bearer <key>" metadata.
type apiKeyCredentials struct {
	key        string
	requireTLS bool
}

func (a apiKeyCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + a.key}, nil
}

// RequireTransportSecurity follows WithTLS, so the key can also be sent over
// plaintext h2c inside a private network.
func (a apiKeyCredentials) RequireTransportSecurity() bool {
	return a.requireTLS
}

// ================= Download =================

// FileInfo describes a stored file.
type FileInfo struct {
	Path       string
	Size       int64 // Size of the whole file, regardless of the download offset.
	ModifiedAt time.Time
}

// OpenDownload starts downloading remotePath from byte offset and returns a
// reader of the remaining content.
//
// The reader returns an error instead of [io.EOF] when the stream ends before
// FileInfo.Size-offset bytes arrive. Close it when done; closing early cancels
// the stream.
func (c *Client) OpenDownload(ctx context.Context, remotePath string, offset int64) (io.ReadCloser, *FileInfo, error) {
	if c.grpc == nil {
		return nil, nil, ErrNoGRPC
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

// Download writes the whole of remotePath to w.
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

// DownloadToFile saves remotePath to localPath, creating its directory.
// It writes to a temporary file and renames it, so a failed download leaves
// no partial file behind.
func (c *Client) DownloadToFile(ctx context.Context, remotePath, localPath string) (*FileInfo, error) {
	var info *FileInfo
	err := saveToFile(localPath, func(w io.Writer) (err error) {
		info, err = c.Download(ctx, remotePath, w)
		return err
	})
	if err != nil {
		return nil, err
	}
	return info, nil
}

// saveToFile creates localPath's directory, lets write fill a temporary file
// beside localPath, and renames it into place only when write succeeds.
func saveToFile(localPath string, write func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(localPath), filepath.Base(localPath)+".*.part")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed

	err = write(tmp)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), localPath)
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

// Upload is a file to upload over gRPC.
type Upload struct {
	Path        string    // Destination, relative to the media root (e.g. "video/<user>/<file>").
	Reader      io.Reader // Content to upload.
	Size        int64     // When > 0, the gateway rejects content of a different size. At most MaxFileSize.
	ContentType string
	Overwrite   bool // When false, an existing file fails with codes.AlreadyExists.
	// ChecksumSHA256 is the optional hex SHA-256 of the content. When set, the
	// gateway verifies it before storing the file and fails with
	// codes.DataLoss on a mismatch. Without it, the client can only detect
	// corruption after the file is stored.
	ChecksumSHA256 string
}

// UploadResult describes a file stored by a gRPC upload.
type UploadResult struct {
	Path           string
	Size           int64
	ChecksumSHA256 string // Hex SHA-256 of the stored content.
}

// UploadFile streams one file to the gateway. The gateway stores it only once
// the whole stream has arrived, and the client checks the SHA-256 the gateway
// reports against the content it sent.
func (c *Client) UploadFile(ctx context.Context, upload Upload) (*UploadResult, error) {
	if c.grpc == nil {
		return nil, ErrNoGRPC
	}
	if err := validateUpload(upload); err != nil {
		return nil, err
	}

	// On a local read error the stream is cancelled, not closed: closing it
	// would make the gateway store what had been sent so far.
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

// UploadLocalFile uploads the local file localPath to remotePath.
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

// UploadMultipleFiles streams up to [MaxBatchFiles] files in one call.
// The gateway stores them all only after every file is verified, so either
// all files are stored or none is. Results are in the order of uploads.
func (c *Client) UploadMultipleFiles(ctx context.Context, uploads []Upload) ([]UploadResult, error) {
	if c.grpc == nil {
		return nil, ErrNoGRPC
	}
	if len(uploads) == 0 || len(uploads) > MaxBatchFiles {
		return nil, fmt.Errorf("mgsdk: a batch must have 1 to %d files, got %d", MaxBatchFiles, len(uploads))
	}

	files := make([]*pb.FileMetadata, len(uploads))
	for i, upload := range uploads {
		if err := validateUpload(upload); err != nil {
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
		Path:           upload.Path,
		ContentType:    upload.ContentType,
		ExpectedSize:   upload.Size,
		Overwrite:      upload.Overwrite,
		ChecksumSha256: upload.ChecksumSHA256,
	}
}

// validateUpload checks an upload before any data is sent.
func validateUpload(upload Upload) error {
	if err := ValidatePath(upload.Path); err != nil {
		return err
	}
	if upload.Size < 0 || upload.Size > MaxFileSize {
		return fmt.Errorf("mgsdk: size of %s must be between 0 and %d, got %d", upload.Path, MaxFileSize, upload.Size)
	}
	if upload.ChecksumSHA256 != "" {
		if sum, err := hex.DecodeString(upload.ChecksumSHA256); err != nil || len(sum) != sha256.Size {
			return fmt.Errorf("mgsdk: checksum of %s is not a hex SHA-256: %q", upload.Path, upload.ChecksumSHA256)
		}
	}
	return nil
}

func uploadResult(resp *pb.UploadFileResponse) *UploadResult {
	return &UploadResult{Path: resp.GetPath(), Size: resp.GetTotalBytes(), ChecksumSHA256: resp.GetChecksumSha256()}
}

// errLocalRead marks a failure reading the upload's content, as opposed to the stream failing.
var errLocalRead = errors.New("read upload source")

// sendChunks sends reader in GRPCChunkSize pieces. Send serializes the message
// before returning, so one buffer serves every chunk.
func sendChunks(reader io.Reader, send func([]byte) error) error {
	buf := make([]byte, GRPCChunkSize)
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

// uploadError reports why an upload stopped. Send returns io.EOF when the
// gateway ended the stream; the real status then comes from CloseAndRecv.
func uploadError[T any](stream interface{ CloseAndRecv() (T, error) }, name string, err error) error {
	if errors.Is(err, io.EOF) {
		if _, recvErr := stream.CloseAndRecv(); recvErr != nil {
			err = recvErr
		}
	}
	return fmt.Errorf("upload %s: %w", name, err)
}
