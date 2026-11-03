package mgsdk

import (
	"context"
	"testing"
)

func TestListMediaAndURL(t *testing.T) {
	_, srv := newFakeREST(t)
	client, _ := New(WithRESTURL(srv.URL))

	items, err := client.ListMedia(context.Background(), MediaQuery{Type: "video"})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Type != "video" || items[0].CreatedAt.Year() != 2026 {
		t.Fatalf("unexpected items %+v", items)
	}

	got, err := client.MediaURL("trans/video/a b/master.m3u8")
	if err != nil || got != srv.URL+"/media/trans/video/a%20b/master.m3u8" {
		t.Fatalf("unexpected URL %q: %v", got, err)
	}
	if _, err := client.MediaURL("../secret"); err == nil {
		t.Fatal("expected invalid path error")
	}
}
