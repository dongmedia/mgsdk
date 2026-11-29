# mgsdk

[![Go Reference](https://pkg.go.dev/badge/github.com/dongmedia/mgsdk.svg)](https://pkg.go.dev/github.com/dongmedia/mgsdk)

Go client for **mediagateway**, a media file gateway that stores videos, images
and audio and serves them over HTTP (HLS, DASH, mp4).

| Package | Purpose |
|---|---|
| [`mgsdk`](https://pkg.go.dev/github.com/dongmedia/mgsdk) | gRPC and REST client |
| [`mgsdk/signature`](https://pkg.go.dev/github.com/dongmedia/mgsdk/signature) | Upload token signing, webhook verification |
| [`mgsdk/gatewaypb`](https://pkg.go.dev/github.com/dongmedia/mgsdk/gatewaypb) | Generated protobuf code shared by the server and the client |

```sh
go get github.com/dongmedia/mgsdk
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

// Pass a known SHA-256 to have the gateway verify it before storing the file.
res, err = client.UploadFile(ctx, mgsdk.Upload{
	Path: "video/user1/out.mp4", Reader: file, Size: size, ChecksumSHA256: sum,
})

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
```

`UploadStatus` lists the chunks the gateway already has, and `AbortUpload`
discards an unfinished upload.

### REST: serving media

`/media/<path>` is public, so these calls send no credentials.

```go
// For players and <img> tags.
playURL, err := client.MediaURL("trans/video/v1/master.m3u8")

// Size, content type and modification time, without downloading.
info, err := client.StatMedia(ctx, "video/user1/clip.mp4")

// Range download from a byte offset: the HTTP counterpart of OpenDownload.
body, info, err := client.OpenMedia(ctx, "video/user1/clip.mp4", offset)
defer body.Close()

// Whole-file downloads over HTTP: the counterparts of Download and DownloadToFile.
info, err := client.DownloadMedia(ctx, "video/user1/clip.mp4", w)
info, err := client.DownloadMediaToFile(ctx, "video/user1/clip.mp4", "/tmp/clip.mp4")

// A link that makes browsers save the file as "My Lecture.mp4" instead of playing it
// (/media/<path>?download, answered with Content-Disposition: attachment).
saveURL, err := client.DownloadURL("video/user1/My_Lecture.mp4", "My Lecture.mp4")
```

Browsers ignore `<a download>` on links to another origin, so a page served from your own
domain needs `DownloadURL` to offer a real download from the gateway. Gateways older than the
`?download` parameter ignore it and serve the file inline.

### Direct browser uploads

Your service signs an upload token with the gateway's `UPLOAD_SIGNING_KEY`. The
token fixes the destination, size limit, expiry and callback URL, so the browser
can upload to `/api/v1/upload/<kind>?token=<token>` without the API key.
A Go client can pass the token as `ChunkedUpload.Token`; resuming works the same
way, with the upload ID taken from the token.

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

The gateway reports failures with gRPC status codes over both APIs. gRPC methods
return status errors; REST methods return `*mgsdk.APIError`, whose `Code` is the
gRPC code name. `mgsdk.Code(err)` reads the code from either:

```go
switch mgsdk.Code(err) {
case codes.NotFound:          // also mgsdk.IsNotFound(err)
case codes.AlreadyExists:     // also mgsdk.IsAlreadyExists(err); set Overwrite to replace
case codes.DataLoss:          // size or checksum mismatch; nothing was stored
case codes.Unavailable:       // safe to retry
}
```

### Limits

| Limit | Value |
|---|---|
| File size | `MaxFileSize` (5 GiB), or the upload token's `MaxSize` |
| REST chunk | `MaxRESTChunkSize` (100 MiB), default 10 MiB |
| Chunks per REST upload | `MaxTotalChunks` (10,000) |
| Files per `UploadMultipleFiles` | `MaxBatchFiles` (64) |

The SDK covers the gateway's gRPC API, upload API and media endpoint. The
dashboard API (`/api/v1/dashboard/...`) is not covered.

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

## Releasing

Merge to `main`, update `CHANGELOG.md`, then push a tag:

```sh
git tag v0.2.0
git push origin v0.2.0
```

The [release workflow](.github/workflows/release.yml) then:

1. runs the CI checks and verifies the tag: `vMAJOR.MINOR.PATCH[-PRERELEASE]`,
   on a commit in `main`, and a `/vN` module path from v2 on;
2. creates a GitHub Release with the changelog (tags such as `v0.3.0-rc.1` are
   marked as prereleases);
3. fetches the version through `proxy.golang.org`, so `go get` and
   pkg.go.dev see it within minutes.

A published version cannot be changed or reused. To withdraw a bad one, add a
`retract` directive to `go.mod` and release a new version.

## License

[MIT](LICENSE)
