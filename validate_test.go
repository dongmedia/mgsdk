package mgsdk

import "testing"

func TestValidatePath(t *testing.T) {
	for _, p := range []string{"video/a.mp4", "img/x", "trans/video/1/seg_001.ts"} {
		if err := ValidatePath(p); err != nil {
			t.Errorf("ValidatePath(%q) = %v", p, err)
		}
	}
	for _, p := range []string{"", ".", "..", "/etc/passwd", "../a", "a/../../b", `a\b`} {
		if err := ValidatePath(p); err == nil {
			t.Errorf("ValidatePath(%q) = nil, want error", p)
		}
	}
}
