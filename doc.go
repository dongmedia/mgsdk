// Package mgsdk is a Go client for mediagateway, a media file gateway that
// stores videos, images and audio and serves them over HTTP (HLS, DASH, mp4).
//
// The gateway exposes two APIs, and a [Client] can talk to either or both:
//
//   - gRPC, for server-to-server transfers of large files: [Client.UploadFile],
//     [Client.UploadMultipleFiles], [Client.OpenDownload] and friends.
//     Files are streamed in chunks, never held in memory.
//   - REST, for resumable chunked uploads ([Client.UploadChunked]), upload
//     status, media listing and media URLs.
//
// Configure the client with options:
//
//	client, err := mgsdk.New(
//		mgsdk.WithGRPCAddress("media.example.com:443"),
//		mgsdk.WithTLS(true),
//		mgsdk.WithRESTURL("https://media.example.com"),
//		mgsdk.WithAPIKey(os.Getenv("GATEWAY_API_KEY")),
//	)
//	if err != nil {
//		return err
//	}
//	defer client.Close()
//
// # Paths
//
// Every remote path is relative to the gateway's media root, for example
// "video/<user>/<file>.mp4". Absolute paths and paths that escape the root are
// rejected by the client before any request is sent (see [ValidatePath]).
//
// # Errors
//
// gRPC methods return gRPC status errors; inspect them with
// [google.golang.org/grpc/status.Code]. REST methods return [*APIError] for
// non-2xx responses; [IsNotFound] reports a 404.
//
// # Related packages
//
// [github.com/donghquinn/mgsdk/signature] signs upload tokens (for direct
// browser uploads) and verifies webhook signatures.
// [github.com/donghquinn/mgsdk/gatewaypb] holds the generated protobuf code
// shared by the gateway server and this client.
package mgsdk
