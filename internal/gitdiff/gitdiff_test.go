package gitdiff

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseUnifiedReportsFilesHunksAndLineStats(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/main.go b/main.go",
		"index 1111111..2222222 100644",
		"--- a/main.go",
		"+++ b/main.go",
		"@@ -1,3 +1,4 @@",
		" package main",
		"-func old() {}",
		"+func newThing() {}",
		"+const ready = true",
		" func keep() {}",
		"",
	}, "\n")

	files := ParseUnified(diff)
	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}

	file := files[0]
	if file.Path != "main.go" {
		t.Fatalf("expected path main.go, got %q", file.Path)
	}
	if file.Additions != 2 || file.Deletions != 1 {
		t.Fatalf("expected +2 -1, got +%d -%d", file.Additions, file.Deletions)
	}
	if len(file.Hunks) != 1 {
		t.Fatalf("expected 1 hunk, got %d", len(file.Hunks))
	}
	if file.Hunks[0].Lines[1].Kind != "del" || file.Hunks[0].Lines[1].OldNumber != 2 {
		t.Fatalf("expected deleted old line 2, got %#v", file.Hunks[0].Lines[1])
	}
	if file.Hunks[0].Lines[2].Kind != "add" || file.Hunks[0].Lines[2].NewNumber != 2 {
		t.Fatalf("expected added new line 2, got %#v", file.Hunks[0].Lines[2])
	}
}

func TestSelectionStatsCountsLineKinds(t *testing.T) {
	files := []File{
		{
			Path: "main.go",
			Hunks: []Hunk{
				{Lines: []Line{
					{Kind: "ctx", NewNumber: 21, OldNumber: 21, Text: "func keep() {}"},
					{Kind: "del", OldNumber: 22, Text: "return false"},
					{Kind: "add", NewNumber: 22, Text: "return true"},
					{Kind: "add", NewNumber: 23, Text: "return ready"},
				}},
			},
		},
	}

	added, removed, context := SelectionStats(files, "main.go", 22, 23)
	if added != 2 || removed != 1 || context != 0 {
		t.Fatalf("expected 2 added, 1 removed, 0 context; got +%d -%d ctx%d", added, removed, context)
	}
}

func TestDiffArgsDefaultToGitHubLikeContext(t *testing.T) {
	args, err := diffArgs(Request{Mode: ModeWorking})
	if err != nil {
		t.Fatalf("diff args: %v", err)
	}
	if !contains(args, "--unified=3") {
		t.Fatalf("expected GitHub-like default context, got %#v", args)
	}
}

func TestDiffArgsHonorCustomContextWithLimit(t *testing.T) {
	args, err := diffArgs(Request{Mode: ModeStaged, ContextLines: 20})
	if err != nil {
		t.Fatalf("diff args: %v", err)
	}
	if !contains(args, "--unified=20") {
		t.Fatalf("expected custom context, got %#v", args)
	}

	args, err = diffArgs(Request{Mode: ModeWorking, ContextLines: 500})
	if err != nil {
		t.Fatalf("diff args: %v", err)
	}
	if !contains(args, "--unified=200") {
		t.Fatalf("expected capped context, got %#v", args)
	}
}

func contains(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func TestRawWorkingModeIncludesUntrackedFiles(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "base")

	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skip.bin"), []byte("bin\x00ary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ignored.log"), []byte("nope\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	raw, err := Raw(context.Background(), Request{RepoPath: dir, Mode: ModeWorking})
	if err != nil {
		t.Fatal(err)
	}
	files := ParseUnified(raw)

	byPath := map[string]File{}
	for _, f := range files {
		byPath[f.Path] = f
	}

	added, ok := byPath["new.txt"]
	if !ok || added.Status != "added" || added.Additions != 2 {
		t.Fatalf("expected untracked new.txt as added file with +2, got %#v", added)
	}
	if _, ok := byPath["skip.bin"]; ok {
		t.Fatal("binary untracked file should be skipped")
	}
	if _, ok := byPath["ignored.log"]; ok {
		t.Fatal("gitignored file should be skipped")
	}
	if _, ok := byPath[".gitignore"]; ok {
		t.Fatal("committed .gitignore is unchanged and should not appear")
	}
}

func TestRawWorkingModeSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "base")

	// An untracked symlink pointing at a "secret" outside the repo must not
	// be followed into the diff.
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("topsecret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "evil")); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}

	raw, err := Raw(context.Background(), Request{RepoPath: dir, Mode: ModeWorking})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "topsecret") {
		t.Fatal("symlinked file contents leaked into the diff")
	}
	for _, f := range ParseUnified(raw) {
		if f.Path == "evil" {
			t.Fatal("untracked symlink should be skipped, not rendered")
		}
	}
}

func TestParseUnifiedNoPhantomTrailingContext(t *testing.T) {
	// The split artifact after the trailing newline must not become a
	// phantom context line on the last hunk: it fabricated an extra
	// anchor (and row) beyond the hunk's stated range.
	files := ParseUnified("diff --git a/old.go b/old.go\ndeleted file mode 100644\n--- a/old.go\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-a\n-b\n")
	if len(files) != 1 || len(files[0].Hunks) != 1 {
		t.Fatalf("unexpected parse: %+v", files)
	}
	lines := files[0].Hunks[0].Lines
	if len(lines) != 2 {
		t.Fatalf("phantom trailing context line: %+v", lines)
	}
	if files[0].Deletions != 2 {
		t.Fatalf("deletions = %d, want 2", files[0].Deletions)
	}
}
