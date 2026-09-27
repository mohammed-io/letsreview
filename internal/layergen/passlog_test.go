package layergen

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// OnPassLog must capture every harness invocation's stdout — the raw agent
// output behind the CI-style pass logs — for each of the five passes.
func TestOnPassLogCapturesHarnessOutput(t *testing.T) {
	repo := gitRepoWithChanges(t)
	out := filepath.Join(t.TempDir(), "out")
	var mu sync.Mutex
	logs := map[PassName]string{}
	pipe := NewPipeline(Options{
		RepoPath: repo,
		OutDir:   out,
		Timeout:  30 * time.Second,
		Exec: map[PassName]AgentRunner{
			PassLayers:   cannedRunner{cannedLayers},
			PassDescribe: cannedRunner{cannedDescribe},
			PassSecurity: cannedRunner{cannedSecurity},
			PassReview:   cannedRunner{cannedReview},
			PassDiagrams: cannedRunner{cannedDiagrams},
		},
		OnPassLog: func(pass PassName, chunk string) {
			mu.Lock()
			defer mu.Unlock()
			logs[pass] += chunk
		},
	})
	if _, err := pipe.Run(context.Background()); err != nil {
		t.Fatalf("run pipeline: %v", err)
	}
	for _, pass := range []PassName{PassLayers, PassDescribe, PassSecurity, PassReview} {
		got := logs[pass]
		if !strings.Contains(got, "[fake runner]") {
			t.Fatalf("%s log missing invocation header: %q", pass, got)
		}
		if strings.TrimSpace(strings.TrimPrefix(got, "[fake runner]")) == "" {
			t.Fatalf("%s log captured no output: %q", pass, got)
		}
	}
	// The layers log carries the model's raw JSON, not just the header.
	if !strings.Contains(logs[PassLayers], cannedLayers) {
		t.Fatalf("layers log lost the raw output, got %q", logs[PassLayers])
	}
}

// streamingFake is a StreamedRunner fake: it writes lines to the sink while
// Run is executing, like a live subprocess would, and refuses to proceed
// until the pass-log hook has actually delivered the first line (proving
// the log grows during the invocation, not at exit).
type streamingFake struct {
	sink     io.Writer
	sawFirst chan struct{}
}

func (f *streamingFake) SetOutputSink(w io.Writer) { f.sink = w }

func (f *streamingFake) Run(_ context.Context, _ string) (string, error) {
	if f.sink == nil {
		return "", errors.New("no sink wired")
	}
	if _, err := f.sink.Write([]byte("alpha\n")); err != nil {
		return "", err
	}
	select {
	case <-f.sawFirst:
	case <-time.After(5 * time.Second):
		return "", errors.New("pass log never streamed alpha while the invocation ran")
	}
	if _, err := f.sink.Write([]byte("beta\n")); err != nil {
		return "", err
	}
	// The return value is the pass's real output; the streamed progress
	// lines above are deliberately not part of it (a live harness streams
	// noise and finishes with its JSON payload).
	return cannedLayers, nil
}

