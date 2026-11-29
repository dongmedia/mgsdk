// Package mgsdk is a Go client for mediagateway, a media file gateway that
// stores videos, images and audio and serves them over HTTP (HLS, DASH, mp4).
//
// The gateway exposes two APIs, and a [Client] can talk to either or both:
//
//   - gRPC, for server-to-server transfers of large files: [Client.UploadFile],
//     [Client.UploadMultipleFiles], [Client.OpenDownload] and friends.
//     Files are streamed in chunks, never held in memory.
//   - REST, for resumable chunked uploads ([Client.UploadChunked]), upload
//     status and abort, and the public media endpoint: [Client.MediaURL] for
//     players, [Client.DownloadURL] for browser download links,
//     [Client.StatMedia] and [Client.OpenMedia] for range downloads, and
//     [Client.DownloadMedia] and [Client.DownloadMediaToFile] for whole files.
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
// "video/<user>/<file>.mp4". Absolute paths, paths that escape the root and
// paths with a segment starting with "." are rejected by the client before
// any request is sent (see [ValidatePath]).
//
// # Errors
//
// The gateway reports failures with gRPC status codes over both APIs: gRPC
// methods return status errors, and REST methods return [*APIError] whose
// Code is the gRPC code name. [Code] reads the code from either, so callers
// can handle both alike; [IsNotFound] and [IsAlreadyExists] are shortcuts.
//
// # Related packages
//
// [github.com/dongmedia/mgsdk/signature] signs upload tokens (for direct
// browser uploads) and verifies webhook signatures.
// [github.com/dongmedia/mgsdk/gatewaypb] holds the generated protobuf code
// shared by the gateway server and this client.
package mgsdk
