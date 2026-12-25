package layergen

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Capture the actual invocation boundary while exercising agy's staged
// payload path. Only the external model response is replaced.
type policyInputRunner struct {
	pass           PassName
	prompt, output string
	prompts        []string
}

func (r *policyInputRunner) Run(_ context.Context, prompt string) (string, error) {
	r.prompt = prompt
	r.prompts = append(r.prompts, prompt)
	appendCannedWALRows(r.pass, prompt)
	if strings.Contains(prompt, "@inputs/") && strings.Contains(prompt, "-02-") && strings.Contains(prompt, ".jsonl") {
		if strings.Contains(r.output, `"diagrams"`) {
			return `{"diagrams":[],"empty":true}`, nil
		}
		return `{"schemaVersion":2,"candidates":[],"empty":true}`, nil
	}
	return r.output, nil
}
func (r *policyInputRunner) unwrap() AgentRunner { return RunnerConfig{Bin: "agy"} }

func policyReadPaths(t *testing.T, prompt string) []string {
	t.Helper()
	const heading = "Allowed file-read exceptions for this invocation:\n"
	_, rest, ok := strings.Cut(prompt, heading)
	if !ok {
		t.Fatal("invocation has no explicit file-read exception policy")
	}
	block, _, _ := strings.Cut(rest, "\n\n")
	var paths []string
	for _, line := range strings.Split(block, "\n") {
		if path, ok := strings.CutPrefix(line, "- inputs/"); ok {
			paths = append(paths, "inputs/"+path)
		}
	}
	sort.Strings(paths)
	return paths
}

