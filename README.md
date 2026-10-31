# mgsdk

[![Go Reference](https://pkg.go.dev/badge/github.com/donghquinn/mgsdk.svg)](https://pkg.go.dev/github.com/donghquinn/mgsdk)

Go client for **mediagateway**, a media file gateway that stores videos, images
and audio and serves them over HTTP (HLS, DASH, mp4).

| Package | Purpose |
|---|---|
| [`mgsdk`](https://pkg.go.dev/github.com/donghquinn/mgsdk) | gRPC and REST client |
| [`mgsdk/signature`](https://pkg.go.dev/github.com/donghquinn/mgsdk/signature) | Upload token signing, webhook verification |
| [`mgsdk/gatewaypb`](https://pkg.go.dev/github.com/donghquinn/mgsdk/gatewaypb) | Generated protobuf code shared by the server and the client |

```sh
go get github.com/donghquinn/mgsdk
```

Requires Go 1.26 or later.

## Usage

```go
client, err := mgsdk.New(
	mgsdk.WithGRPCAddress("media.example.com:443"), mgsdk.WithTLS(true),
	mgsdk.WithRESTURL("https://media.example.com"),
	mgsdk.WithAPIKey(os.Getenv("GATEWAY_API_KEY")),
)
if err != nil {
	return err
}
defer client.Close()
```

### gRPC: server-to-server transfers

Files are streamed in 1 MiB chunks. The gateway stores an upload only once the
whole stream has arrived, and the client checks the SHA-256 it reports.

```go
res, err := client.UploadLocalFile(ctx, "/tmp/out.mp4", "video/user1/out.mp4", true)
info, err := client.DownloadToFile(ctx, "video/user1/clip.mp4", "/work/clip.mp4")

// All files are stored, or none is.
results, err := client.UploadMultipleFiles(ctx, []mgsdk.Upload{
	{Path: "trans/video/v1/master.m3u8", Reader: playlist},
	{Path: "trans/video/v1/seg_001.ts", Reader: segment},
})
```

### REST: resumable chunked uploads

```go
file, _ := os.Open("clip.mp4")
stat, _ := file.Stat()

// Calling this again with the same UploadID resumes: received chunks are skipped.
resp, err := client.UploadChunked(ctx, mgsdk.ChunkedUpload{
	Kind:     mgsdk.KindVideo,
	UploadID: "3f2a9c1e-0001",
	FileName: "clip.mp4",
	Path:     "user1/3f2a9c1e-0001/clip.mp4",
	Reader:   file,
	Size:     stat.Size(),
})

items, err := client.ListMedia(ctx, mgsdk.MediaQuery{UserID: "user1", Type: "video"})
playURL, err := client.MediaURL("trans/video/v1/master.m3u8")
```

### Direct browser uploads

Your service signs an upload token with the gateway's `UPLOAD_SIGNING_KEY`. The
token fixes the destination, size limit, expiry and callback URL, so the browser
can upload to `/api/v1/upload/<kind>?token=<token>` without the API key.

```go
token, err := signature.SignToken(signingKey, signature.UploadClaims{
	UploadID:    "3f2a9c1e-0002",
	Kind:        "video",
	Path:        "user1/3f2a9c1e-0002/clip.mp4",
	MaxSize:     2 << 30,
	ExpiresAt:   time.Now().Add(time.Hour).Unix(),
	CallbackURL: "https://api.example.com/hooks/media",
})
```

When the upload completes or fails, the gateway calls the callback URL:

```go
http.HandleFunc("POST /hooks/media", func(w http.ResponseWriter, r *http.Request) {
	event, err := mgsdk.ParseWebhook(r, signingKey, 5*time.Minute)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	// event.Event is mgsdk.WebhookUploadCompleted or mgsdk.WebhookUploadFailed.
	// Deliveries are retried, so handle events idempotently.
})
```

### Errors

gRPC methods return gRPC status errors (`status.Code(err) == codes.NotFound`).
REST methods return `*mgsdk.APIError` for non-2xx responses (`mgsdk.IsNotFound(err)`).

## Development

```sh
go test -race ./...

# After editing gatewaypb/media.proto
brew install protobuf   # once
make tools              # once
make proto
```

The proto package `mediagateway` and service `GatewayService` are part of the
wire protocol. Do not rename them.

## License

[MIT](LICENSE)
