package runner

import (
	"strings"
	"testing"
)

// boundRawOutput arithmetic: small output untouched, big output cut to the
// exact head+marker+tail shape. (Moved with the function from the server's
// prune_test.go — same assertions, new home.)
func TestBoundRawOutput(t *testing.T) {
	small := "short harness output"
	if got := BoundRawOutput(small); got != small {
		t.Fatalf("small output changed: %q", got)
	}
	head := strings.Repeat("A", RawOutputHeadBytes)
	tail := strings.Repeat("Z", RawOutputTailBytes)
	full := head + strings.Repeat("x", 1000) + tail
	got := BoundRawOutput(full)
	if got != head+RawOutputElisionMarker(1000)+tail {
		t.Fatalf("bounded output = %q...%q, want head+marker(1000)+tail", got[:20], got[len(got)-20:])
	}
	if len(got) != RawOutputHeadBytes+len(RawOutputElisionMarker(1000))+RawOutputTailBytes {
		t.Fatalf("bounded length = %d, want head+marker+tail", len(got))
	}
	if !strings.HasPrefix(got, head) || !strings.HasSuffix(got, tail) {
		t.Fatal("bounded output must keep the exact head and tail bytes")
	}
}