// A StreamedRunner's stdout reaches OnPassLog while the invocation runs,
// and the concatenated log stays header + body exactly once — the exit
// path must not duplicate what the sink already streamed.
func TestPassLogStreamsLiveOutput(t *testing.T) {
	repo := gitRepoWithChanges(t)
	out := filepath.Join(t.TempDir(), "out")
	fake := &streamingFake{sawFirst: make(chan struct{})}
	var mu sync.Mutex
	var layersLog string
	hook := func(pass PassName, chunk string) {
		if pass != PassLayers {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		layersLog += chunk
		if strings.Contains(chunk, "alpha") {
			select {
			case <-fake.sawFirst:
			default:
				close(fake.sawFirst)
			}
		}
	}
	pipe := NewPipeline(Options{
		RepoPath: repo,
		OutDir:   out,
		Timeout:  30 * time.Second,
		Exec: map[PassName]AgentRunner{
			PassLayers:   fake,
			PassDescribe: cannedRunner{cannedDescribe},
			PassSecurity: cannedRunner{cannedSecurity},
			PassReview:   cannedRunner{cannedReview},
			PassDiagrams: cannedRunner{cannedDiagrams},
		},
		OnPassLog: hook,
	})
	if _, err := pipe.Run(context.Background()); err != nil {
		t.Fatalf("run pipeline: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := "[fake runner]\nalpha\nbeta\n"
	if layersLog != want {
		t.Fatalf("layers log = %q, want %q", layersLog, want)
	}
}

// The coalescer bounds the pass-log frame rate: a burst of writes lands as
// one chunk within the 200ms window, and the caller's final flush drains
// the remainder.
func TestPassLogStreamerCoalesces(t *testing.T) {
	var mu sync.Mutex
	var chunks []string
	ps := newPassLogStreamer(func(chunk string) {
		mu.Lock()
		defer mu.Unlock()
		chunks = append(chunks, chunk)
	})
	for i := 0; i < 200; i++ {
		if _, err := ps.Write([]byte("x")); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	time.Sleep(320 * time.Millisecond)
	mu.Lock()
	burst := len(chunks)
	joined := strings.Join(chunks, "")
	mu.Unlock()
	if burst != 1 || joined != strings.Repeat("x", 200) {
		t.Fatalf("expected 1 coalesced chunk with all bytes, got %d chunks (%q)", burst, joined)
	}
	ps.Write([]byte("y"))
	ps.flush()
	mu.Lock()
	defer mu.Unlock()
	if len(chunks) != 2 || !strings.HasSuffix(strings.Join(chunks, ""), "y") {
		t.Fatalf("final flush did not drain the buffer, got %d chunks", len(chunks))
	}
}

// signalWriter records streamed stdout and signals the first time a marker
// appears, so tests can cancel mid-run.
type signalWriter struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	seen chan struct{}
	once sync.Once
}

func (w *signalWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.buf.Write(p)
	w.mu.Unlock()
	if bytes.Contains(p, []byte("started")) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}

func (w *signalWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// execBounded cancels gracefully: the process group gets SIGTERM (a trap
// runs, its output reaching both the sink and the error tail), and only a
// SIGTERM-ignoring descendant faces the group-wide SIGKILL backstop.
func TestExecBoundedGracefulCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-group signalling is unix-only")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "harness.sh")
	body := "#!/bin/sh\ntrap 'echo caught-term; exit 143' TERM\necho started\nwhile :; do sleep 0.1; done\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	sw := &signalWriter{seen: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := execBounded(ctx, "sh", []string{script}, dir, sw, nil)
		done <- result{out, err}
	}()
	select {
	case <-sw.seen:
	case <-time.After(10 * time.Second):
		t.Fatal("harness stdout never reached the sink while running")
	}
	cancel()
	select {
	case res := <-done:
		if res.err == nil {
			t.Fatal("expected a cancellation error")
		}
		msg := res.err.Error()
		if !strings.Contains(msg, "canceled") {
			t.Fatalf("expected a canceled cause, got %q", msg)
		}
		if !strings.Contains(msg, "caught-term") {
			t.Fatalf("SIGTERM trap did not run before the kill (error tail %q; streamed %q; captured out %q)", msg, sw.String(), res.out)
		}
		if !strings.Contains(sw.String(), "caught-term") {
			t.Fatalf("trap output never streamed to the sink: %q", sw.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("execBounded did not return after cancel")
	}
}

// execBounded pipes stdin to the child (QALAMIO-61 stdin delivery) while
// the streaming sink keeps working: a sh script reading stdin captures the
// prompt bytes exactly, and its stdout still reaches the sink.
func TestExecBoundedPipesStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fake harness")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "harness.sh")
	body := "#!/bin/sh\ncat > captured.txt\necho stdin-done\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	var sink bytes.Buffer
	out, err := execBounded(context.Background(), "sh", []string{script}, dir, &sink, strings.NewReader("STDIN-PAYLOAD"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "stdin-done") {
		t.Fatalf("stdout lost the marker: %q", out)
	}
	if sink.Len() == 0 || !strings.Contains(sink.String(), "stdin-done") {
		t.Fatalf("streaming sink lost the stdout: %q", sink.String())
	}
	got, err := os.ReadFile(filepath.Join(dir, "captured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "STDIN-PAYLOAD" {
		t.Fatalf("child stdin = %q, want the piped prompt", got)
	}
}

// Cancelling a pass whose child holds an open stdin pipe still lands the
// graceful SIGTERM path (the stdin copy never blocks the cancel).
func TestExecBoundedCancelWithOpenStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fake harness")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "harness.sh")
	body := "#!/bin/sh\ntrap 'echo caught-term; exit 143' TERM\necho started\nwhile :; do sleep 0.1; done\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	sw := &signalWriter{seen: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := execBounded(ctx, "sh", []string{script}, dir, sw, strings.NewReader("never-read"))
		done <- result{out, err}
	}()
	select {
	case <-sw.seen:
	case <-time.After(10 * time.Second):
		t.Fatal("harness stdout never reached the sink while running")
	}
	cancel()
	select {
	case res := <-done:
		if res.err == nil || !strings.Contains(res.err.Error(), "canceled") {
			t.Fatalf("expected a canceled cause, got %v", res.err)
		}
		if !strings.Contains(res.err.Error(), "caught-term") {
			t.Fatalf("SIGTERM trap did not run with an open stdin pipe: %v", res.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("execBounded did not return after cancel")
	}
}
