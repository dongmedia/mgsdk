package mgsdk

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
)

var mediaModified = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// fakeMedia serves files like the gateway's GET/HEAD /media/{path...}: through
// http.ServeContent, with the gateway's JSON error body for missing files.
type fakeMedia struct {
	files        map[string][]byte
	ignoreRanges bool // answer every request with 200, as a range-unaware proxy would
	headers      http.Header
}

func newFakeMedia(t *testing.T, files map[string][]byte) (*fakeMedia, *Client) {
	t.Helper()
	f := &fakeMedia{files: files}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /media/{path...}", f.serve)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	client, err := New(WithRESTURL(srv.URL), WithAPIKey(testAPIKey))
	if err != nil {
		t.Fatal(err)
	}
	return f, client
}

func (f *fakeMedia) serve(w http.ResponseWriter, r *http.Request) {
	f.headers = r.Header.Clone()
	data, ok := f.files[r.PathValue("path")]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"status": 404, "code": "NotFound", "message": "file not found"})
		return
	}
	if f.ignoreRanges {
		r.Header.Del("Range")
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "", mediaModified, bytes.NewReader(data))
}

func TestMediaURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	client, _ := New(WithRESTURL(srv.URL))

	got, err := client.MediaURL("trans/video/a b/master.m3u8")
	if err != nil || got != srv.URL+"/media/trans/video/a%20b/master.m3u8" {
		t.Fatalf("unexpected URL %q: %v", got, err)
	}
	if _, err := client.MediaURL("../secret"); err == nil {
		t.Fatal("expected invalid path error")
	}
}

func TestClient_StatMedia(t *testing.T) {
	data := []byte("#EXTM3U\n#EXT-X-VERSION:3\n")
	fake, client := newFakeMedia(t, map[string][]byte{"trans/video/1/master.m3u8": data})
	ctx := context.Background()

	info, err := client.StatMedia(ctx, "trans/video/1/master.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	expected := MediaInfo{
		Path: "trans/video/1/master.m3u8", Size: int64(len(data)), ContentType: "application/vnd.apple.mpegurl",
		ModifiedAt: mediaModified, CacheControl: "no-cache",
	}
	if *info != expected {
		t.Fatalf("StatMedia = %+v, want %+v", *info, expected)
	}
	if auth := fake.headers.Get("Authorization"); auth != "" {
		t.Fatalf("media requests must not send credentials, sent %q", auth)
	}

	if _, err := client.StatMedia(ctx, "missing.mp4"); !IsNotFound(err) {
		t.Fatalf("expected NotFound, got %v", err)
	}
}

func TestClient_OpenMedia(t *testing.T) {
	data := []byte("0123456789abcdef")
	const name = "video/u1/a.mp4"

	tests := []struct {
		name         string
		offset       int64
		ignoreRanges bool
		expected     string
	}{
		{name: "whole file", offset: 0, expected: string(data)},
		{name: "resume from offset", offset: 10, expected: "abcdef"},
		{name: "offset at end", offset: int64(len(data)), expected: ""},
		{name: "server ignores range", offset: 4, ignoreRanges: true, expected: "456789abcdef"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake, client := newFakeMedia(t, map[string][]byte{name: data})
			fake.ignoreRanges = tt.ignoreRanges

			reader, info, err := client.OpenMedia(context.Background(), name, tt.offset)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			got, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.expected {
				t.Errorf("read %q, want %q", got, tt.expected)
			}
			if info.Size != int64(len(data)) || !info.ModifiedAt.Equal(mediaModified) || info.ContentType != "application/vnd.apple.mpegurl" {
				t.Errorf("unexpected info %+v", info)
			}
			if fake.headers.Get("Authorization") != "" || fake.headers.Get("Accept-Encoding") != "identity" {
				t.Errorf("unexpected request headers %v", fake.headers)
			}
		})
	}
}

func TestClient_OpenMediaErrors(t *testing.T) {
	data := []byte("0123456789")
	_, client := newFakeMedia(t, map[string][]byte{"a.mp4": data})
	ctx := context.Background()

	if _, _, err := client.OpenMedia(ctx, "a.mp4", 11); Code(err) != codes.OutOfRange {
		t.Errorf("offset past the end: expected OutOfRange, got %v", err)
	}
	if _, _, err := client.OpenMedia(ctx, "missing.mp4", 0); !IsNotFound(err) {
		t.Errorf("missing file: expected NotFound, got %v", err)
	}
	if _, _, err := client.OpenMedia(ctx, "a.mp4", -1); err == nil {
		t.Error("negative offset: expected error")
	}
	if _, _, err := client.OpenMedia(ctx, "../a.mp4", 0); err == nil {
		t.Error("invalid path: expected error")
	}

	// A response cut short must not read as a complete file.
	short := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		w.Write([]byte("01234"))
	}))
	defer short.Close()
	client, _ = New(WithRESTURL(short.URL))
	reader, _, err := client.OpenMedia(ctx, "a.mp4", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := io.ReadAll(reader); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("truncated body: expected ErrUnexpectedEOF, got %v", err)
	}
}

