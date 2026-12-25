package layergen

// Shared fake-harness support for WAL-transport tests: fake runners that
// impersonate a WAL-capable harness append the fixture's rows to the run's
// result file, discovered from the staged @inputs paths in the prompt —
// the same way a real fileRef agent resolves them.

import (
	"context"
	"os"
	"regexp"
	"strings"
)

// walRunDirRe extracts the staged run directory from a prompt's absolute
// @inputs reference.
var walRunDirRe = regexp.MustCompile(`(/[^\s@]+)/inputs/[A-Za-z0-9_.\-]+`)

// walRunDirFromPrompt returns the staged run dir a fileRef agent would
// resolve from the prompt, or "".
func walRunDirFromPrompt(prompt string) string {
	m := walRunDirRe.FindStringSubmatch(prompt)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// cannedWALRowsFor renders the fixture's rows for one pass: valid grouping
// (file-1), describe prose, security/review candidates (e-1), and a layer-1
// diagram — the same content the canned stdout documents carry. Row ids
// follow the per-pass conventions the prompts teach.
func cannedWALRowsFor(pass PassName) string {
	base := strings.Split(string(pass), "-")[0]
	switch base {
	case "layers":
		return "{\"__op\":\"add\",\"id\":\"file-1\",\"row\":\"grouping\",\"fileId\":\"file-1\",\"layerTitle\":\"Add new file content\",\"layerDescription\":\"Adds new.txt with two lines.\",\"summary\":\"Adds the file.\"}\n" +
			"{\"__op\":\"add\",\"id\":\"summary\",\"row\":\"grouping-summary\",\"summary\":\"Adds new.txt with two lines.\"}\n"
	case "describe":
		return "{\"__op\":\"add\",\"id\":\"describe:file-1\",\"row\":\"describe\",\"fileId\":\"file-1\",\"summary\":\"Adds the new file.\",\"summaries\":[{\"lines\":[1,2],\"severity\":\"low\",\"text\":\"Adds two lines.\"}]}\n" +
			"{\"__op\":\"add\",\"id\":\"describe:summary\",\"row\":\"describe-summary\",\"summary\":\"Adds new.txt with two lines. Nothing risky in this change.\"}\n"
	case "security":
		return "{\"__op\":\"add\",\"id\":\"sec-1\",\"kind\":\"security\",\"severity\":\"major\",\"confidence\":\"high\",\"title\":\"Unvalidated path join\",\"detail\":\"e.g. when the caller supplies a relative path, the join escapes the base directory, so a traversal writes outside the intended folder. Fix: reject paths containing .. before joining.\",\"primaryEvidence\":\"e-1\",\"preconditions\":[\"attacker controls the path argument\"],\"remediation\":\"Validate the joined path stays within the base directory.\",\"verification\":\"Request a traversal path; the write must be rejected.\"}\n"
	case "review":
		return "{\"__op\":\"add\",\"id\":\"rev-1\",\"kind\":\"correctness\",\"severity\":\"major\",\"confidence\":\"high\",\"title\":\"Dropped write loses the update\",\"detail\":\"e.g. when the caller writes line 2 twice, the second write is dropped because the buffer is not flushed, so the reader sees the old value. Fix: flush before returning.\",\"primaryEvidence\":\"e-1\",\"primaryLine\":1,\"verification\":\"Write twice and read back; the second value must win.\"}\n"
	case "diagrams":
		return "{\"__op\":\"add\",\"id\":\"layer-1\",\"row\":\"diagram\",\"layerId\":1,\"diagrams\":[{\"title\":\"Write flow\",\"participants\":[\"Client\",\"Storage\"],\"messages\":[{\"from\":0,\"to\":1,\"label\":\"Write the file\"}]}]}\n"
	default:
		// Unknown pass namespaces contribute nothing: with the strict-
		// empty marker gone there is no generic row to stage.
		return ""
	}
}

// appendCannedWALRows writes the fixture rows for pass into the run's
// result file, resolved from the prompt. Falls back to the newest
// letsreview-run-* sandbox in TMPDIR for prompts whose payloads rode
// inline (no absolute @inputs reference). No-op when nothing resolves.
func appendCannedWALRows(pass PassName, prompt string) {
	dir := walRunDirFromPrompt(prompt)
	if dir == "" {
		dir = newestRunSandbox()
	}
	if dir == "" {
		return
	}
	f, err := os.OpenFile(dir+"/output/result.jsonl", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	f.WriteString(cannedWALRowsFor(pass))
}

// newestRunSandbox returns the most recently modified letsreview-run-*
// directory under TMPDIR that carries an inputs/manifest.json, or "".
func newestRunSandbox() string {
	tmp := os.TempDir()
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return ""
	}
	best, bestMod := "", int64(0)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "letsreview-run-") || !e.IsDir() {
			continue
		}
		dir := tmp + string(os.PathSeparator) + e.Name()
		st, err := os.Stat(dir + "/inputs/manifest.json")
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if mod := st.ModTime().UnixNano(); mod > bestMod {
			best, bestMod = dir, mod
		}
	}
	return best
}

// capableFakeRunner is a test double that impersonates a live WAL-capable
// harness (fileRef agy): it records prompts, appends the pass's fixture
// rows to the run WAL, and answers stdout with a non-JSON marker so a
// test fails loudly if any code path tries to parse it.
type capableFakeRunner struct {
	prompts []string
	pass    PassName
}

func (r *capableFakeRunner) Run(_ context.Context, prompt string) (string, error) {
	r.prompts = append(r.prompts, prompt)
	appendCannedWALRows(r.pass, prompt)
	return "definitely not json", nil
}

func (r *capableFakeRunner) unwrap() AgentRunner { return RunnerConfig{Bin: "agy"} }
