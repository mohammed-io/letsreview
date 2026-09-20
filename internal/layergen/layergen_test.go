package layergen

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const cannedLayers = "Some preamble from the agent.\n\n" +
	"```json\n" +
	`{"layers":[{"id":1,"title":"Real layer","description":"d","files":[{"path":"src/a.ts","status":"modified","added":2,"deleted":1,"summary":"s"}]}],` +
	`"overview":{"totals":{"files":1,"added":2,"removed":1},"summary":{"whatChanged":"w","whyItMatters":"r","risk":"Low risk"}}}` +
	"\n```\n\nTrailing chatter."

const cannedFindings = "```json\n" + `{
 "findings":[{"id":"F1","severity":"major","file":"src/a.ts","line":2,"title":"t","detail":"d","status":"Observed","labels":["Correctness"],"layerId":1}],
 "security":{"concerns":[],"blast":{"stats":[{"label":"Changed","count":1}],"nodes":[],"edges":[]}},
 "diagrams":[{"layerId":1,"diagrams":[{"title":"Flow","participants":["A","B"],"messages":[{"from":0,"to":1,"label":"send"}]}]}]
}` + "\n```\n"

// fakeAgent writes a shell script that prints canned JSON — the layering
// prompt contains "change-stack architect", the findings prompt does not —
// so the runner exercises the real exec path without the network.
func fakeAgent(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake agent script is unix-only")
	}
	path := filepath.Join(t.TempDir(), "fake-agent.sh")
	script := "#!/bin/sh\n" +
		"if printf '%s' \"$*\" | grep -q 'change-stack architect'; then\n" +
		"  cat <<'LAYERS'\n" + cannedLayers + "\nLAYERS\n" +
		"else\n" +
		"  cat <<'FIND'\n" + cannedFindings + "\nFIND\n" +
		"fi\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// gitRepoWithChanges makes a tiny repo with a committed file and an
// untracked file so the working-tree diff is non-empty.
func gitRepoWithChanges(t *testing.T) string {
	t.Helper()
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
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestExtractJSONPrefersFencedBlock(t *testing.T) {
	obj, err := extractJSON(cannedLayers)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(obj), "\"Real layer\"") {
		t.Fatalf("unexpected object: %s", obj)
	}
	if _, err := extractJSON("the agent said nothing useful"); err == nil {
		t.Fatal("expected error for output without JSON")
	}
}

func TestRunnerArgsMatchPipelineShapes(t *testing.T) {
	agy := RunnerConfig{Bin: "agy", Model: "m1", DiffPath: "/tmp/x/d.diff", Timeout: 30 << 20}.withDefaults()
	args := agy.argsFor("PROMPT")
	for _, want := range []string{"-p", "PROMPT", "--model", "m1", "--add-dir", "/tmp/x", "--dangerously-skip-permissions"} {
		if !containsArg(args, want) {
			t.Fatalf("agy args missing %q: %v", want, args)
		}
	}

	oc := RunnerConfig{Bin: "opencode2", Model: "m2", DiffPath: "/tmp/x/d.diff"}.withDefaults()
	args = oc.argsFor("PROMPT")
	if !containsArg(args, "run") || !containsArg(args, "-f") || args[len(args)-1] != "PROMPT" {
		t.Fatalf("unexpected opencode args: %v", args)
	}
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func TestGenerateWritesValidArtifacts(t *testing.T) {
	repo := gitRepoWithChanges(t)
	bin := fakeAgent(t)

	out := filepath.Join(t.TempDir(), "out")
	res, err := Generate(context.Background(), Options{
		RepoPath: repo,
		OutDir:   out,
		Bin:      bin,
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	layersRaw, err := os.ReadFile(res.LayersPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(layersRaw), "\"Real layer\"") {
		t.Fatalf("layers artifact malformed: %s", layersRaw)
	}
	findingsRaw, err := os.ReadFile(res.FindingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(findingsRaw), "\"F1\"") {
		t.Fatalf("findings artifact malformed: %s", findingsRaw)
	}
	if _, err := os.Stat(filepath.Join(out, "layers-output.json")); err != nil {
		t.Fatalf("expected canonical artifact names in out dir: %v", err)
	}
}
