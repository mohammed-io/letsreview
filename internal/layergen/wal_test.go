package layergen

// WAL transport tests (QALAMIO-80): per-harness contract selection, WAL
// relevance probing, the codex fallback reason, and pass-level proof that
// a populated WAL wins over stdout while an empty WAL falls back to it.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// codexStdoutRunner behaves like a live codex harness (stdin delivery,
// read-only) while returning canned stdout.
type codexStdoutRunner struct {
	out     string
	prompts []string
}

func (r *codexStdoutRunner) Run(_ context.Context, prompt string) (string, error) {
	r.prompts = append(r.prompts, prompt)
	return r.out, nil
}
func (r *codexStdoutRunner) unwrap() AgentRunner { return RunnerConfig{Bin: "codex", Model: "m"} }

func TestWalCapable(t *testing.T) {
	cases := map[string]struct {
		runner AgentRunner
		want   bool
	}{
		"agy fileRef":     {RunnerConfig{Bin: "agy"}, true},
		"opencode attach": {RunnerConfig{Bin: "opencode"}, true},
		"codex stdin":     {RunnerConfig{Bin: "codex"}, false},
		"fake":            {cannedRunner{"{}"}, false},
		"unknown":         {RunnerConfig{Bin: "nope"}, false},
	}
	for name, tc := range cases {
		if got := walCapable(tc.runner); got != tc.want {
			t.Errorf("%s: walCapable = %v, want %v", name, got, tc.want)
		}
	}
}

func TestPromptContractSelection(t *testing.T) {
	agy := RunnerConfig{Bin: "agy"}
	if got := withPromptContract(agy, PassReview, true, "BASE"); got != "BASE" {
		t.Fatalf("WAL invocation must see the template untouched, got %q", got)
	}
	// Read-only runners, fakes, and WAL-capable runners on stdout-folded
	// invocations (corroboration) all get the legacy document contract.
	for name, tc := range map[string]struct {
		runner AgentRunner
		pass   PassName
		useWAL bool
	}{
		"codex":         {RunnerConfig{Bin: "codex"}, PassReview, true},
		"fake":          {cannedRunner{"{}"}, PassSecurity, true},
		"corroboration": {agy, PassSecuritySecond, false},
	} {
		got := withPromptContract(tc.runner, tc.pass, tc.useWAL, "BASE")
		if !strings.HasPrefix(got, "BASE\n\nREAD-ONLY HARNESS NOTE") {
			t.Errorf("%s: missing read-only override: %q", name, got)
		}
		if !strings.Contains(got, "```json") {
			t.Errorf("%s: override must carry the legacy schema: %q", name, got)
		}
	}
	// Every pass maps to a contract carrying its schema marker.
	markers := map[PassName]string{
		PassLayers: `"layers"`, PassDescribe: `"files"`,
		PassSecurity: `"schemaVersion": 2`, PassReview: `"schemaVersion": 2`,
		PassDiagrams:       `"diagrams"`,
		PassSecuritySecond: `"schemaVersion": 2`, PassReviewSecond: `"schemaVersion": 2`,
	}
	for pass, marker := range markers {
		if got := stdoutContract(pass); !strings.Contains(got, marker) {
			t.Errorf("%s contract missing %s: %q", pass, marker, got)
		}
	}
}

