package mgsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
)

// fakeREST emulates the gateway's chunk upload API in memory.
type fakeREST struct {
	mu       sync.Mutex
	uploads  map[string]map[int][]byte
	totals   map[string]int
	stored   map[string][]byte
	auths    []string
	requests int
}

func newFakeREST(t *testing.T) (*fakeREST, *httptest.Server) {
	f := &fakeREST{uploads: map[string]map[int][]byte{}, totals: map[string]int{}, stored: map[string][]byte{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/upload/{kind}", f.chunk)
	mux.HandleFunc("GET /api/v1/upload/{id}", f.status)
	mux.HandleFunc("DELETE /api/v1/upload/{id}", f.abort)
	mux.HandleFunc("GET /media/list", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": 200, "code": "0000", "result": []map[string]any{
			{"file_id": "1", "file_name": "a.mp4", "file_type": r.URL.Query().Get("type"), "file_size": 10, "file_path": "video/a.mp4", "created_at": "2026-01-02T03:04:05Z"},
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, srv
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (f *fakeREST) chunk(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	f.auths = append(f.auths, r.Header.Get("Authorization"))

	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "InvalidArgument", "message": err.Error()})
		return
	}
	id := r.FormValue("uploadId")
	if id == "" {
		id = "from-token"
	}
	n, _ := strconv.Atoi(r.FormValue("chunkNumber"))
	total, _ := strconv.Atoi(r.FormValue("totalChunks"))
	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "InvalidArgument", "message": "missing file"})
		return
	}
	data, _ := io.ReadAll(file)

	if f.uploads[id] == nil {
		f.uploads[id] = map[int][]byte{}
	}
	f.uploads[id][n] = data
	f.totals[id] = total

	resp := ChunkResponse{UploadID: id, ChunkNumber: n, TotalChunks: total, ReceivedChunks: len(f.uploads[id])}
	if len(f.uploads[id]) < total {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	var whole []byte
	for i := 1; i <= total; i++ {
		whole = append(whole, f.uploads[id][i]...)
	}
	path := r.PathValue("kind") + "/" + r.FormValue("path")
	f.stored[path] = whole
	delete(f.uploads, id)
	resp.Completed = true
	resp.File = &StoredFile{Path: path, URL: "/media/" + path, Size: int64(len(whole)), ChecksumSHA256: sha256Hex(whole)}
	writeJSON(w, http.StatusCreated, resp)
}

func (f *fakeREST) status(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := r.PathValue("id")
	chunks, ok := f.uploads[id]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"status": 404, "code": "NotFound", "message": "upload not found"})
		return
	}
	session := UploadSession{UploadID: id, TotalChunks: f.totals[id]}
	for n := range chunks {
		session.ReceivedChunks = append(session.ReceivedChunks, n)
	}
	writeJSON(w, http.StatusOK, session)
}

