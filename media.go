package mgsdk

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MediaURL returns the public URL of a stored file, such as an HLS playlist
// ("trans/video/<id>/master.m3u8"). Media URLs need no authentication.
func (c *Client) MediaURL(mediaPath string) (string, error) {
	if c.restURL == "" {
		return "", ErrNoREST
	}
	if err := ValidatePath(mediaPath); err != nil {
		return "", err
	}
	segments := strings.Split(mediaPath, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return c.restURL + "/media/" + strings.Join(segments, "/"), nil
}

// DownloadURL returns a public URL that makes browsers save the stored file
// instead of playing it: /media/{path}?download, which the gateway answers
// with Content-Disposition: attachment. filename sets the saved name; empty
// keeps the stored name. Use it for download links: browsers ignore the
// <a download> attribute on links to another origin, such as the gateway.
//
// Gateways older than the ?download parameter ignore it and serve the file
// inline, so the link still opens the file.
func (c *Client) DownloadURL(mediaPath, filename string) (string, error) {
	mediaURL, err := c.MediaURL(mediaPath)
	if err != nil {
		return "", err
	}
	mediaURL += "?download"
	if filename != "" {
		mediaURL += "&filename=" + url.QueryEscape(filename)
	}
	return mediaURL, nil
}

// DownloadMedia writes the whole of the stored file to w over HTTP. It is the
// HTTP counterpart of [Client.Download], and sends no credentials.
func (c *Client) DownloadMedia(ctx context.Context, mediaPath string, w io.Writer) (*MediaInfo, error) {
	body, info, err := c.OpenMedia(ctx, mediaPath, 0)
	if err != nil {
		return nil, err
	}
	defer body.Close()

	if _, err := io.Copy(w, body); err != nil {
		return nil, fmt.Errorf("download %s: %w", mediaPath, err)
	}
	return info, nil
}

// DownloadMediaToFile saves the stored file to localPath over HTTP, creating
// its directory. Like [Client.DownloadToFile], it writes to a temporary file
// and renames it, so a failed download leaves no partial file behind.
func (c *Client) DownloadMediaToFile(ctx context.Context, mediaPath, localPath string) (*MediaInfo, error) {
	var info *MediaInfo
	err := saveToFile(localPath, func(w io.Writer) (err error) {
		info, err = c.DownloadMedia(ctx, mediaPath, w)
		return err
	})
	if err != nil {
		return nil, err
	}
	return info, nil
}

// MediaInfo describes a file served at /media/{path}.
type MediaInfo struct {
	Path         string
	Size         int64  // Size of the whole file, regardless of the offset.
	ContentType  string // From the extension, or sniffed for extension-less files.
	ModifiedAt   time.Time
	CacheControl string // "no-cache" for playlists, a max-age otherwise.
}

// StatMedia returns the metadata of a stored file without downloading it
// (HEAD /media/{path}). Like media URLs, it sends no credentials.
func (c *Client) StatMedia(ctx context.Context, mediaPath string) (*MediaInfo, error) {
	req, err := c.mediaRequest(ctx, http.MethodHead, mediaPath)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("stat %s: %w", mediaPath, responseError(resp))
	}
	return mediaInfo(mediaPath, resp, resp.ContentLength), nil
}

