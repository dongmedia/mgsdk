package mgsdk_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/dongmedia/mgsdk"
	"github.com/dongmedia/mgsdk/signature"
	"google.golang.org/grpc/codes"
)

func ExampleNew() {
	client, err := mgsdk.New(
		mgsdk.WithGRPCAddress("media.example.com:443"),
		mgsdk.WithTLS(true),
		mgsdk.WithRESTURL("https://media.example.com"),
		mgsdk.WithAPIKey(os.Getenv("GATEWAY_API_KEY")),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()
}

func ExampleClient_UploadLocalFile() {
	client, err := mgsdk.New(mgsdk.WithGRPCAddress("localhost:50051"), mgsdk.WithAPIKey("key"))
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	res, err := client.UploadLocalFile(context.Background(), "/tmp/out.mp4", "video/user1/out.mp4", true)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Path, res.Size, res.ChecksumSHA256)
}

func ExampleClient_DownloadToFile() {
	client, err := mgsdk.New(mgsdk.WithGRPCAddress("localhost:50051"), mgsdk.WithAPIKey("key"))
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	info, err := client.DownloadToFile(context.Background(), "video/user1/clip.mp4", "/work/clip.mp4")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(info.Size, info.ModifiedAt)
}

func ExampleClient_UploadChunked() {
	client, err := mgsdk.New(mgsdk.WithRESTURL("https://media.example.com"), mgsdk.WithAPIKey("key"))
	if err != nil {
		log.Fatal(err)
	}

	file, err := os.Open("clip.mp4")
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		log.Fatal(err)
	}

	// Calling this again with the same UploadID after a failure resumes the upload.
	resp, err := client.UploadChunked(context.Background(), mgsdk.ChunkedUpload{
		Kind:     mgsdk.KindVideo,
		UploadID: "3f2a9c1e-0001",
		FileName: "clip.mp4",
		Path:     "user1/3f2a9c1e-0001/clip.mp4",
		Reader:   file,
		Size:     stat.Size(),
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(resp.File.Path, resp.File.URL)
}

// Resume an interrupted HTTP download by opening the file at the size
// already on disk.
func ExampleClient_OpenMedia() {
	client, err := mgsdk.New(mgsdk.WithRESTURL("https://media.example.com"))
	if err != nil {
		log.Fatal(err)
	}

	file, err := os.OpenFile("clip.mp4", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		log.Fatal(err)
	}

	body, info, err := client.OpenMedia(context.Background(), "video/user1/clip.mp4", stat.Size())
	if err != nil {
		log.Fatal(err)
	}
	defer body.Close()
	if _, err := io.Copy(file, body); err != nil {
		log.Fatal(err)
	}
	fmt.Println(info.Size, info.ContentType)
}

// REST and gRPC failures carry the same gRPC codes.
func ExampleCode() {
	client, err := mgsdk.New(mgsdk.WithGRPCAddress("localhost:50051"), mgsdk.WithAPIKey("key"))
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	_, err = client.UploadLocalFile(context.Background(), "/tmp/out.mp4", "video/user1/out.mp4", false)
	switch mgsdk.Code(err) {
	case codes.OK:
	case codes.AlreadyExists:
		fmt.Println("already uploaded")
	case codes.Unavailable:
		fmt.Println("gateway unavailable, retry later")
	default:
		log.Fatal(err)
	}
}

// A service issues an upload token so a browser can upload one file directly
// to the gateway, with the destination and size fixed by the token.
func ExampleClient_UploadChunk_uploadToken() {
	signingKey := []byte(os.Getenv("UPLOAD_SIGNING_KEY"))
	token, err := signature.SignToken(signingKey, signature.UploadClaims{
		UploadID:    "3f2a9c1e-0002",
		Kind:        "video",
		Path:        "user1/3f2a9c1e-0002/clip.mp4",
		MaxSize:     2 << 30,
		ExpiresAt:   time.Now().Add(time.Hour).Unix(),
		CallbackURL: "https://api.example.com/hooks/media",
	})
	if err != nil {
		log.Fatal(err)
	}
	// Hand the browser: https://media.example.com/api/v1/upload/video?token=<token>
	fmt.Println(len(token) > 0)
}

func ExampleParseWebhook() {
	signingKey := []byte(os.Getenv("UPLOAD_SIGNING_KEY"))

	http.HandleFunc("POST /hooks/media", func(w http.ResponseWriter, r *http.Request) {
		event, err := mgsdk.ParseWebhook(r, signingKey, 5*time.Minute)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		switch event.Event {
		case mgsdk.WebhookUploadCompleted:
			// Store event.Path; it may arrive more than once.
		case mgsdk.WebhookUploadFailed:
			// Report event.Error.
		}
		w.WriteHeader(http.StatusOK)
	})
}

// Offer a download link on a web page. The browser saves the file under the
// given name instead of playing it.
func ExampleClient_DownloadURL() {
	client, err := mgsdk.New(mgsdk.WithRESTURL("https://media.example.com"))
	if err != nil {
		log.Fatal(err)
	}

	link, err := client.DownloadURL("video/user1/3f2a/My_Lecture.mp4", "My Lecture.mp4")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(link)
	// Output: https://media.example.com/media/video/user1/3f2a/My_Lecture.mp4?download&filename=My+Lecture.mp4
}
