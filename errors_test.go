package mgsdk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestCode(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected codes.Code
	}{
		{name: "nil", err: nil, expected: codes.OK},
		{name: "gateway rest error", err: &APIError{StatusCode: 409, Code: "AlreadyExists"}, expected: codes.AlreadyExists},
		{name: "wrapped rest error", err: fmt.Errorf("upload: %w", &APIError{StatusCode: 404, Code: "NotFound"}), expected: codes.NotFound},
		{name: "unknown code falls back to http status", err: &APIError{StatusCode: 413, Code: "TooBig"}, expected: codes.ResourceExhausted},
		{name: "grpc status", err: status.Error(codes.DataLoss, "checksum mismatch"), expected: codes.DataLoss},
		{name: "wrapped grpc status", err: fmt.Errorf("download: %w", status.Error(codes.NotFound, "x")), expected: codes.NotFound},
		{name: "context canceled", err: fmt.Errorf("x: %w", context.Canceled), expected: codes.Canceled},
		{name: "context deadline", err: context.DeadlineExceeded, expected: codes.DeadlineExceeded},
		{name: "plain error", err: errors.New("boom"), expected: codes.Unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Code(tt.err); got != tt.expected {
				t.Errorf("Code(%v) = %v, want %v", tt.err, got, tt.expected)
			}
		})
	}
}

func TestIsNotFoundAndIsAlreadyExists(t *testing.T) {
	if !IsNotFound(status.Error(codes.NotFound, "x")) || !IsNotFound(&APIError{StatusCode: 404, Code: "NotFound"}) {
		t.Error("IsNotFound must match both gRPC and REST not-found errors")
	}
	if !IsAlreadyExists(status.Error(codes.AlreadyExists, "x")) || !IsAlreadyExists(&APIError{StatusCode: 409, Code: "AlreadyExists"}) {
		t.Error("IsAlreadyExists must match both gRPC and REST already-exists errors")
	}
	// 409 is also used for FailedPrecondition; only the code tells them apart.
	if IsAlreadyExists(&APIError{StatusCode: 409, Code: "FailedPrecondition"}) {
		t.Error("IsAlreadyExists matched FailedPrecondition")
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

	// Non-JSON error bodies get a code derived from the HTTP status.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer plain.Close()
	client, _ = New(WithRESTURL(plain.URL))
	err = client.Health(ctx)
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadGateway || apiErr.Message != "bad gateway" || apiErr.Code != "Unavailable" {
		t.Fatalf("unexpected error %v", err)
	}
	if Code(err) != codes.Unavailable {
		t.Fatalf("Code = %v, want Unavailable", Code(err))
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