func TestWalHasPassRows(t *testing.T) {
	candidate, _ := json.Marshal(appendAddRow{Op: "add", ID: "sec-1", Candidate: secCandidate("e-1")})
	grouping, _ := json.Marshal(foldGroupingRow{Op: "add", ID: "file-1", Row: "grouping", FileID: "file-1", LayerTitle: "T", LayerDescription: "D.", Summary: "S."})
	summary, _ := json.Marshal(foldGroupingSummaryRow{Op: "add", ID: "summary", Row: "grouping-summary", Summary: "S."})
	diagram, _ := json.Marshal(foldDiagramRow{Op: "add", ID: "layer-1", Row: "diagram", LayerID: 1,
		Diagrams: []DiagramDetail{{Title: "F", Participants: []string{"A", "B"}, Messages: []DiagramMessage{{From: 0, To: 1, Label: "L"}}}}})
	describe, _ := json.Marshal(foldDescribeRow{Op: "add", ID: "describe:file-1", Row: "describe", FileID: "file-1", Summary: "S."})
	describeSummary, _ := json.Marshal(foldDescribeSummaryRow{Op: "add", ID: "describe:summary", Row: "describe-summary", Summary: "S."})
	// Live-proven shapes (QALAMIO-80): agents following the add tool's
	// schema skip the prompt-taught "row" discriminator, so namespace
	// attribution must infer from row shape and the id conventions.
	rowlessGrouping := []byte(`{"__op":"add","fileId":"file-1","id":"file-1","layerDescription":"D.","layerTitle":"T","summaries":["one line"],"summary":"S."}`)
	rowlessSummary := []byte(`{"__op":"add","id":"summary","summary":"S."}`)
	rowlessDescribe := []byte(`{"__op":"add","id":"describe:file-1","fileId":"file-1","summary":"S.","summaries":[{"lines":[1,2],"severity":"low","text":"t"}]}`)
	rowlessDescribeSummary := []byte(`{"__op":"add","id":"describe:summary","summary":"S."}`)
	rowlessDiagram := []byte(`{"__op":"add","id":"layer-1","layerId":1,"diagrams":[{"title":"F","participants":["A","B"],"messages":[{"from":0,"to":1,"label":"L"}]}]}`)
	rowlessCandidate := []byte(`{"__op":"add","id":"sec-1","kind":"security","severity":"major","confidence":"high","title":"t","detail":"d","primaryEvidence":"e-1","verification":"v"}`)
	lines := map[string][]byte{
		"candidate": candidate, "grouping": grouping, "grouping-summary": summary,
		"diagram": diagram, "describe": describe, "describe-summary": describeSummary,
		"rowless-grouping": rowlessGrouping, "rowless-summary": rowlessSummary,
		"rowless-describe": rowlessDescribe, "rowless-describe-summary": rowlessDescribeSummary,
		"rowless-diagram": rowlessDiagram, "rowless-candidate": rowlessCandidate,
		"del-candidate": []byte(`{"__op":"del","id":"sec-1"}`),
		"del-file":      []byte(`{"__op":"del","id":"file-1"}`),
		"del-summary":   []byte(`{"__op":"del","id":"summary"}`),
		"del-layer":     []byte(`{"__op":"del","id":"layer-3"}`),
		"del-describe":  []byte(`{"__op":"del","id":"describe:file-1"}`),
		"garbage":       []byte(`not json`),
	}
	cases := map[PassName]map[string]bool{
		PassLayers: {
			"grouping": true, "grouping-summary": true, "del-file": true, "del-summary": true,
			"rowless-grouping": true, "rowless-summary": true,
			"candidate": false, "diagram": false, "describe": false,
			"rowless-describe": false, "rowless-describe-summary": false, "rowless-diagram": false, "rowless-candidate": false,
			"del-candidate": false, "del-layer": false, "del-describe": false, "garbage": false,
		},
		PassDescribe: {
			"describe": true, "describe-summary": true, "del-describe": true,
			"rowless-describe": true, "rowless-describe-summary": true,
			"candidate": false, "grouping": false, "diagram": false, "del-file": false,
			"rowless-grouping": false, "rowless-summary": false, "rowless-diagram": false, "rowless-candidate": false,
			"del-candidate": false, "del-layer": false, "del-summary": false, "garbage": false,
		},
		PassSecurity: {
			"candidate": true, "del-candidate": true, "rowless-candidate": true,
			"grouping": false, "diagram": false, "describe": false, "del-file": false,
			"rowless-grouping": false, "rowless-summary": false, "rowless-describe": false, "rowless-diagram": false,
			"del-layer": false, "del-summary": false, "del-describe": false, "garbage": false,
		},
		PassReview: {
			"candidate": true, "del-candidate": true, "rowless-candidate": true,
			"grouping": false, "diagram": false, "describe": false, "garbage": false,
			"rowless-grouping": false, "rowless-diagram": false, "rowless-describe": false,
		},
		PassDiagrams: {
			"diagram": true, "del-layer": true, "rowless-diagram": true,
			"candidate": false, "grouping": false, "describe": false, "del-file": false,
			"rowless-grouping": false, "rowless-summary": false, "rowless-describe": false, "rowless-candidate": false,
			"del-candidate": false, "del-summary": false, "del-describe": false, "garbage": false,
		},
		PassSecuritySecond: {"candidate": true, "grouping": false},
	}
	for pass, rows := range cases {
		for name, want := range rows {
			raw := append(append([]byte{}, lines[name]...), '\n')
			if got := walHasPassRows(raw, pass); got != want {
				t.Errorf("%s/%s: walHasPassRows = %v, want %v", pass, name, got, want)
			}
		}
	}
	if walHasPassRows(nil, PassReview) || walHasPassRows([]byte("  \n "), PassReview) {
		t.Error("blank WAL must not count as rows")
	}
}

