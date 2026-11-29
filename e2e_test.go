//go:build integration

package mgsdk_test

// End-to-end tests against a running mediagateway. Run with:
//
//	MGSDK_E2E_REST_URL=http://127.0.0.1:9852 \
//	MGSDK_E2E_GRPC_ADDRESS=127.0.0.1:50051 \
//	MGSDK_E2E_API_KEY=<GATEWAY_API_KEY> \
//	MGSDK_E2E_SIGNING_KEY=<UPLOAD_SIGNING_KEY> \
//	go test -tags=integration -run E2E ./...
//
// Files are written under sdk-e2e/<random>/ in each kind's directory; the
// gateway has no delete API, so remove them by hand if needed. Set
// MGSDK_E2E_CALLBACKS=1 when the gateway can reach this machine's loopback
// address, to also test upload webhooks.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dongmedia/mgsdk"
	"github.com/dongmedia/mgsdk/signature"
	"google.golang.org/grpc/codes"
)

type e2eEnv struct {
	client     *mgsdk.Client
	signingKey []byte
	prefix     string // unique per run
	restURL    string
	grpcAddr   string
}

func newE2E(t *testing.T) *e2eEnv {
	t.Helper()
	env := &e2eEnv{
		restURL:    os.Getenv("MGSDK_E2E_REST_URL"),
		grpcAddr:   os.Getenv("MGSDK_E2E_GRPC_ADDRESS"),
		signingKey: []byte(os.Getenv("MGSDK_E2E_SIGNING_KEY")),
	}
	if env.restURL == "" || env.grpcAddr == "" {
		t.Skip("MGSDK_E2E_REST_URL and MGSDK_E2E_GRPC_ADDRESS are not set")
	}
	client, err := mgsdk.New(
		mgsdk.WithRESTURL(env.restURL),
		mgsdk.WithGRPCAddress(env.grpcAddr),
		mgsdk.WithAPIKey(os.Getenv("MGSDK_E2E_API_KEY")),
		mgsdk.WithRESTChunkSize(64*1024),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	env.client = client
	env.prefix = "sdk-e2e/" + randomID(t)
	return env
}

func randomID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func randomData(t *testing.T, n int) []byte {
	t.Helper()
	data := make([]byte, n)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

func hexSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func expectCode(t *testing.T, what string, err error, expected codes.Code) {
	t.Helper()
	if got := mgsdk.Code(err); got != expected {
		t.Fatalf("%s: code %v (%v), want %v", what, got, err, expected)
	}
}

func TestE2EGRPC(t *testing.T) {
	env := newE2E(t)
	ctx := context.Background()
	data := randomData(t, 2*mgsdk.GRPCChunkSize+123)
	remote := "video/" + env.prefix + "/grpc.mp4"

	res, err := env.client.UploadFile(ctx, mgsdk.Upload{Path: remote, Reader: bytes.NewReader(data), Size: int64(len(data)), ChecksumSHA256: hexSHA256(data)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Size != int64(len(data)) || res.ChecksumSHA256 != hexSHA256(data) {
		t.Fatalf("unexpected result %+v", res)
	}

	var got bytes.Buffer
	info, err := env.client.Download(ctx, remote, &got)
	if err != nil || !bytes.Equal(got.Bytes(), data) || info.Size != int64(len(data)) {
		t.Fatalf("download mismatch: %v", err)
	}

	reader, _, err := env.client.OpenDownload(ctx, remote, int64(len(data))-10)
	if err != nil {
		t.Fatal(err)
	}
	tail, err := io.ReadAll(reader)
	reader.Close()
	if err != nil || !bytes.Equal(tail, data[len(data)-10:]) {
		t.Fatalf("offset download mismatch: %v", err)
	}

	_, err = env.client.UploadFile(ctx, mgsdk.Upload{Path: remote, Reader: bytes.NewReader(data)})
	if !mgsdk.IsAlreadyExists(err) {
		t.Fatalf("re-upload without overwrite: expected AlreadyExists, got %v", err)
	}

	bad := "video/" + env.prefix + "/bad-checksum.mp4"
	_, err = env.client.UploadFile(ctx, mgsdk.Upload{Path: bad, Reader: bytes.NewReader(data), ChecksumSHA256: hexSHA256(nil)})
	expectCode(t, "wrong checksum", err, codes.DataLoss)
	_, err = env.client.Download(ctx, bad, io.Discard)
	expectCode(t, "download after rejected upload", err, codes.NotFound)

	results, err := env.client.UploadMultipleFiles(ctx, []mgsdk.Upload{
		{Path: "trans/" + env.prefix + "/master.m3u8", Reader: strings.NewReader("#EXTM3U\n")},
		{Path: "trans/" + env.prefix + "/seg_001.ts", Reader: bytes.NewReader(data[:1000]), ChecksumSHA256: hexSHA256(data[:1000])},
	})
	if err != nil || len(results) != 2 || results[1].Size != 1000 {
		t.Fatalf("batch upload: %+v %v", results, err)
	}

	wrongKey, _ := mgsdk.New(mgsdk.WithGRPCAddress(env.grpcAddr), mgsdk.WithAPIKey("wrong"))
	defer wrongKey.Close()
	_, err = wrongKey.Download(ctx, remote, io.Discard)
	expectCode(t, "wrong api key", err, codes.Unauthenticated)
}

func TestE2EChunkedUpload(t *testing.T) {
	env := newE2E(t)
	ctx := context.Background()
	data := randomData(t, 200*1024) // 4 chunks of 64 KiB
	uploadID := "e2e-" + randomID(t)
	path := env.prefix + "/chunked.mp4"

	// Chunk 2 first: chunks may arrive in any order.
	_, err := env.client.UploadChunk(ctx, mgsdk.Chunk{
		Kind: mgsdk.KindVideo, UploadID: uploadID, FileName: "chunked.mp4", Path: path,
		ChunkNumber: 2, TotalChunks: 4, Data: bytes.NewReader(data[64*1024 : 128*1024]),
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := env.client.UploadStatus(ctx, uploadID, "")
	if err != nil || len(session.ReceivedChunks) != 1 || session.ReceivedChunks[0] != 2 || session.Path != "video/"+path {
		t.Fatalf("status: %+v %v", session, err)
	}

	resp, err := env.client.UploadChunked(ctx, mgsdk.ChunkedUpload{
		Kind: mgsdk.KindVideo, UploadID: uploadID, FileName: "chunked.mp4", Path: path,
		Reader: bytes.NewReader(data), Size: int64(len(data)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Completed || resp.File.Path != "video/"+path || resp.File.ChecksumSHA256 != hexSHA256(data) {
		t.Fatalf("unexpected response %+v", resp)
	}
	_, err = env.client.UploadStatus(ctx, uploadID, "")
	expectCode(t, "status after completion", err, codes.NotFound)

	// The stored file is the same over gRPC.
	var got bytes.Buffer
	if _, err := env.client.Download(ctx, resp.File.Path, &got); err != nil || !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("gRPC download of REST upload: %v", err)
	}

	// The gateway, not the client, checks extensions.
	_, err = env.client.UploadChunk(ctx, mgsdk.Chunk{
		Kind: mgsdk.KindVideo, UploadID: "e2e-" + randomID(t), FileName: "notes.txt",
		ChunkNumber: 1, TotalChunks: 1, Data: strings.NewReader("x"),
	})
	expectCode(t, "bad extension", err, codes.InvalidArgument)

	// An image is checked by content, and may have no extension.
	png := append([]byte("\x89PNG\r\n\x1a\n"), randomData(t, 100)...)
	img, err := env.client.UploadChunked(ctx, mgsdk.ChunkedUpload{
		Kind: mgsdk.KindImage, UploadID: "e2e-" + randomID(t), FileName: "avatar", Path: env.prefix + "/avatar",
		Reader: bytes.NewReader(png), Size: int64(len(png)),
	})
	if err != nil || img.File.Path != "img/"+env.prefix+"/avatar" {
		t.Fatalf("image upload: %+v %v", img, err)
	}

	abortID := "e2e-" + randomID(t)
	_, err = env.client.UploadChunk(ctx, mgsdk.Chunk{
		Kind: mgsdk.KindAudio, UploadID: abortID, FileName: "a.mp3", ChunkNumber: 1, TotalChunks: 2, Data: strings.NewReader("x"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.client.AbortUpload(ctx, abortID, ""); err != nil {
		t.Fatal(err)
	}
	_, err = env.client.UploadStatus(ctx, abortID, "")
	expectCode(t, "status after abort", err, codes.NotFound)

	noKey, _ := mgsdk.New(mgsdk.WithRESTURL(env.restURL))
	_, err = noKey.UploadStatus(ctx, abortID, "")
	expectCode(t, "missing credential", err, codes.Unauthenticated)
}

func TestE2ETokenUpload(t *testing.T) {
	env := newE2E(t)
	if len(env.signingKey) == 0 {
		t.Skip("MGSDK_E2E_SIGNING_KEY is not set")
	}
	ctx := context.Background()
	data := randomData(t, 150*1024) // 3 chunks
	uploadID := "e2e-" + randomID(t)

	token, err := signature.SignToken(env.signingKey, signature.UploadClaims{
		UploadID: uploadID, Kind: "video", Path: env.prefix + "/token.mp4",
		MaxSize: int64(len(data)), ExpiresAt: time.Now().Add(10 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// A browser-like client: no API key, only the token.
	browser, _ := mgsdk.New(mgsdk.WithRESTURL(env.restURL), mgsdk.WithRESTChunkSize(64*1024))
	if _, err := browser.UploadChunk(ctx, mgsdk.Chunk{Kind: mgsdk.KindVideo, Token: token, ChunkNumber: 1, TotalChunks: 3, Data: bytes.NewReader(data[:64*1024])}); err != nil {
		t.Fatal(err)
	}
	session, err := browser.UploadStatus(ctx, uploadID, token)
	if err != nil || len(session.ReceivedChunks) != 1 {
		t.Fatalf("token status: %+v %v", session, err)
	}

	// Resumes using the token's upload ID.
	resp, err := browser.UploadChunked(ctx, mgsdk.ChunkedUpload{Kind: mgsdk.KindVideo, Token: token, Reader: bytes.NewReader(data), Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Completed || resp.UploadID != uploadID || resp.File.Path != "video/"+env.prefix+"/token.mp4" {
		t.Fatalf("unexpected response %+v", resp)
	}

	_, err = browser.UploadChunk(ctx, mgsdk.Chunk{Kind: mgsdk.KindAudio, Token: token, ChunkNumber: 1, TotalChunks: 1, Data: strings.NewReader("x")})
	expectCode(t, "token for another kind", err, codes.PermissionDenied)
}

func TestE2EWebhook(t *testing.T) {
	env := newE2E(t)
	if len(env.signingKey) == 0 || os.Getenv("MGSDK_E2E_CALLBACKS") != "1" {
		t.Skip("MGSDK_E2E_SIGNING_KEY and MGSDK_E2E_CALLBACKS=1 are required")
	}
	ctx := context.Background()

	events := make(chan *mgsdk.WebhookEvent, 1)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		event, err := mgsdk.ParseWebhook(r, env.signingKey, time.Minute)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		events <- event
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"recordId":42}`))
	}))
	defer hook.Close()

	data := randomData(t, 1000)
	uploadID := "e2e-" + randomID(t)
	resp, err := env.client.UploadChunked(ctx, mgsdk.ChunkedUpload{
		Kind: mgsdk.KindVideo, UploadID: uploadID, FileName: "hook.mp4", Path: env.prefix + "/hook.mp4",
		CallbackURL: hook.URL, Reader: bytes.NewReader(data), Size: int64(len(data)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Callback == nil || !resp.Callback.Delivered || string(resp.Callback.Response) != `{"recordId":42}` {
		t.Fatalf("unexpected callback result %+v", resp.Callback)
	}
	event := <-events
	if event.Event != mgsdk.WebhookUploadCompleted || event.UploadID != uploadID || event.ChecksumSHA256 != hexSHA256(data) {
		t.Fatalf("unexpected event %+v", event)
	}
}

func TestE2EMedia(t *testing.T) {
	env := newE2E(t)
	ctx := context.Background()
	data := randomData(t, 5000)
	remote := "trans/" + env.prefix + "/media/playlist.m3u8"
	if _, err := env.client.UploadFile(ctx, mgsdk.Upload{Path: remote, Reader: bytes.NewReader(data)}); err != nil {
		t.Fatal(err)
	}

	info, err := env.client.StatMedia(ctx, remote)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != int64(len(data)) || info.ContentType != "application/vnd.apple.mpegurl" || info.CacheControl != "no-cache" || info.ModifiedAt.IsZero() {
		t.Fatalf("unexpected info %+v", info)
	}

	for _, offset := range []int64{0, 1234, int64(len(data))} {
		body, info, err := env.client.OpenMedia(ctx, remote, offset)
		if err != nil {
			t.Fatalf("offset %d: %v", offset, err)
		}
		got, err := io.ReadAll(body)
		body.Close()
		if err != nil || !bytes.Equal(got, data[offset:]) || info.Size != int64(len(data)) {
			t.Fatalf("offset %d: read %d bytes, info %+v, err %v", offset, len(got), info, err)
		}
	}

	_, _, err = env.client.OpenMedia(ctx, remote, int64(len(data))+1)
	expectCode(t, "offset past end", err, codes.OutOfRange)
	_, err = env.client.StatMedia(ctx, "trans/"+env.prefix+"/missing.ts")
	expectCode(t, "missing media", err, codes.NotFound)

	playURL, err := env.client.MediaURL(remote)
	if err != nil || !strings.HasPrefix(playURL, env.restURL+"/media/trans/") {
		t.Fatalf("MediaURL = %q, %v", playURL, err)
	}

	// Whole-file HTTP downloads.
	var buf bytes.Buffer
	if _, err := env.client.DownloadMedia(ctx, remote, &buf); err != nil || !bytes.Equal(buf.Bytes(), data) {
		t.Fatalf("DownloadMedia: %d bytes, %v", buf.Len(), err)
	}
	local := filepath.Join(t.TempDir(), "playlist.m3u8")
	if _, err := env.client.DownloadMediaToFile(ctx, remote, local); err != nil {
		t.Fatal(err)
	}
	if saved, err := os.ReadFile(local); err != nil || !bytes.Equal(saved, data) {
		t.Fatalf("DownloadMediaToFile saved %d bytes, %v", len(saved), err)
	}

	// The download link makes browsers save the file under the chosen name.
	downloadURL, err := env.client.DownloadURL(remote, "내 재생목록.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(downloadURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	disposition, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if resp.StatusCode != http.StatusOK || err != nil || disposition != "attachment" || params["filename"] != "내 재생목록.m3u8" {
		t.Fatalf("download link: %d, Content-Disposition %q", resp.StatusCode, resp.Header.Get("Content-Disposition"))
	}

	if err := env.client.Health(ctx); err != nil {
		t.Fatal(err)
	}
}
