package main

// Binary contract tests: stdin in, exit reports out, sandbox layout
// enforced. Shape depth lives in the layergen tests; here the tool must
// resolve the real Bootstrap tree, accept rows, batch them, and refuse to
// write anywhere else.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohammed-io/letsreview/internal/sandbox"
)

// stageSandbox bootstraps a real sandbox tree. The tool never reads the
// staged manifest, so none is staged here.
func stageSandbox(t *testing.T) *sandbox.Sandbox {
	t.Helper()
	sb, err := sandbox.Bootstrap(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	return sb
}

func TestRunAppendsRowFromStdin(t *testing.T) {
	sb := stageSandbox(t)
	row := `{"__op":"add","kind":"correctness","title":"Lost update on the exit path"}` + "\n"
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--sandbox", sb.Dir}, strings.NewReader(row), &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "ok 1\n" {
		t.Fatalf("stdout = %q, want %q", stdout.String(), "ok 1\n")
	}
	raw, err := os.ReadFile(sb.ResultPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "\n") || !strings.Contains(string(raw), `"Lost update on the exit path"`) {
		t.Fatalf("result bytes = %q", raw)
	}
}

func TestRunAppendsBatchFromStdin(t *testing.T) {
	sb := stageSandbox(t)
	batch := "{\"__op\":\"add\",\"n\":1}\n{\"__op\":\"add\",\"n\":2}\n"
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--sandbox", sb.Dir}, strings.NewReader(batch), &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "ok 1-2 (2 rows)\n" {
		t.Fatalf("stdout = %q, want batch report", stdout.String())
	}
}

func TestRunRejectsBadRowWithNothingAppended(t *testing.T) {
	sb := stageSandbox(t)
	row := "not json\n"
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--sandbox", sb.Dir}, strings.NewReader(row), &stdout, &stderr); code == 0 {
		t.Fatal("bad row must exit non-zero")
	}
	if !strings.HasPrefix(stderr.String(), "error: ") {
		t.Fatalf("stderr = %q, want error prefix", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout must stay empty on failure, got %q", stdout.String())
	}
	if raw, err := os.ReadFile(sb.ResultPath); err != nil || len(raw) != 0 {
		t.Fatalf("rejected row must append nothing, got %q (err %v)", raw, err)
	}
}

func TestRunRefusesNonSandboxDir(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--sandbox", filepath.Join(dir, "missing")}, strings.NewReader(`{}`), &stdout, &stderr); code == 0 {
		t.Fatal("missing sandbox must fail")
	} else if !strings.Contains(stderr.String(), "not a directory") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}
