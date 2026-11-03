package mgsdk

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	pb "github.com/dongmedia/mgsdk/gatewaypb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const testAPIKey = "test-key"

// fakeGateway is an in-memory GatewayService.
type fakeGateway struct {
	pb.UnimplementedGatewayServiceServer

	mu    sync.Mutex
	files map[string][]byte

	truncateDownload bool // send one byte less than announced
	wrongChecksum    bool // report a checksum that does not match
}

func (g *fakeGateway) DownloadFile(req *pb.DownloadFileRequest, stream grpc.ServerStreamingServer[pb.DownloadFileResponse]) error {
	g.mu.Lock()
	data, ok := g.files[req.GetPath()]
	g.mu.Unlock()
	if !ok {
		return status.Error(codes.NotFound, "file not found")
	}
	if req.GetOffset() < 0 || req.GetOffset() > int64(len(data)) {
		return status.Error(codes.OutOfRange, "offset out of range")
	}

	err := stream.Send(&pb.DownloadFileResponse{Payload: &pb.DownloadFileResponse_Info{Info: &pb.FileInfo{
		Path: req.GetPath(), Size: int64(len(data)), ModifiedUnix: time.Now().Unix(),
	}}})
	if err != nil {
		return err
	}

	rest := data[req.GetOffset():]
	if g.truncateDownload && len(rest) > 0 {
		rest = rest[:len(rest)-1]
	}
	for len(rest) > 0 {
		n := min(len(rest), 64*1024)
		if err := stream.Send(&pb.DownloadFileResponse{Payload: &pb.DownloadFileResponse_Chunk{Chunk: rest[:n]}}); err != nil {
			return err
		}
		rest = rest[n:]
	}
	return nil
}

func (g *fakeGateway) UploadFile(stream grpc.ClientStreamingServer[pb.UploadFileRequest, pb.UploadFileResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	meta := first.GetMetadata()
	if meta == nil {
		return status.Error(codes.InvalidArgument, "first message must be metadata")
	}

	var buf bytes.Buffer
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		buf.Write(msg.GetChunk())
	}

	resp, err := g.store(meta, buf.Bytes())
	if err != nil {
		return err
	}
	return stream.SendAndClose(resp)
}

func (g *fakeGateway) UploadMultipleFiles(stream grpc.ClientStreamingServer[pb.UploadMultipleFilesRequest, pb.UploadMultipleFilesResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	files := first.GetMetadata().GetFiles()
	data := make([]bytes.Buffer, len(files))
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		chunk := msg.GetChunk()
		if int(chunk.GetFileIndex()) >= len(files) {
			return status.Error(codes.InvalidArgument, "bad file index")
		}
		data[chunk.GetFileIndex()].Write(chunk.GetData())
	}

	resp := &pb.UploadMultipleFilesResponse{}
	for i, meta := range files {
		stored, err := g.store(meta, data[i].Bytes())
		if err != nil {
			return err
		}
		resp.UploadedFiles = append(resp.UploadedFiles, stored)
	}
	return stream.SendAndClose(resp)
}

func (g *fakeGateway) store(meta *pb.FileMetadata, data []byte) (*pb.UploadFileResponse, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, exists := g.files[meta.GetPath()]; exists && !meta.GetOverwrite() {
		return nil, status.Error(codes.AlreadyExists, "file already exists")
	}
	if meta.GetExpectedSize() > 0 && meta.GetExpectedSize() != int64(len(data)) {
		return nil, status.Error(codes.DataLoss, "size mismatch")
	}
	if meta.GetChecksumSha256() != "" && !strings.EqualFold(meta.GetChecksumSha256(), sha256Hex(data)) {
		return nil, status.Error(codes.DataLoss, "checksum mismatch")
	}
	g.files[meta.GetPath()] = data

	checksum := sha256Hex(data)
	if g.wrongChecksum {
		checksum = sha256Hex(nil)
	}
	return &pb.UploadFileResponse{Path: meta.GetPath(), TotalBytes: int64(len(data)), ChecksumSha256: checksum}, nil
}

