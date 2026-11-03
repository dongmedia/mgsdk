package mgsdk

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// MediaQuery filters [Client.ListMedia]. Empty fields match everything.
type MediaQuery struct {
	Name      string // Exact file name.
	Type      string // "video", "image" or "audio".
	UserID    string
	Extension string // "mp4" or ".mp4".
}

// MediaItem is a stored file.
type MediaItem struct {
	ID        string    `json:"file_id"`
	Name      string    `json:"file_name"`
	Type      string    `json:"file_type"`
	Size      int64     `json:"file_size"`
	Path      string    `json:"file_path"`
	UserID    *string   `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ListMedia lists stored files, newest first.
func (c *Client) ListMedia(ctx context.Context, query MediaQuery) ([]MediaItem, error) {
	if c.restURL == "" {
		return nil, ErrNoREST
	}
	params := url.Values{}
	for key, value := range map[string]string{"name": query.Name, "type": query.Type, "user": query.UserID, "ext": query.Extension} {
		if value != "" {
			params.Set(key, value)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restURL+"/media/list?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Result []MediaItem `json:"result"`
	}
	if err := c.do(req, "", &resp); err != nil {
		return nil, err
	}
	return resp.Result, nil
}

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