// OpenMedia downloads a stored file over HTTP from byte offset
// (GET /media/{path} with a Range header) and returns a reader of the
// remaining content. It sends no credentials, and is the HTTP counterpart of
// [Client.OpenDownload] for clients that cannot reach the gateway's gRPC port.
//
// An offset equal to the file size returns an empty reader; a larger one
// fails with [codes.OutOfRange]. The reader fails instead of returning
// [io.EOF] when the response ends early. Close it when done.
func (c *Client) OpenMedia(ctx context.Context, mediaPath string, offset int64) (io.ReadCloser, *MediaInfo, error) {
	if offset < 0 {
		return nil, nil, fmt.Errorf("mgsdk: negative offset %d", offset)
	}
	req, err := c.mediaRequest(ctx, http.MethodGet, mediaPath)
	if err != nil {
		return nil, nil, err
	}
	if offset > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, err
	}

	// A range starting at the end of the file is unsatisfiable, but reading
	// from the end is not an error: there is nothing left to read. The 416
	// response's headers describe the error, not the file, so stat it.
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		if _, size, err := parseContentRange(resp.Header.Get("Content-Range")); err == nil && size == offset {
			resp.Body.Close()
			info, err := c.StatMedia(ctx, mediaPath)
			if err != nil {
				return nil, nil, err
			}
			return http.NoBody, info, nil
		}
	}

	body, info, err := openedMedia(mediaPath, offset, resp)
	if err != nil {
		resp.Body.Close()
		return nil, nil, fmt.Errorf("open %s: %w", mediaPath, err)
	}
	return body, info, nil
}

// openedMedia checks a media response against the requested offset. The
// caller closes the body on error.
func openedMedia(mediaPath string, offset int64, resp *http.Response) (io.ReadCloser, *MediaInfo, error) {
	switch resp.StatusCode {
	case http.StatusOK:
		// No range was asked for, or the server ignored it: skip to offset.
		if offset > 0 {
			if _, err := io.CopyN(io.Discard, resp.Body, offset); err != nil {
				return nil, nil, fmt.Errorf("skip to offset %d: %w", offset, err)
			}
		}
		return resp.Body, mediaInfo(mediaPath, resp, resp.ContentLength), nil

	case http.StatusPartialContent:
		start, size, err := parseContentRange(resp.Header.Get("Content-Range"))
		if err != nil {
			return nil, nil, err
		}
		if start != offset {
			return nil, nil, fmt.Errorf("gateway sent bytes from %d, requested %d", start, offset)
		}
		return resp.Body, mediaInfo(mediaPath, resp, size), nil
	}
	return nil, nil, responseError(resp)
}

// mediaRequest builds an unauthenticated request for /media/{mediaPath}.
func (c *Client) mediaRequest(ctx context.Context, method, mediaPath string) (*http.Request, error) {
	mediaURL, err := c.MediaURL(mediaPath)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, mediaURL, nil)
	if err != nil {
		return nil, err
	}
	// Without this, the transport asks for gzip, and a compressing proxy in
	// front of the gateway would hide the file size and break ranges.
	req.Header.Set("Accept-Encoding", "identity")
	return req, nil
}

func mediaInfo(mediaPath string, resp *http.Response, size int64) *MediaInfo {
	info := &MediaInfo{
		Path:         mediaPath,
		Size:         size,
		ContentType:  resp.Header.Get("Content-Type"),
		CacheControl: resp.Header.Get("Cache-Control"),
	}
	if modified, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		info.ModifiedAt = modified
	}
	return info
}

// parseContentRange parses "bytes <start>-<end>/<size>" or "bytes */<size>".
// start is -1 for the second form.
func parseContentRange(value string) (start, size int64, err error) {
	malformed := fmt.Errorf("malformed Content-Range %q", value)
	spec, ok := strings.CutPrefix(value, "bytes ")
	if !ok {
		return 0, 0, malformed
	}
	byteRange, total, ok := strings.Cut(spec, "/")
	if !ok {
		return 0, 0, malformed
	}
	if size, err = strconv.ParseInt(total, 10, 64); err != nil || size < 0 {
		return 0, 0, malformed
	}
	if byteRange == "*" {
		return -1, size, nil
	}
	first, _, ok := strings.Cut(byteRange, "-")
	if !ok {
		return 0, 0, malformed
	}
	if start, err = strconv.ParseInt(first, 10, 64); err != nil || start < 0 {
		return 0, 0, malformed
	}
	return start, size, nil
}

// Health checks that the gateway's HTTP server is up.
func (c *Client) Health(ctx context.Context) error {
	if c.restURL == "" {
		return ErrNoREST
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restURL+"/health", nil)
	if err != nil {
		return err
	}
	return c.do(req, "", nil)
}
