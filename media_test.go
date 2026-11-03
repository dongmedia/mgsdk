package mgsdk

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMediaURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	client, _ := New(WithRESTURL(srv.URL))

	got, err := client.MediaURL("trans/video/a b/master.m3u8")
	if err != nil || got != srv.URL+"/media/trans/video/a%20b/master.m3u8" {
		t.Fatalf("unexpected URL %q: %v", got, err)
	}
	if _, err := client.MediaURL("../secret"); err == nil {
		t.Fatal("expected invalid path error")
	}
}
