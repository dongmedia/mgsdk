// Package mgapi 는 mediagateway 를 호출하는 클라이언트.
//
//   - gRPC: 파일 다운로드 / 업로드 / 다중 업로드 (서버 간 대용량 전송, e.g. transcoder)
//   - REST: 청크 업로드, 업로드 상태 조회/중단, 미디어 목록, 미디어 URL
//
// proto 정의 (protobuf 패키지) 와 업로드 토큰/웹훅 서명 (signature 패키지) 도
// 이 모듈이 원본이고, mediagateway 서버도 이 모듈을 import 해서 사용한다.
package mgapi

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	pb "github.com/donghquinn/mgapi/protobuf"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

const (
	// GrpcChunkSize 는 gRPC 업로드 메시지 하나의 크기. gRPC 기본 메시지 제한 (4MB) 보다 작아야 함
	GrpcChunkSize = 1024 * 1024
	// DefaultRestChunkSize 는 REST 청크 업로드의 기본 청크 크기
	DefaultRestChunkSize int64 = 10 * 1024 * 1024
	// MaxRestChunkSize 는 서버가 받는 청크 하나의 최대 크기
	MaxRestChunkSize int64 = 100 * 1024 * 1024
	// MaxTotalChunks 는 업로드 하나의 최대 청크 수
	MaxTotalChunks = 10000
	// MaxBatchFiles 는 UploadMultipleFiles 한 번에 보낼 수 있는 최대 파일 수
	MaxBatchFiles = 64
)

type Client struct {
	restUrl       string
	httpClient    *http.Client
	restChunkSize int64

	grpcAddress string
	grpcTLS     bool
	dialOptions []grpc.DialOption
	conn        *grpc.ClientConn
	grpc        pb.GatewayServiceClient

	apiKey string
}

type Option func(*Client)

// WithRestUrl 은 HTTP API 주소 (e.g. "https://media.example.com"). REST API 를 쓰려면 필요
func WithRestUrl(url string) Option {
	return func(c *Client) { c.restUrl = strings.TrimSuffix(url, "/") }
}

// WithGrpcAddress 는 gRPC 주소 (host:port). gRPC API 를 쓰려면 필요
func WithGrpcAddress(address string) Option {
	return func(c *Client) { c.grpcAddress = address }
}

// WithTLS 는 gRPC 를 TLS 로 접속 (Caddy 에 도메인을 설정한 경우 :443). 기본은 평문 h2c
func WithTLS(enabled bool) Option {
	return func(c *Client) { c.grpcTLS = enabled }
}

// WithApiKey 는 GATEWAY_API_KEY. gRPC 메타데이터와 REST Authorization 헤더로 보냄
func WithApiKey(key string) Option {
	return func(c *Client) { c.apiKey = key }
}

// WithHttpClient 는 REST 호출에 쓸 http.Client (기본: 타임아웃 없는 클라이언트. ctx 로 제어)
func WithHttpClient(client *http.Client) Option {
	return func(c *Client) { c.httpClient = client }
}

// WithRestChunkSize 는 UploadChunked 의 청크 크기 (최대 MaxRestChunkSize)
func WithRestChunkSize(size int64) Option {
	return func(c *Client) { c.restChunkSize = size }
}

// WithGrpcDialOptions 는 gRPC 접속 옵션을 추가 (테스트용 bufconn dialer 등)
func WithGrpcDialOptions(opts ...grpc.DialOption) Option {
	return func(c *Client) { c.dialOptions = append(c.dialOptions, opts...) }
}

// New 는 클라이언트를 만든다. gRPC 는 첫 호출 때 접속하므로 게이트웨이가 꺼져 있어도 에러 없음
func New(opts ...Option) (*Client, error) {
	c := &Client{
		httpClient:    &http.Client{},
		restChunkSize: DefaultRestChunkSize,
	}
	for _, opt := range opts {
		opt(c)
	}

	if c.restUrl == "" && c.grpcAddress == "" {
		return nil, errors.New("mgapi: rest url or grpc address is required")
	}
	if c.restChunkSize <= 0 || c.restChunkSize > MaxRestChunkSize {
		return nil, fmt.Errorf("mgapi: rest chunk size must be between 1 and %d", MaxRestChunkSize)
	}

	if c.grpcAddress != "" {
		creds := insecure.NewCredentials()
		if c.grpcTLS {
			creds = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
		}
		dialOptions := []grpc.DialOption{grpc.WithTransportCredentials(creds)}
		if c.apiKey != "" {
			dialOptions = append(dialOptions, grpc.WithPerRPCCredentials(apiKeyCredentials{key: c.apiKey, requireTLS: c.grpcTLS}))
		}
		dialOptions = append(dialOptions, c.dialOptions...)

		conn, err := grpc.NewClient(c.grpcAddress, dialOptions...)
		if err != nil {
			return nil, fmt.Errorf("mgapi: create grpc client for %s: %w", c.grpcAddress, err)
		}
		c.conn = conn
		c.grpc = pb.NewGatewayServiceClient(conn)
	}

	return c, nil
}

// Close 는 gRPC 연결을 닫는다
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// FileInfo 는 다운로드할 파일 정보
type FileInfo struct {
	Path       string
	Size       int64 // 전체 파일 크기 (offset 과 무관)
	ModifiedAt time.Time
}

// UploadResult 는 서버에 저장된 파일 정보
type UploadResult struct {
	Path           string
	Size           int64
	ChecksumSha256 string
}