func authInterceptor(ctx context.Context) error {
	md, _ := metadata.FromIncomingContext(ctx)
	for _, value := range md.Get("authorization") {
		if value == "Bearer "+testAPIKey {
			return nil
		}
	}
	return status.Error(codes.Unauthenticated, "invalid api key")
}

func newGRPCTestClient(t *testing.T, apiKey string) (*Client, *fakeGateway) {
	t.Helper()
	gw := &fakeGateway{files: map[string][]byte{}}
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer(grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := authInterceptor(ss.Context()); err != nil {
			return err
		}
		return handler(srv, ss)
	}))
	pb.RegisterGatewayServiceServer(srv, gw)
	go srv.Serve(lis)

	client, err := New(
		WithGRPCAddress("passthrough:///bufnet"),
		WithAPIKey(apiKey),
		WithGRPCDialOptions(grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() })),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		client.Close()
		srv.Stop()
	})
	return client, gw
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	data := make([]byte, n)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestUploadAndDownload(t *testing.T) {
	client, _ := newGRPCTestClient(t, testAPIKey)
	ctx := context.Background()
	data := randomBytes(t, 3*GRPCChunkSize+123)

	res, err := client.UploadFile(ctx, Upload{Path: "video/u1/a.mp4", Reader: bytes.NewReader(data), Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if res.Size != int64(len(data)) || res.ChecksumSHA256 != sha256Hex(data) {
		t.Fatalf("unexpected result %+v", res)
	}

	var buf bytes.Buffer
	info, err := client.Download(ctx, "video/u1/a.mp4", &buf)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != int64(len(data)) || !bytes.Equal(buf.Bytes(), data) {
		t.Fatal("downloaded data mismatch")
	}

	reader, _, err := client.OpenDownload(ctx, "video/u1/a.mp4", 1000)
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := io.ReadAll(reader)
	reader.Close()
	if err != nil || !bytes.Equal(resumed, data[1000:]) {
		t.Fatalf("resumed download mismatch: %v", err)
	}

	local := filepath.Join(t.TempDir(), "out", "a.mp4")
	if _, err := client.DownloadToFile(ctx, "video/u1/a.mp4", local); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(local); !bytes.Equal(got, data) {
		t.Fatal("downloaded file mismatch")
	}

	_, err = client.UploadFile(ctx, Upload{Path: "video/u1/a.mp4", Reader: bytes.NewReader(data)})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("expected AlreadyExists, got %v", err)
	}
}

func TestUploadLocalFile(t *testing.T) {
	client, gw := newGRPCTestClient(t, testAPIKey)
	data := randomBytes(t, 1000)
	local := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(local, data, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := client.UploadLocalFile(context.Background(), local, "img/a.png", false); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gw.files["img/a.png"], data) {
		t.Fatal("stored data mismatch")
	}
}

func TestUploadMultipleFiles(t *testing.T) {
	client, gw := newGRPCTestClient(t, testAPIKey)
	files := map[string][]byte{
		"trans/video/v1/master.m3u8": []byte("#EXTM3U"),
		"trans/video/v1/seg_001.ts":  randomBytes(t, 2*GRPCChunkSize+1),
	}
	var uploads []Upload
	for p, data := range files {
		uploads = append(uploads, Upload{Path: p, Reader: bytes.NewReader(data), Size: int64(len(data))})
	}

	results, err := client.UploadMultipleFiles(context.Background(), uploads)
	if err != nil {
		t.Fatal(err)
	}
	for i, res := range results {
		if res.Path != uploads[i].Path {
			t.Fatalf("result %d is %s, want %s", i, res.Path, uploads[i].Path)
		}
	}
	for p, data := range files {
		if !bytes.Equal(gw.files[p], data) {
			t.Fatalf("%s not stored correctly", p)
		}
	}

	if _, err := client.UploadMultipleFiles(context.Background(), nil); err == nil {
		t.Fatal("expected error for empty batch")
	}
}

func TestGRPCErrors(t *testing.T) {
	ctx := context.Background()

	client, gw := newGRPCTestClient(t, "wrong-key")
	if _, err := client.Download(ctx, "video/a.mp4", io.Discard); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated, got %v", err)
	}

	client, gw = newGRPCTestClient(t, testAPIKey)
	if _, err := client.Download(ctx, "video/missing.mp4", io.Discard); status.Code(err) != codes.NotFound {
		t.Fatalf("expected NotFound, got %v", err)
	}
	if _, err := client.Download(ctx, "../etc/passwd", io.Discard); err == nil {
		t.Fatal("expected invalid path error")
	}

	gw.files["video/a.mp4"] = randomBytes(t, 1000)
	gw.truncateDownload = true
	if _, err := client.Download(ctx, "video/a.mp4", io.Discard); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("expected short download error, got %v", err)
	}

	gw.wrongChecksum = true
	if _, err := client.UploadFile(ctx, Upload{Path: "video/b.mp4", Reader: strings.NewReader("data")}); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("expected checksum error, got %v", err)
	}
}

