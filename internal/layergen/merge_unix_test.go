//go:build darwin || linux

package layergen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Delay an older partial merge at its input read while a complete merge
// becomes possible. The final artifact must not lose the newer findings.
func TestDelayedPartialMergeCannotOverwriteCompletedSibling(t *testing.T) {
	dir := t.TempDir()
	p := NewPipeline(Options{OutDir: dir})
	p.snapshot = RunSnapshot{RunID: "merge-test"}
	if err := os.MkdirAll(p.runArtifactDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "delayed-security")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	security := []byte(`{"security":{"concerns":[]},"diagrams":[]}`)
	securityPath := filepath.Join(dir, "security.json")
	reviewPath := filepath.Join(dir, "review.json")
	if err := os.WriteFile(securityPath, security, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reviewPath, []byte(`{"findings":[{"id":"r1","title":"Keep this finding"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p.setResult(Result{SecurityPath: fifo})
	older := make(chan error, 1)
	go func() { older <- p.doMerge() }()
	// A nonblocking writer succeeds only once the older merge has opened
	// its FIFO for reading, proving it has captured the partial snapshot.
	fd := -1
	deadline := time.Now().Add(5 * time.Second)
	for fd < 0 {
		var err error
		fd, err = syscall.Open(fifo, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil && err != syscall.ENXIO {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("older merge never reached the read")
		}
		if fd < 0 {
			time.Sleep(time.Millisecond)
		}
	}
	defer func() {
		if fd >= 0 {
			syscall.Close(fd)
		}
	}()
	p.setResult(Result{SecurityPath: securityPath, ReviewPath: reviewPath})
	newer := make(chan error, 1)
	go func() { newer <- p.doMerge() }()
	newerFinished := false
	select {
	case err := <-newer:
		if err != nil {
			t.Fatal(err)
		}
		newerFinished = true
	case <-time.After(100 * time.Millisecond):
		// Serialized merges keep the newer merge waiting for the older one.
	}
	if _, err := syscall.Write(fd, security); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Close(fd); err != nil {
		t.Fatal(err)
	}
	fd = -1
	if err := <-older; err != nil {
		t.Fatal(err)
	}
	if !newerFinished {
		if err := <-newer; err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(p.getResult().FindingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		Findings []json.RawMessage `json:"findings"`
	}
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	if len(output.Findings) != 1 {
		t.Fatal("delayed partial merge overwrote the successful review")
	}
}
