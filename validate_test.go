package mgsdk

import "testing"

func TestValidatePath(t *testing.T) {
	for _, p := range []string{"video/a.mp4", "img/x", "trans/video/1/seg_001.ts", "video/./a.mp4", "video/a..b.mp4"} {
		if err := ValidatePath(p); err != nil {
			t.Errorf("ValidatePath(%q) = %v", p, err)
		}
	}
	for _, p := range []string{"", ".", "..", "/etc/passwd", "../a", "a/../../b", `a\b`, ".uploads/x", "video/.hidden/a.mp4", "video/.a.mp4"} {
		if err := ValidatePath(p); err == nil {
			t.Errorf("ValidatePath(%q) = nil, want error", p)
		}
	}
}

func TestValidateChunk(t *testing.T) {
	valid := Chunk{Kind: KindVideo, UploadID: "upload-0001", FileName: "a.mp4", ChunkNumber: 1, TotalChunks: 2}

	tests := []struct {
		name        string
		edit        func(c *Chunk)
		expectedErr bool
	}{
		{name: "valid", edit: func(c *Chunk) {}},
		{name: "valid with path and callback", edit: func(c *Chunk) { c.Path = "u1/a.mp4"; c.CallbackURL = "https://api.example.com/hook" }},
		{name: "unknown kind", edit: func(c *Chunk) { c.Kind = "doc" }, expectedErr: true},
		{name: "zero total chunks", edit: func(c *Chunk) { c.TotalChunks = 0 }, expectedErr: true},
		{name: "too many chunks", edit: func(c *Chunk) { c.TotalChunks = MaxTotalChunks + 1 }, expectedErr: true},
		{name: "chunk number zero", edit: func(c *Chunk) { c.ChunkNumber = 0 }, expectedErr: true},
		{name: "chunk number past total", edit: func(c *Chunk) { c.ChunkNumber = 3 }, expectedErr: true},
		{name: "short upload id", edit: func(c *Chunk) { c.UploadID = "short" }, expectedErr: true},
		{name: "missing file name", edit: func(c *Chunk) { c.FileName = "" }, expectedErr: true},
		{name: "file name with slash", edit: func(c *Chunk) { c.FileName = "u1/a.mp4" }, expectedErr: true},
		{name: "hidden file name", edit: func(c *Chunk) { c.FileName = ".a.mp4" }, expectedErr: true},
		{name: "escaping path", edit: func(c *Chunk) { c.Path = "../a.mp4" }, expectedErr: true},
		{name: "relative callback url", edit: func(c *Chunk) { c.CallbackURL = "/hook" }, expectedErr: true},
		{name: "non-http callback url", edit: func(c *Chunk) { c.CallbackURL = "ftp://example.com/hook" }, expectedErr: true},
		{name: "token without id or file name", edit: func(c *Chunk) { c.Token = "t"; c.UploadID = ""; c.FileName = "" }},
		{name: "token with overwrite", edit: func(c *Chunk) { c.Token = "t"; c.Overwrite = true }, expectedErr: true},
		{name: "token with bad upload id", edit: func(c *Chunk) { c.Token = "t"; c.UploadID = "short" }, expectedErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chunk := valid
			tt.edit(&chunk)
			if err := validateChunk(chunk); (err != nil) != tt.expectedErr {
				t.Fatalf("validateChunk(%+v) = %v, want error: %v", chunk, err, tt.expectedErr)
			}
		})
	}
}