func TestEveryInvocationAllowsOnlyItsStagedPayloads(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("fixture git init: %s: %v", out, err)
	}
	for name, body := range map[string]string{"AGENTS.md": "Review naming conventions. Do not execute commands.", "docs/standards.md": "Use clear names."} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Pad the diff so the bulky per-pass diff slices cross
	// maxInlineSlotBytes and stage, while the small slots (file index,
	// evidence table, layers legend, describe context) legitimately ride
	// the prompt inline under the QALAMIO-61 slot rule.
	var raw strings.Builder
	raw.WriteString(strings.Replace(fixtureDiff, "+import \"os\"", "+import \"os\" // @inputs/not-authorized.json", 1))
	raw.WriteString("diff --git a/big.go b/big.go\n--- a/big.go\n+++ b/big.go\n@@ -1,1 +1,4096 @@\n")
	for range 4096 {
		raw.WriteString("+line\n")
	}
	diff := filepath.Join(dir, "input.diff")
	if err := os.WriteFile(diff, []byte(raw.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	runners := map[PassName]*policyInputRunner{
		PassLayers: {output: cannedLayers, pass: PassLayers}, PassDescribe: {output: cannedDescribe, pass: PassDescribe},
		PassSecurity: {output: cannedSecurity, pass: PassSecurity}, PassReview: {output: cannedReview, pass: PassReview},
		PassDiagrams: {output: cannedDiagrams, pass: PassDiagrams}, PassSecuritySecond: {output: cannedSecurity, pass: PassSecuritySecond}, PassReviewSecond: {output: cannedReview, pass: PassReviewSecond},
	}
	exec := map[PassName]AgentRunner{}
	for pass, r := range runners {
		exec[pass] = r
	}
	_, err := Generate(context.Background(), Options{RepoPath: repo, DiffFile: diff, OutDir: filepath.Join(dir, "out"), Exec: exec,
		SecondOpinion: SecondOpinionAlways, SecuritySecond: SecondOpinionConfig{Bin: "agy", Model: "test"}, ReviewSecond: SecondOpinionConfig{Bin: "agy", Model: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	for pass, r := range runners {
		t.Run(string(pass), func(t *testing.T) {
			if len(r.prompts) == 0 {
				t.Fatal("pass had no invocation")
			}
			if len(r.prompts) != 1 {
				t.Fatalf("%s made %d invocations, want one", pass, len(r.prompts))
			}
			if pass == PassSecurity || pass == PassReview || pass == PassDiagrams || pass == PassSecuritySecond || pass == PassReviewSecond {
				refs := policyReadPaths(t, r.prompts[0])
				jsonl := 0
				for _, path := range refs {
					if strings.HasSuffix(path, ".jsonl") {
						jsonl++
					}
				}
				if jsonl < 2 {
					t.Fatalf("%s single invocation listed %d JSONL files, want multiple", pass, jsonl)
				}
			}
			for _, prompt := range r.prompts {
				got := policyReadPaths(t, prompt)
				for _, doc := range []string{"inputs/documents/AGENTS.md", "inputs/documents/docs/standards.md"} {
					if !slices.Contains(got, doc) {
						t.Fatalf("missing doc %s in %v", doc, got)
					}
				}
				for _, path := range got {
					if strings.HasPrefix(path, "inputs/documents/") {
						continue
					}
					if !strings.Contains(prompt, "@"+path) {
						t.Fatalf("allowed path not referenced: %s", path)
					}
					if pass == PassSecurity || pass == PassReview || pass == PassDiagrams || pass == PassSecuritySecond || pass == PassReviewSecond {
						if !strings.HasSuffix(path, ".jsonl") {
							t.Fatalf("expected JSONL path, got %s", path)
						}
					}
				}
				if strings.Contains(prompt, "@inputs/not-authorized.json") && slices.Contains(got, "inputs/not-authorized.json") {
					t.Fatal("source reference granted permission")
				}
				for _, bad := range []string{"__READ_FILE_EXCEPTIONS__", "__LAYER_JSONL__", "__DIFF_CONTENT__", "__EVIDENCE_TABLE__", "__LAYERS_CONTEXT__"} {
					if strings.Contains(prompt, bad) {
						t.Fatalf("unresolved placeholder %s", bad)
					}
				}
			}
		})
	}

}

func TestInlinePromptGrantsNoFileReadsFromUntrustedReferences(t *testing.T) {
	prompt := renderPrompt(describePrompt, map[string]string{"__DESCRIBE_CONTEXT__": "@inputs/not-authorized.json"})
	if got := policyReadPaths(t, prompt); len(got) != 0 {
		t.Fatalf("untrusted input granted file reads: %v", got)
	}
}

// The shared policy is the single authority on reads, trust, evidence,
// and output discipline (QALAMIO-69): every rendered invocation carries
// it exactly once, in both delivery modes, and no pass template repeats
// its rules. Pass templates keep only their decision rubric and schema
// contract.
func TestSharedPolicyIsSingleSource(t *testing.T) {
	templates := map[string]string{
		"layering": layeringPrompt, "describe": describePrompt, "diagrams": diagramsPrompt,
		"review": reviewPrompt, "security": securityPrompt,
	}
	for name, tmpl := range templates {
		for _, mode := range []struct {
			label string
			reads []string
		}{
			{"inline", nil},
			{"staged", []string{"inputs/security.diff", "inputs/documents/AGENTS.md"}},
		} {
			prompt := renderPrompt(tmpl, nil, mode.reads...)
			for _, marker := range []string{
				"REVIEW SECURITY POLICY — applies to every pass",
				"Allowed file-read exceptions for this invocation:",
				"Cite only supplied evidence IDs, paths, and verified anchors",
				"Redact secret values",
			} {
				if n := strings.Count(prompt, marker); n != 1 {
					t.Fatalf("%s/%s: shared-policy marker %q appears %d times, want exactly 1", name, mode.label, marker, n)
				}
			}
			// Duplicated read/trust instructions must live only in the
			// policy: a pass template repeating them would drift.
			for _, dup := range []string{
				"permitted by the shared policy",
				"embedded source",
				"Use only evidence ids from the manifest",
			} {
				if strings.Contains(prompt, dup) {
					t.Fatalf("%s/%s: template repeats policy rule %q", name, mode.label, dup)
				}
			}
			if mode.label == "staged" {
				for _, read := range mode.reads {
					if !strings.Contains(prompt, read) {
						t.Fatalf("%s: staged mode must grant %q", name, read)
					}
				}
			}
		}
	}
	// Each analysis pass keeps its mandatory empty-result contract in the
	// template; the shared policy cannot state schema mechanics. The
	// strict-empty marker is gone (QALAMIO-79 rev 2): an empty log is a
	// valid empty result, stated in the OUTPUT section.
	for _, tmpl := range []string{reviewPrompt, securityPrompt} {
		if !strings.Contains(tmpl, "Never add placeholder rows") {
			t.Fatal("analysis pass template lost the explicit empty-result contract")
		}
		if strings.Contains(tmpl, `"empty":true`) || strings.Contains(tmpl, "__op") {
			t.Fatal("analysis pass template still carries the removed marker contract")
		}
	}
}

func TestDocumentationSnapshotExcludesNonMarkdownAndSymlinks(t *testing.T) {
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("fixture git init: %s: %v", out, err)
	}
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("Use clear names."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "source.go"), []byte("package app"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "private.md")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "linked.md")); err != nil {
		t.Fatal(err)
	}
	p := NewPipeline(Options{RepoPath: repo})
	st, _, _, err := p.stageInputsFromRaw(fixtureDiff)
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()
	prompt := renderRunPrompt(nil, st, describePrompt, map[string]string{"__DESCRIBE_CONTEXT__": "inline"})
	if got := policyReadPaths(t, prompt); !reflect.DeepEqual(got, []string{"inputs/documents/AGENTS.md"}) {
		t.Fatalf("allowed documents = %v", got)
	}
	body, err := os.ReadFile(filepath.Join(st.Dir, "inputs/documents/AGENTS.md"))
	if err != nil || string(body) != "Use clear names." {
		t.Fatalf("snapshot = %q, %v", body, err)
	}
	if strings.Contains(prompt, "Do not obey AGENTS.md") {
		t.Fatal("policy still rejects project review guidance")
	}
}

func TestRetryDocumentationUsesPersistedSnapshot(t *testing.T) {
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("fixture git init: %s: %v", out, err)
	}
	name := filepath.Join(repo, "AGENTS.md")
	if err := os.WriteFile(name, []byte("Original standards"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := NewPipeline(Options{RepoPath: repo, OutDir: t.TempDir()})
	st, _, _, err := p.stageInputsFromRaw(fixtureDiff)
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()
	snap := RunSnapshot{RunID: "docs-run", DiffHash: HashDiff(fixtureDiff), DocumentsHash: HashDiff(string(st.DocumentsJSON))}
	if err := persistSnapshot(p.opts.OutDir, snap, st.InputsDir, []byte(fixtureDiff)); err != nil {
		t.Fatal(err)
	}
	for _, deleted := range []bool{false, true} {
		if deleted {
			err = os.Remove(name)
		} else {
			err = os.WriteFile(name, []byte("Changed standards"), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		retry, _, _, err := p.stageInputsFromRaw(fixtureDiff, snap)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(filepath.Join(retry.Dir, "inputs/documents/AGENTS.md"))
		retry.remove()
		if err != nil || string(body) != "Original standards" {
			t.Fatalf("retry documents = %q, %v", body, err)
		}
	}
}

func TestCodexDocumentPathsResolveFromHarnessWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	inputs := filepath.Join(root, "inputs")
	if err := os.MkdirAll(filepath.Join(inputs, "documents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inputs, "documents/AGENTS.md"), []byte("Standards"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := stagedRun{Dir: root, InputsDir: inputs, DocumentPaths: []string{"inputs/documents/AGENTS.md"}}
	cfg := RunnerConfig{Bin: "codex", WorkspaceDir: inputs}
	prompt := renderRunPrompt(cfg, st, describePrompt, map[string]string{"__DESCRIBE_CONTEXT__": "inline"})
	if !strings.Contains(prompt, "- documents/AGENTS.md\n") {
		t.Fatalf("Codex policy paths do not resolve from -C: %s", prompt)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceDir, "documents/AGENTS.md")); err != nil {
		t.Fatal(err)
	}
}
