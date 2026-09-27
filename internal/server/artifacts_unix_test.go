//go:build darwin || linux

package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

func TestDelayedArtifactPersistenceCannotOverwriteCompleteFindings(t *testing.T) {
	app := newTestServer(t, makeRepo(t))
	pid := onlyProjectID(t, app)
	out := t.TempDir()
	pipe, err := app.StartPipeline(context.Background(), pid, layergen.Options{OutDir: out, Exec: map[layergen.PassName]layergen.AgentRunner{
		layergen.PassLayers: fakeRunner{body: sseLayersBody}, layergen.PassDescribe: fakeRunner{body: sseDescribeBody},
		layergen.PassSecurity: fakeRunner{body: sseEmptyPass}, layergen.PassReview: fakeRunner{body: sseEmptyPass}, layergen.PassDiagrams: fakeRunner{body: sseEmptyDiagrams},
	}})
	if err != nil {
		t.Fatal(err)
	}
	run := waitForRunState(t, app, store.RunSuccessful)
	runID := pipe.Snapshot().RunID
	path := filepath.Join(layergen.RunArtifactDir(out, runID), "findings-output.json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	older := make(chan struct{})
	go func() { app.Runner.PersistRunArtifact(run.ID, out, runID, store.ArtifactFindings); close(older) }()
	fd := -1
	deadline := time.Now().Add(5 * time.Second)
	for fd < 0 {
		fd, err = syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil && err != syscall.ENXIO {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("older persistence never reached the read")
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
	complete := `{"findings":[{"title":"Keep this finding"}]}`
	tmp := filepath.Join(out, "complete.json")
	if err := os.WriteFile(tmp, []byte(complete), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	newer := make(chan struct{})
	go func() { app.Runner.PersistRunArtifact(run.ID, out, runID, store.ArtifactFindings); close(newer) }()
	newerFinished := false
	select {
	case <-newer:
		newerFinished = true
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := syscall.Write(fd, []byte(`{"findings":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Close(fd); err != nil {
		t.Fatal(err)
	}
	fd = -1
	<-older
	if !newerFinished {
		<-newer
	}
	stored, err := app.store.db.GetRunArtifact(run.ID, store.ArtifactFindings)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored), "Keep this finding") {
		t.Fatal("older persistence overwrote successful findings in SQLite")
	}
}