func TestLocalReadErrorDoesNotStore(t *testing.T) {
	client, gw := newGRPCTestClient(t, testAPIKey)
	reader := io.MultiReader(bytes.NewReader(randomBytes(t, GRPCChunkSize+10)), errReader{})

	if _, err := client.UploadFile(context.Background(), Upload{Path: "video/c.mp4", Reader: reader}); !errors.Is(err, errLocalRead) {
		t.Fatalf("expected local read error, got %v", err)
	}
	time.Sleep(50 * time.Millisecond) // let the server notice the cancellation
	gw.mu.Lock()
	defer gw.mu.Unlock()
	if _, stored := gw.files["video/c.mp4"]; stored {
		t.Fatal("partial upload was stored")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("disk failure") }

func TestUploadFileChecksum(t *testing.T) {
	ctx := context.Background()
	client, gw := newGRPCTestClient(t, testAPIKey)
	data := randomBytes(t, 3*GRPCChunkSize/2)

	tests := []struct {
		name         string
		checksum     string
		expectedCode codes.Code
		expectStored bool
	}{
		{name: "matching checksum", checksum: sha256Hex(data), expectedCode: codes.OK, expectStored: true},
		{name: "uppercase checksum", checksum: strings.ToUpper(sha256Hex(data)), expectedCode: codes.OK, expectStored: true},
		{name: "mismatched checksum is not stored", checksum: sha256Hex([]byte("other")), expectedCode: codes.DataLoss},
		{name: "malformed checksum fails before sending", checksum: "abc", expectedCode: codes.Unknown},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			remote := fmt.Sprintf("video/checksum-%d.mp4", i)
			_, err := client.UploadFile(ctx, Upload{Path: remote, Reader: bytes.NewReader(data), ChecksumSHA256: tt.checksum})
			if Code(err) != tt.expectedCode {
				t.Fatalf("UploadFile: code %v (%v), want %v", Code(err), err, tt.expectedCode)
			}
			gw.mu.Lock()
			_, stored := gw.files[remote]
			gw.mu.Unlock()
			if stored != tt.expectStored {
				t.Fatalf("stored = %v, want %v", stored, tt.expectStored)
			}
		})
	}

	if _, err := client.UploadFile(ctx, Upload{Path: "video/huge.mp4", Reader: bytes.NewReader(nil), Size: MaxFileSize + 1}); err == nil || Code(err) != codes.Unknown {
		t.Fatalf("oversized upload: expected a local error, got %v", err)
	}

	// The batch path sends the checksum too.
	_, err := client.UploadMultipleFiles(ctx, []Upload{{Path: "video/batch.mp4", Reader: bytes.NewReader(data), ChecksumSHA256: sha256Hex(nil)}})
	if Code(err) != codes.DataLoss {
		t.Fatalf("UploadMultipleFiles: expected DataLoss, got %v", err)
	}
}

func TestNewRequiresEndpoint(t *testing.T) {
	if _, err := New(); err == nil {
		t.Fatal("expected error without endpoints")
	}
	if _, err := New(WithRESTURL("http://x"), WithRESTChunkSize(MaxRESTChunkSize+1)); err == nil {
		t.Fatal("expected error for oversized chunk")
	}
	client, err := New(WithRESTURL("http://x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Download(context.Background(), "a", io.Discard); !errors.Is(err, ErrNoGRPC) {
		t.Fatalf("expected ErrNoGRPC, got %v", err)
	}
}
