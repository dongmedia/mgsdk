package mgsdk

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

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
