# mgapi

mediagateway 클라이언트 및 공용 계약 모듈 (`github.com/donghquinn/mgapi`)

| 패키지 | 내용 |
|---|---|
| `mgapi` | gRPC / REST 클라이언트 |
| `mgapi/protobuf` | `media.proto` 와 생성 코드 (서버/클라이언트 공용) |
| `mgapi/signature` | 업로드 토큰 서명, 웹훅 서명/검증 |

## 사용
```go
client, err := mgapi.New(
	mgapi.WithGrpcAddress("media.example.com:443"), mgapi.WithTLS(true), // gRPC
	mgapi.WithRestUrl("https://media.example.com"),                     // REST
	mgapi.WithApiKey(os.Getenv("GATEWAY_API_KEY")),
)
defer client.Close()

// gRPC (서버 간 대용량 전송)
client.UploadLocalFile(ctx, "/tmp/out.mp4", "video/u1/v1/trans_out.mp4", true)
client.DownloadToFile(ctx, "video/u1/v1/clip.mp4", "/work/clip.mp4")
client.UploadMultipleFiles(ctx, []mgapi.Upload{...}) // 전부 성공하거나 전부 실패

// REST 청크 업로드 (이미 받은 청크는 건너뜀)
f, _ := os.Open("clip.mp4"); st, _ := f.Stat()
client.UploadChunked(ctx, mgapi.ChunkedUpload{
	Kind: mgapi.KindVideo, UploadId: "3f2a9c1e-0001", FileName: "clip.mp4",
	Path: "u1/3f2a9c1e-0001/clip.mp4", Reader: f, Size: st.Size(),
})
client.ListMedia(ctx, mgapi.MediaQuery{UserId: "u1", Type: "video"})
client.MediaUrl("trans/video/v1/master.m3u8")

// 업로드 토큰 발급 (UPLOAD_SIGNING_KEY)
token, _ := signature.SignToken(key, signature.UploadClaims{...})

// 웹훅 수신
event, err := mgapi.ParseWebhook(r, key, 5*time.Minute)
```
* gRPC 에러는 `status.Code(err)` 로, REST 에러는 `*mgapi.APIError` (`mgapi.IsNotFound`) 로 구분

## proto 수정
```sh
brew install protobuf  # 최초 1회
make tools             # 최초 1회
make proto
```
proto 의 `package mediagateway` / `service GatewayService` 이름은 와이어 호환을 위해 바꾸지 말 것.
