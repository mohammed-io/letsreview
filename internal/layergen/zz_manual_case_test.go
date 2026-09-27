package layergen

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

// Temporary diagnostic: render a manual-run case (describe + security +
// review prompts with their staged payloads) from a completed run's data.
func TestZZManualCase(t *testing.T) {
	dir := os.Getenv("LR_DIAG_DIR")
	run := os.Getenv("LR_DIAG_RUN")
	out := os.Getenv("LR_DIAG_OUT")
	if dir == "" || run == "" || out == "" {
		t.Skip("LR_DIAG_* unset")
	}
	rd := dir + "/runs/" + run
	raw, err := os.ReadFile(rd + "/review.diff")
	if err != nil {
		t.Fatal(err)
	}
	mraw, err := os.ReadFile(rd + "/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m DiffManifest
	if err := json.Unmarshal(mraw, &m); err != nil {
		t.Fatal(err)
	}
	lraw, err := os.ReadFile(dir + "/layers-output.json")
	if err != nil {
		t.Fatal(err)
	}
	hydrated, err := changestack.LoadLayersJSONReader(string(lraw))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(out, "inputs"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Describe: inline prompt with @inputs ref + context payload.
	ctx := describeContextJSON(string(raw), m, hydrated)
	prompt := renderPrompt(describePrompt, map[string]string{
		"__DESCRIBE_CONTEXT__": "@inputs/describe-context.json",
	})
	prompt += fileRefNotice
	writeCase(t, out, "describe.prompt.txt", prompt)
	writeCase(t, out, "inputs/describe-context.json", string(ctx))
	t.Logf("describe: inline %d bytes, context %d bytes", len(prompt), len(ctx))

	// One staged payload set per pass: the full bounded diff plus the
	// complete evidence table.
	p := &Pipeline{opts: Options{}}
	st, reviewCtx, _, err := p.stageInputsFromRaw(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()
	t.Logf("staged diff %d bytes, %d files", len(st.DiffText), len(reviewCtx.Files))
	type passTmpl struct {
		name, tmpl string
	}
	for _, pt := range []passTmpl{{"security", securityPrompt}, {"review", reviewPrompt}} {
		rp := renderPrompt(pt.tmpl, map[string]string{
			"__DIFF_CONTENT__":   fmt.Sprintf("@inputs/%s.diff", pt.name),
			"__EVIDENCE_TABLE__": fmt.Sprintf("@inputs/%s.evidence.md", pt.name),
			"__LAYERS_CONTEXT__": "(manual case: grouping not run — no layers)",
		})
		rp += fileRefNotice
		writeCase(t, out, pt.name+".prompt.txt", rp)
		writeCase(t, out, fmt.Sprintf("inputs/%s.diff", pt.name), st.DiffText)
		writeCase(t, out, fmt.Sprintf("inputs/%s.evidence.md", pt.name), evidenceTable(reviewCtx.Files))
		t.Logf("%s: inline %d bytes", pt.name, len(rp))
	}
}

func writeCase(t *testing.T, out, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(out, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
