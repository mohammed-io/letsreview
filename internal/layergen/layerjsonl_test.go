package layergen

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestLayerJSONLBatchesPreserveFullHunksAndEvidence(t *testing.T) {
	raw := fixtureDiff
	rc := BuildReviewContext(raw, 0)
	doc := LayerContextDoc{Layers: []LayerContextLayer{{ID: 4, Title: "Execution", Description: "Update entry point", Files: []LayerContextFile{{ID: "file-1", Path: "cmd/app.go"}, {ID: "file-2", Path: "old.go"}}}}}
	batches, err := buildLayerJSONLBatches(raw, doc, rc, 8<<10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 {
		t.Fatalf("batches=%d", len(batches))
	}
	seen := map[string]bool{}
	for _, line := range bytes.Split(bytes.TrimSpace(batches[0].JSONL), []byte("\n")) {
		var row struct {
			LayerID     int      `json:"layerId"`
			FileID      string   `json:"fileId"`
			HunkID      string   `json:"hunkId"`
			EvidenceIDs []string `json:"evidenceIds"`
			Content     string   `json:"content"`
			Diff        string   `json:"diff"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		if row.LayerID != 4 || row.FileID == "" || row.HunkID == "" || len(row.EvidenceIDs) == 0 || row.Diff == "" {
			t.Fatalf("incomplete row: %+v", row)
		}
		seen[row.FileID] = true
		if row.FileID == "file-1" && (!strings.Contains(row.Content, "os.Exit") || !strings.Contains(row.Diff, "+\tos.Exit")) {
			t.Fatalf("missing new-side content: %+v", row)
		}
	}
	if !seen["file-1"] || !seen["file-2"] {
		t.Fatalf("missing files: %v", seen)
	}
}

func TestLayerJSONLChunksLongHunkWithoutEliding(t *testing.T) {
	long := strings.Repeat("x", 200000)
	raw := "diff --git a/a.go b/a.go\nnew file mode 100644\n--- /dev/null\n+++ b/a.go\n@@ -0,0 +1 @@\n+" + long + "\n"
	rc := BuildReviewContext(raw, 0)
	doc := LayerContextDoc{Layers: []LayerContextLayer{{ID: 1, Title: "Long", Files: []LayerContextFile{{ID: "file-1", Path: "a.go"}}}}}
	batches, err := buildLayerJSONLBatches(raw, doc, rc, 96<<10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) < 2 {
		t.Fatalf("long hunk should split across bounded batches, got %d", len(batches))
	}
	var joined strings.Builder
	for _, b := range batches {
		if len(b.JSONL) > 96<<10 {
			t.Fatalf("batch too large: %d", len(b.JSONL))
		}
		for _, line := range bytes.Split(bytes.TrimSpace(b.JSONL), []byte("\n")) {
			var row struct {
				Diff             string `json:"diff"`
				Content          string `json:"content"`
				LineContinuation string `json:"lineContinuation"`
			}
			if err := json.Unmarshal(line, &row); err != nil {
				t.Fatal(err)
			}
			joined.WriteString(row.Diff)
			if row.LineContinuation == "+" && row.Content != row.Diff {
				t.Fatal("added-line continuation lost its source content")
			}
		}
	}
	if !strings.Contains(joined.String(), long) {
		t.Fatal("long hunk content lost")
	}
}

func TestSplitDiffPiecesKeepsOrdinaryLinesTogether(t *testing.T) {
	diff := "@@ -1,2 +1,2 @@\n+" + strings.Repeat("a", 80) + "\n-" + strings.Repeat("b", 80) + "\n"
	pieces := splitDiffPieces(diff, 100)
	if len(pieces) < 2 {
		t.Fatalf("expected multiple pieces: %d", len(pieces))
	}
	for _, piece := range pieces {
		if piece.Continuation != "" {
			t.Fatalf("ordinary line split: %+v", piece)
		}
		if !strings.HasSuffix(piece.Text, "\n") {
			t.Fatalf("piece ends mid-line: %+v", piece)
		}
	}
}

func TestLayerInputNameIncludesReadableTitleSafely(t *testing.T) {
	got := layerInputName(PassReview, layerJSONLBatch{LayerID: 6, Title: "Sharing / Public Links", Part: 2})
	if got != "review-06-sharing-public-links-part-02.jsonl" {
		t.Fatalf("input name = %q", got)
	}
	got = layerInputName(PassSecurity, layerJSONLBatch{LayerID: 1, Title: "../../", Part: 1})
	if got != "security-01-untitled-part-01.jsonl" {
		t.Fatalf("unsafe title name = %q", got)
	}
}

type layerReplyRunner struct{ prompts []string }

func (r *layerReplyRunner) Run(_ context.Context, prompt string) (string, error) {
	r.prompts = append(r.prompts, prompt)
	if strings.Contains(prompt, `"layerId":1`) && strings.Contains(prompt, `"fileId":"file-1"`) {
		return `{"schemaVersion":2,"candidates":[{"kind":"correctness","severity":"major","confidence":"high","title":"Broken first operation","detail":"When the caller enters x, the changed code returns y instead of z. Fix the branch.","primaryEvidence":"e-1","primaryLine":3}]}`, nil
	}
	return `{"schemaVersion":2,"candidates":[],"empty":true}`, nil
}

func TestCollectLayerCandidatesReviewsEachLayerSeparately(t *testing.T) {
	raw := fixtureDiff
	p := NewPipeline(Options{})
	st, rc, m, err := p.stageInputsFromRaw(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()
	p.reviewCtx, p.manifest, p.reg = rc, m, buildEvidenceRegistry(rc)
	hydrated, err := HydrateLayersJSON(m, GroupingOutput{Layers: []GroupingLayer{{Title: "Entry", Files: []GroupingFile{{ID: "file-1"}}}, {Title: "Deletion", Files: []GroupingFile{{ID: "file-2"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(hydrated)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.stageLayerContext(st, encoded); err != nil {
		t.Fatal(err)
	}
	r := &layerReplyRunner{}
	cands, covered, err := p.collectLayerCandidates(context.Background(), r, st, PassReview, reviewPrompt)
	if err != nil {
		t.Fatal(err)
	}
	if covered != 2 || len(r.prompts) != 2 || len(cands) != 1 {
		t.Fatalf("covered=%d prompts=%d candidates=%d", covered, len(r.prompts), len(cands))
	}
	if strings.Contains(r.prompts[0], `"fileId":"file-2"`) || strings.Contains(r.prompts[1], `"fileId":"file-1"`) {
		t.Fatal("layer inputs leaked across invocations")
	}
}

func TestCandidateBatchRejectsSupportingEvidenceOutsideBatch(t *testing.T) {
	p := NewPipeline(Options{})
	st, rc, m, err := p.stageInputsFromRaw(fixtureDiff)
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()
	p.reviewCtx, p.manifest, p.reg = rc, m, buildEvidenceRegistry(rc)
	doc := LayerContextDoc{Layers: []LayerContextLayer{
		{ID: 1, Title: "Entry", Files: []LayerContextFile{{ID: "file-1", Path: "cmd/app.go"}}},
		{ID: 2, Title: "Deletion", Files: []LayerContextFile{{ID: "file-2", Path: "old.go"}}},
	}}
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.stageLayerContext(st, encoded); err != nil {
		t.Fatal(err)
	}
	batches, err := p.layerBatches(st)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 || batches[0].Evidence["e-3"] {
		t.Fatalf("bad fixture batches: count=%d firstEvidence=%v", len(batches), batches[0].Evidence)
	}
	r := cannedRunner{out: `{"schemaVersion":2,"candidates":[{"kind":"correctness","severity":"major","confidence":"high","title":"Broken first operation","detail":"The changed code returns the wrong value for this input.","primaryEvidence":"e-1","primaryLine":3,"supportingEvidence":["e-3"]}]}`}
	_, err = p.candidateBatch(context.Background(), r, st, PassReview, reviewPrompt, batches[0])
	if err == nil || !strings.Contains(err.Error(), "supporting evidence not in this input") {
		t.Fatalf("cross-batch supporting evidence accepted: %v", err)
	}
}

type partialLayerRunner struct{ diagram bool }

func (r partialLayerRunner) Run(_ context.Context, prompt string) (string, error) {
	if strings.Contains(prompt, `"layerId":2`) {
		return "", nil
	}
	if r.diagram {
		return cannedDiagrams, nil
	}
	return `{"schemaVersion":2,"candidates":[{"kind":"correctness","severity":"major","confidence":"high","title":"Broken first operation","detail":"When the caller enters x, the changed code returns y instead of z. Fix the branch.","primaryEvidence":"e-1","primaryLine":3}]}`, nil
}

func TestLayerBatchFailurePreservesSiblingResults(t *testing.T) {
	p := NewPipeline(Options{Exec: map[PassName]AgentRunner{PassDiagrams: partialLayerRunner{diagram: true}}})
	st, rc, m, err := p.stageInputsFromRaw(fixtureDiff)
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()
	p.reviewCtx, p.manifest, p.reg = rc, m, buildEvidenceRegistry(rc)
	hydrated, err := HydrateLayersJSON(m, GroupingOutput{Layers: []GroupingLayer{{Title: "Entry", Files: []GroupingFile{{ID: "file-1"}}}, {Title: "Deletion", Files: []GroupingFile{{ID: "file-2"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(hydrated)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.stageLayerContext(st, encoded); err != nil {
		t.Fatal(err)
	}
	cands, covered, err := p.collectLayerCandidates(context.Background(), partialLayerRunner{}, st, PassReview, reviewPrompt)
	if err == nil || covered != 1 || len(cands) != 1 {
		t.Fatalf("review partial results: candidates=%d covered=%d err=%v", len(cands), covered, err)
	}
	if err := (DiagramsPass{}).Run(context.Background(), passEnv{p: p, st: st, runners: map[PassName]RunnerConfig{}}); err != nil {
		t.Fatal(err)
	}
	if len(p.layerDiagrams) != 1 || p.layerDiagrams[0].LayerID != 1 {
		t.Fatalf("diagram partial results: %+v", p.layerDiagrams)
	}
	foundFailed := false
	for _, state := range p.passes {
		if state.Name == PassDiagrams && state.Status == PassFailed {
			foundFailed = true
		}
	}
	if !foundFailed {
		t.Fatal("failed diagram batch must remain visible")
	}
}