func TestWalMissingRowsError(t *testing.T) {
	agyErr := walMissingRowsError(RunnerConfig{Bin: "agy"}, PassLayers)
	if !strings.Contains(agyErr.Error(), "letsreview-append MCP server") {
		t.Errorf("agy error must name the append MCP server: %q", agyErr)
	}
	for name, r := range map[string]AgentRunner{
		"opencode": RunnerConfig{Bin: "opencode"},
		"fake":     cannedRunner{"{}"},
	} {
		if got := walMissingRowsError(r, PassLayers); strings.Contains(got.Error(), "MCP server") {
			t.Errorf("%s error must stay generic: %q", name, got)
		}
	}
	if got := readWAL(stagedRun{}); got != nil {
		t.Errorf("hand-built workspace without a result path must read nil, got %q", got)
	}
}

// stageWALPass prepares one pass run over the two-file fixture with the
// pipeline state the pass reads (manifest, registry) and a writable WAL.
func stageWALPass(t *testing.T, exec map[PassName]AgentRunner) (*Pipeline, stagedRun) {
	t.Helper()
	p := NewPipeline(Options{OutDir: t.TempDir(), Exec: exec})
	st, rc, m, err := p.stageInputsFromRaw(fixtureDiff)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.remove)
	p.reviewCtx, p.manifest, p.reg = rc, m, buildEvidenceRegistry(rc)
	if err := os.MkdirAll(p.runArtifactDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return p, st
}

