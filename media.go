package mgsdk

import (
	"context"
	"net/http"
	"net/url"
	"strings"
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