func TestParseContentRange(t *testing.T) {
	tests := []struct {
		name          string
		input         string
		expectedStart int64
		expectedSize  int64
		expectedErr   bool
	}{
		{name: "range", input: "bytes 10-15/16", expectedStart: 10, expectedSize: 16},
		{name: "unsatisfied", input: "bytes */16", expectedStart: -1, expectedSize: 16},
		{name: "missing unit", input: "10-15/16", expectedErr: true},
		{name: "missing size", input: "bytes 10-15", expectedErr: true},
		{name: "unknown size", input: "bytes 10-15/*", expectedErr: true},
		{name: "bad start", input: "bytes x-15/16", expectedErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, size, err := parseContentRange(tt.input)
			if tt.expectedErr {
				if err == nil {
					t.Fatalf("parseContentRange(%q): expected error", tt.input)
				}
				return
			}
			if err != nil || start != tt.expectedStart || size != tt.expectedSize {
				t.Fatalf("parseContentRange(%q) = %d, %d, %v", tt.input, start, size, err)
			}
		})
	}
}

func TestClient_DownloadURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	client, _ := New(WithRESTURL(srv.URL))

	tests := []struct {
		name         string
		givePath     string
		giveFilename string
		want         string
		wantErr      bool
	}{
		{name: "stored name", givePath: "video/u1/clip.mp4", want: srv.URL + "/media/video/u1/clip.mp4?download"},
		{name: "chosen name", givePath: "video/u1/My_Lecture.mp4", giveFilename: "My Lecture & notes.mp4",
			want: srv.URL + "/media/video/u1/My_Lecture.mp4?download&filename=My+Lecture+%26+notes.mp4"},
		{name: "non-ASCII name", givePath: "video/u1/a b.mp4", giveFilename: "강의.mp4",
			want: srv.URL + "/media/video/u1/a%20b.mp4?download&filename=%EA%B0%95%EC%9D%98.mp4"},
		{name: "invalid path", givePath: "../secret", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := client.DownloadURL(tt.givePath, tt.giveFilename)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("DownloadURL() = %q, %v, want %q (error %v)", got, err, tt.want, tt.wantErr)
			}
		})
	}

	if _, err := (&Client{}).DownloadURL("video/a.mp4", ""); !errors.Is(err, ErrNoREST) {
		t.Errorf("DownloadURL() without REST URL error = %v, want ErrNoREST", err)
	}
}

func TestClient_DownloadMedia(t *testing.T) {
	data := []byte("#EXTM3U\n#EXT-X-VERSION:3\n")
	_, client := newFakeMedia(t, map[string][]byte{"trans/video/v1/master.m3u8": data})

	var buf bytes.Buffer
	info, err := client.DownloadMedia(t.Context(), "trans/video/v1/master.m3u8", &buf)
	if err != nil {
		t.Fatalf("DownloadMedia() error = %v", err)
	}
	if !bytes.Equal(buf.Bytes(), data) || info.Size != int64(len(data)) {
		t.Errorf("DownloadMedia() = %q, size %d, want %q", buf.Bytes(), info.Size, data)
	}

	if _, err := client.DownloadMedia(t.Context(), "missing.m3u8", &buf); !IsNotFound(err) {
		t.Errorf("DownloadMedia(missing) error = %v, want NotFound", err)
	}
}

func TestClient_DownloadMediaToFile(t *testing.T) {
	data := []byte("0123456789")
	_, client := newFakeMedia(t, map[string][]byte{"video/u1/clip.mp4": data})
	dir := t.TempDir()

	local := filepath.Join(dir, "nested", "clip.mp4")
	info, err := client.DownloadMediaToFile(t.Context(), "video/u1/clip.mp4", local)
	if err != nil {
		t.Fatalf("DownloadMediaToFile() error = %v", err)
	}
	got, err := os.ReadFile(local)
	if err != nil || !bytes.Equal(got, data) || info.Size != int64(len(data)) {
		t.Errorf("saved %q (%v), size %d, want %q", got, err, info.Size, data)
	}

	// A failed download leaves nothing behind.
	missing := filepath.Join(dir, "missing.mp4")
	if _, err := client.DownloadMediaToFile(t.Context(), "video/u1/missing.mp4", missing); !IsNotFound(err) {
		t.Errorf("DownloadMediaToFile(missing) error = %v, want NotFound", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "nested" {
			t.Errorf("left %s behind after a failed download", e.Name())
		}
	}
}