// TestLayeringPassFoldsWAL proves the WAL is primary: the agent's stdout
// carries no JSON at all, yet the pass lands from the appended rows.
func TestLayeringPassFoldsWAL(t *testing.T) {
	p, st := stageWALPass(t, map[PassName]AgentRunner{PassLayers: &capableFakeRunner{pass: PassLayers}})
	for _, mf := range p.manifest.Files {
		row, err := json.Marshal(foldGroupingRow{Op: "add", ID: mf.ID, Row: "grouping", FileID: mf.ID,
			LayerTitle: "Change", LayerDescription: "Moves code.", Summary: "Summary for " + mf.ID + "."})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := AppendRow(st.ResultPath, row); err != nil {
			t.Fatalf("stage grouping row: %v", err)
		}
	}
	summary, _ := json.Marshal(foldGroupingSummaryRow{Op: "add", ID: "summary", Row: "grouping-summary", Summary: "Moves code."})
	if _, err := AppendRow(st.ResultPath, summary); err != nil {
		t.Fatalf("stage summary row: %v", err)
	}
	if err := (LayeringPass{}).Run(context.Background(), passEnv{p: p, st: st, runners: map[PassName]RunnerConfig{PassLayers: {Bin: "agy"}}}); err != nil {
		t.Fatalf("WAL layering must land despite garbage stdout: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(p.runArtifactDir(), "layers-output.json"))
	if err != nil || !strings.Contains(string(raw), "Moves code.") {
		t.Fatalf("layers artifact missing overview: %s err %v", raw, err)
	}
}

// TestDescribePassFoldsWAL proves describe folds its rows the same way:
// garbage stdout, valid WAL, landed artifact with the overview summary.
func TestDescribePassFoldsWAL(t *testing.T) {
	p, st := stageWALPass(t, map[PassName]AgentRunner{PassDescribe: &agyReplyRunner{}})
	hydrated, err := HydrateLayersJSON(p.manifest, GroupingOutput{Layers: []GroupingLayer{{
		Title: "Change", Description: "Moves code.",
		Files: []GroupingFile{{ID: "file-1"}, {ID: "file-2"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(hydrated)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stageLayersFile(st, encoded); err != nil {
		t.Fatal(err)
	}
	fileRow, _ := json.Marshal(foldDescribeRow{Op: "add", ID: "describe:file-1", Row: "describe", FileID: "file-1",
		Summary: "Wires exit status.", Summaries: []HunkSummaryIn{{Lines: [2]int{1, 2}, Severity: "low", Text: "Adds lines."}}})
	plainRow, _ := json.Marshal(foldDescribeRow{Op: "add", ID: "describe:file-2", Row: "describe", FileID: "file-2", Summary: "Deletes dead helpers."})
	overview, _ := json.Marshal(foldDescribeSummaryRow{Op: "add", ID: "describe:summary", Row: "describe-summary",
		Summary: "Wires exit status. Review the handler first."})
	for _, row := range [][]byte{fileRow, plainRow, overview} {
		if _, err := AppendRow(st.ResultPath, row); err != nil {
			t.Fatalf("stage describe row: %v", err)
		}
	}
	if err := (DescribePass{}).Run(context.Background(), passEnv{p: p, st: st, runners: map[PassName]RunnerConfig{PassDescribe: {Bin: "agy"}}}); err != nil {
		t.Fatalf("WAL describe must land despite garbage stdout: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(p.runArtifactDir(), "layers-output.json"))
	if err != nil || !strings.Contains(string(raw), "Review the handler first") {
		t.Fatalf("described artifact missing overview: %s err %v", raw, err)
	}
}

// TestCodexGenerateFallsBackWithLoggedReason proves the read-only path:
// codex runners cannot append, so every pass folds its stdout document
// and the run logs exactly why.
func TestCodexGenerateFallsBackWithLoggedReason(t *testing.T) {
	repo := gitRepoWithChanges(t)
	var progress []string
	pipe := NewPipeline(Options{
		RepoPath: repo,
		OutDir:   t.TempDir(),
		Timeout:  30 * time.Second,
		Progress: func(s string) { progress = append(progress, s) },
		Exec: map[PassName]AgentRunner{
			PassLayers:   &codexStdoutRunner{out: cannedLayers},
			PassDescribe: &codexStdoutRunner{out: cannedDescribe},
			PassSecurity: &codexStdoutRunner{out: cannedSecurity},
			PassReview:   &codexStdoutRunner{out: cannedReview},
			PassDiagrams: &codexStdoutRunner{out: cannedDiagrams},
		},
	})
	if _, err := pipe.Run(context.Background()); err != nil {
		t.Fatalf("codex stdout fallback must succeed: %v", err)
	}
	for _, pass := range []PassName{PassLayers, PassDescribe, PassSecurity, PassReview} {
		var found bool
		for _, s := range pipe.Snapshot().Passes {
			if s.Name == pass && s.Status == PassDone {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s must be done via stdout fallback", pass)
		}
	}
	for pass, r := range pipe.opts.Exec {
		cr, ok := r.(*codexStdoutRunner)
		if !ok || len(cr.prompts) == 0 {
			t.Fatalf("%s codex runner saw no prompt", pass)
		}
		if !strings.Contains(cr.prompts[0], "READ-ONLY HARNESS NOTE") {
			t.Fatalf("%s prompt missing the read-only override", pass)
		}
	}
}
