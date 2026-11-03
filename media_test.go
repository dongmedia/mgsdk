package mgsdk

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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
