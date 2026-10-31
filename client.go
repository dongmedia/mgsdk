package mgsdk

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	pb "github.com/donghquinn/mgsdk/gatewaypb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// Limits enforced by the gateway.
const (
	// GRPCChunkSize is the payload size of one gRPC upload message.
	// It stays well under gRPC's default 4 MiB message limit.
	GRPCChunkSize = 1024 * 1024
	// DefaultRESTChunkSize is the default chunk size of [Client.UploadChunked].
	DefaultRESTChunkSize int64 = 10 * 1024 * 1024
	// MaxRESTChunkSize is the largest chunk the gateway accepts.
	MaxRESTChunkSize int64 = 100 * 1024 * 1024
	// MaxTotalChunks is the largest number of chunks in one REST upload.
	MaxTotalChunks = 10000
	// MaxBatchFiles is the largest number of files in one [Client.UploadMultipleFiles] call.
	MaxBatchFiles = 64
)

// Client calls a mediagateway server over gRPC, REST, or both.
// It is safe for concurrent use. Create one with [New].
type Client struct {
	restURL       string
	httpClient    *http.Client
	restChunkSize int64

	grpcAddress string
	grpcTLS     bool
	dialOptions []grpc.DialOption
	conn        *grpc.ClientConn
	ownsConn    bool
	grpc        pb.GatewayServiceClient

	apiKey string
}

// Option configures a [Client].
type Option func(*Client)

// WithRESTURL sets the base URL of the gateway's HTTP API, such as
// "https://media.example.com". It is required for the REST methods.
func WithRESTURL(url string) Option {
	return func(c *Client) { c.restURL = strings.TrimSuffix(url, "/") }
}

// WithGRPCAddress sets the gateway's gRPC address (host:port).
// It is required for the gRPC methods unless [WithGRPCConn] is used.
func WithGRPCAddress(address string) Option {
	return func(c *Client) { c.grpcAddress = address }
}

// WithTLS dials gRPC with TLS. The default is plaintext (h2c), which should
// only be used inside a private network.
func WithTLS(enabled bool) Option {
	return func(c *Client) { c.grpcTLS = enabled }
}

// WithAPIKey sets the gateway API key. It is sent as "authorization: Bearer <key>"
// metadata on gRPC calls and as an Authorization header on REST calls.
//
// Unless [WithTLS] is enabled, the key is sent over plaintext gRPC.
func WithAPIKey(key string) Option {
	return func(c *Client) { c.apiKey = key }
}

// WithHTTPClient sets the HTTP client used by the REST methods.
// The default is a client without a timeout; use contexts to bound calls.
func WithHTTPClient(client *http.Client) Option {
	return func(c *Client) { c.httpClient = client }
}

// WithRESTChunkSize sets the chunk size of [Client.UploadChunked].
// It must be between 1 and [MaxRESTChunkSize].
func WithRESTChunkSize(size int64) Option {
	return func(c *Client) { c.restChunkSize = size }
}

// WithGRPCDialOptions appends options used when dialing [WithGRPCAddress],
// such as interceptors or a custom dialer. They are applied after the
// transport credentials and API key set by the client.
func WithGRPCDialOptions(opts ...grpc.DialOption) Option {
	return func(c *Client) { c.dialOptions = append(c.dialOptions, opts...) }
}

// WithGRPCConn uses an existing gRPC connection instead of dialing one.
// The caller keeps ownership: [Client.Close] does not close it, and the
// connection must carry its own credentials ([WithAPIKey] and [WithTLS] do
// not apply to it).
func WithGRPCConn(conn *grpc.ClientConn) Option {
	return func(c *Client) { c.conn = conn }
}

// New creates a client. At least one of [WithRESTURL], [WithGRPCAddress] or
// [WithGRPCConn] is required.
//
// New does not connect: an unreachable gateway fails the first call, not New.
func New(opts ...Option) (*Client, error) {
	c := &Client{
		httpClient:    &http.Client{},
		restChunkSize: DefaultRESTChunkSize,
	}
	for _, opt := range opts {
		opt(c)
	}

	if c.restURL == "" && c.grpcAddress == "" && c.conn == nil {
		return nil, errors.New("mgsdk: a REST URL, gRPC address or gRPC connection is required")
	}
	if c.restChunkSize <= 0 || c.restChunkSize > MaxRESTChunkSize {
		return nil, fmt.Errorf("mgsdk: REST chunk size must be between 1 and %d", MaxRESTChunkSize)
	}
	if c.httpClient == nil {
		c.httpClient = &http.Client{}
	}

	if c.conn == nil && c.grpcAddress != "" {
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
			return nil, fmt.Errorf("mgsdk: create gRPC client for %s: %w", c.grpcAddress, err)
		}
		c.conn = conn
		c.ownsConn = true
	}
	if c.conn != nil {
		c.grpc = pb.NewGatewayServiceClient(c.conn)
	}

	return c, nil
}

// Close closes the gRPC connection the client dialed. A connection passed
// with [WithGRPCConn] is left open.
func (c *Client) Close() error {
	if c.conn == nil || !c.ownsConn {
		return nil
	}
	return c.conn.Close()
}

// FileInfo describes a stored file.
type FileInfo struct {
	Path       string
	Size       int64 // Size of the whole file, regardless of the download offset.
	ModifiedAt time.Time
}

// UploadResult describes a file stored by a gRPC upload.
type UploadResult struct {
	Path           string
	Size           int64
	ChecksumSHA256 string // Hex SHA-256 of the stored content.
}
