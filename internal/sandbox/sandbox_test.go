package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootstrapCreatesDirsAndEmptyResult(t *testing.T) {
	sb, err := Bootstrap(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	for _, dir := range []string{sb.Dir, sb.InputsDir, sb.OutputDir} {
		st, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !st.IsDir() {
			t.Fatalf("%s is not a directory", dir)
		}
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("%s perms = %o, want 0700", dir, st.Mode().Perm())
		}
	}
	if sb.ResultPath != filepath.Join(sb.OutputDir, ResultFilename) {
		t.Fatalf("ResultPath = %q, want output/%s", sb.ResultPath, ResultFilename)
	}
	raw, err := os.ReadFile(sb.ResultPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 0 {
		t.Fatalf("result file must start empty, got %d bytes", len(raw))
	}
	st, err := os.Stat(sb.ResultPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("result file perms = %o, want 0600", st.Mode().Perm())
	}
	if !WithinPath(sb.Dir, sb.InputsDir) || !WithinPath(sb.Dir, sb.OutputDir) || !WithinPath(sb.Dir, sb.ResultPath) {
		t.Fatal("inputs/output/result must live under the run dir")
	}
}

func TestBootstrapStagesInputs(t *testing.T) {
	sb, err := Bootstrap(map[string][]byte{
		"review.diff":   []byte("diff --git"),
		"manifest.json": []byte(`{"files":[]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	for name, want := range map[string]string{
		"review.diff":   "diff --git",
		"manifest.json": `{"files":[]}`,
	} {
		raw, err := os.ReadFile(filepath.Join(sb.InputsDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != want {
			t.Fatalf("%s content = %q, want %q", name, raw, want)
		}
		st, err := os.Stat(filepath.Join(sb.InputsDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("%s perms = %o, want 0600", name, st.Mode().Perm())
		}
	}
	// The result file is still pre-created empty alongside staged inputs.
	if raw, err := os.ReadFile(sb.ResultPath); err != nil || len(raw) != 0 {
		t.Fatalf("result file must exist empty, got %d bytes, err %v", len(raw), err)
	}
}

func TestBootstrapRejectsTraversalNames(t *testing.T) {
	bad := []string{"../escape", "a/b", "sub/../ok", "..", ".", ""}
	for _, name := range bad {
		sb, err := Bootstrap(map[string][]byte{name: []byte("x")})
		if err == nil {
			sb.Close()
			t.Fatalf("Bootstrap(%q) should be rejected", name)
		}
	}
}

func TestBootstrapRejectsControlCharacterNames(t *testing.T) {
	for _, name := range []string{"bad\x1b[31m.name", "over\x00null", "bidi‮.diff", "bidi\u202d.diff"} {
		sb, err := Bootstrap(map[string][]byte{name: []byte("x")})
		if err == nil {
			sb.Close()
			t.Fatalf("Bootstrap(%q) should reject control characters", name)
		}
	}
}

func TestStageFilePermissionsAndContainment(t *testing.T) {
	dir := t.TempDir()
	path, err := StageFile(dir, "review.diff", []byte("diff --git"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("staged file perms = %o, want 0600", st.Mode().Perm())
	}

	bad := []string{"../escape", "a/b", "sub/../ok", "..", ".", ""}
	for _, name := range bad {
		if _, err := StageFile(dir, name, nil); err == nil {
			t.Fatalf("StageFile(%q) should be rejected", name)
		}
	}
	for _, name := range []string{"bad\x1b[31m.name", "over\x00null", "bidi‮.diff"} {
		if _, err := StageFile(dir, name, nil); err == nil {
			t.Fatalf("StageFile(%q) should reject control characters", name)
		}
	}
}

func TestStageInputLandsInsideInputs(t *testing.T) {
	sb, err := Bootstrap(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	path, err := sb.StageInput("file-index.json", []byte("[]"))
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(sb.InputsDir, "file-index.json") {
		t.Fatalf("StageInput path = %q", path)
	}
	if _, err := sb.StageInput("../escape.json", []byte("x")); err == nil {
		t.Fatal("traversal name must fail")
	}
}

func TestCloseRemovesRunDir(t *testing.T) {
	sb, err := Bootstrap(nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := sb.Dir
	if err := sb.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("run dir %s must be removed, stat err = %v", dir, err)
	}
}

func TestWithinPath(t *testing.T) {
	root := string(filepath.Separator) + "tmp" + string(filepath.Separator) + "run"
	if !WithinPath(root, root) {
		t.Fatal("root should contain itself")
	}
	if !WithinPath(root, filepath.Join(root, "inputs", "review.diff")) {
		t.Fatal("child should be contained")
	}
	for _, escape := range []string{
		string(filepath.Separator) + "tmp" + string(filepath.Separator) + "run-escape",
		string(filepath.Separator) + "tmp" + string(filepath.Separator) + "runx",
	} {
		if WithinPath(root, escape) {
			t.Fatalf("%s must not be contained in %s", escape, root)
		}
	}
}

func TestRejectControlChars(t *testing.T) {
	for _, ok := range []string{"review.diff", "manifest.json", "prompt-layers.txt"} {
		if err := RejectControlChars(ok); err != nil {
			t.Fatalf("RejectControlChars(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"a\x00b", "a\x1bb", "a\x7fb", "a‮b", "a\u202db"} {
		if err := RejectControlChars(bad); err == nil {
			t.Fatalf("RejectControlChars(%q) should fail", bad)
		} else if !strings.Contains(err.Error(), "control characters") {
			t.Fatalf("error must name control characters, got: %v", err)
		}
	}
}