func (f *fakeREST) abort(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.uploads[r.PathValue("id")]; !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"status": 404, "code": "NotFound", "message": "upload not found"})
		return
	}
	delete(f.uploads, r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

func TestUploadChunkedResumes(t *testing.T) {
	fake, srv := newFakeREST(t)
	client, err := New(WithRESTURL(srv.URL+"/"), WithAPIKey(testAPIKey), WithRESTChunkSize(1000))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	data := randomBytes(t, 3500) // 4 chunks

	// Chunk 2 is already on the gateway; UploadChunked must send only 1, 3 and 4.
	_, err = client.UploadChunk(ctx, Chunk{
		Kind: KindVideo, UploadID: "upload-0001", FileName: "a.mp4", Path: "u1/a.mp4",
		ChunkNumber: 2, TotalChunks: 4, Data: bytes.NewReader(data[1000:2000]),
	})
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.UploadChunked(ctx, ChunkedUpload{
		Kind: KindVideo, UploadID: "upload-0001", FileName: "a.mp4", Path: "u1/a.mp4",
		Reader: bytes.NewReader(data), Size: int64(len(data)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Completed || resp.File.Path != "video/u1/a.mp4" || resp.File.ChecksumSHA256 != sha256Hex(data) {
		t.Fatalf("unexpected response %+v", resp)
	}
	if !bytes.Equal(fake.stored["video/u1/a.mp4"], data) {
		t.Fatal("stored data mismatch")
	}
	if fake.requests != 4 {
		t.Fatalf("expected 4 chunk requests, got %d", fake.requests)
	}
	for _, auth := range fake.auths {
		if auth != "Bearer "+testAPIKey {
			t.Fatalf("unexpected Authorization %q", auth)
		}
	}
}

func TestUploadChunkedWithToken(t *testing.T) {
	fake, srv := newFakeREST(t)
	client, _ := New(WithRESTURL(srv.URL), WithAPIKey(testAPIKey))

	resp, err := client.UploadChunked(context.Background(), ChunkedUpload{
		Kind: KindImage, Token: "signed-token", Reader: bytes.NewReader([]byte("png")), Size: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Completed || fake.auths[0] != "Bearer signed-token" {
		t.Fatalf("token was not used: %+v %v", resp, fake.auths)
	}
}

func TestRESTErrors(t *testing.T) {
	_, srv := newFakeREST(t)
	client, _ := New(WithRESTURL(srv.URL), WithAPIKey(testAPIKey))
	ctx := context.Background()

	err := client.AbortUpload(ctx, "missing-0001", "")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound || apiErr.Code != "NotFound" || !IsNotFound(err) {
		t.Fatalf("expected 404 APIError, got %v", err)
	}

	// Non-JSON error bodies keep the status text.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer plain.Close()
	client, _ = New(WithRESTURL(plain.URL))
	if err := client.Health(ctx); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadGateway || apiErr.Message != "bad gateway" {
		t.Fatalf("unexpected error %v", err)
	}

	if _, err := client.UploadChunk(ctx, Chunk{Kind: KindVideo, UploadID: "short"}); err == nil {
		t.Fatal("expected invalid upload ID error")
	}
	if _, err := client.UploadChunk(ctx, Chunk{Kind: "doc", UploadID: "upload-0001"}); err == nil {
		t.Fatal("expected invalid kind error")
	}

	grpcOnly, _ := New(WithGRPCAddress("localhost:1"))
	defer grpcOnly.Close()
	if _, err := grpcOnly.ListMedia(ctx, MediaQuery{}); !errors.Is(err, ErrNoREST) {
		t.Fatalf("expected ErrNoREST, got %v", err)
	}
}

func TestListMediaAndURL(t *testing.T) {
	_, srv := newFakeREST(t)
	client, _ := New(WithRESTURL(srv.URL))

	items, err := client.ListMedia(context.Background(), MediaQuery{Type: "video"})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Type != "video" || items[0].CreatedAt.Year() != 2026 {
		t.Fatalf("unexpected items %+v", items)
	}

	got, err := client.MediaURL("trans/video/a b/master.m3u8")
	if err != nil || got != srv.URL+"/media/trans/video/a%20b/master.m3u8" {
		t.Fatalf("unexpected URL %q: %v", got, err)
	}
	if _, err := client.MediaURL("../secret"); err == nil {
		t.Fatal("expected invalid path error")
	}
}

func TestValidatePath(t *testing.T) {
	for _, p := range []string{"video/a.mp4", "img/x", "trans/video/1/seg_001.ts"} {
		if err := ValidatePath(p); err != nil {
			t.Errorf("ValidatePath(%q) = %v", p, err)
		}
	}
	for _, p := range []string{"", ".", "..", "/etc/passwd", "../a", "a/../../b", `a\b`} {
		if err := ValidatePath(p); err == nil {
			t.Errorf("ValidatePath(%q) = nil, want error", p)
		}
	}
}
