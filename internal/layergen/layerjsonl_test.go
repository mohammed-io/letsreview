package layergen

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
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

// agyReplyRunner behaves like a live agy harness: file-reference delivery.
type agyReplyRunner struct{ prompts []string }

func (r *agyReplyRunner) Run(_ context.Context, prompt string) (string, error) {
	r.prompts = append(r.prompts, prompt)
	return `{"schemaVersion":2,"candidates":[],"empty":true}`, nil
}
func (r *agyReplyRunner) unwrap() AgentRunner { return RunnerConfig{Bin: "agy"} }

// Non-file-reference runners (attach/stdin delivery — every harness except
// agy) review one bounded batch per invocation: joining all layers into a
// single prompt rendered 7MB and providers rejected it outright. Candidates
// merge across batches.
func TestCollectLayerCandidatesReviewsEachBatchSeparately(t *testing.T) {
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
	cands, covered, err := p.collectLayerCandidates(context.Background(), r, st, PassReview, reviewPrompt, false)
	if err != nil {
		t.Fatal(err)
	}
	if covered != 2 || len(r.prompts) != 2 || len(cands) != 1 {
		t.Fatalf("covered=%d prompts=%d candidates=%d", covered, len(r.prompts), len(cands))
	}
	if !strings.Contains(r.prompts[0], `"fileId":"file-1"`) || strings.Contains(r.prompts[0], `"fileId":"file-2"`) {
		t.Fatal("first batch prompt must carry only layer 1 records")
	}
	if !strings.Contains(r.prompts[1], `"fileId":"file-2"`) || strings.Contains(r.prompts[1], `"fileId":"file-1"`) {
		t.Fatal("second batch prompt must carry only layer 2 records")
	}
}

// File-reference runners keep the single-invocation contract: one prompt
// references every staged batch.
func TestCollectLayerCandidatesAgyReviewsAllLayersInOneInvocation(t *testing.T) {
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
	// A del-only WAL is a valid empty review: walHasPassRows sees the
	// candidate-namespace del, and the fold lands zero candidates.
	if _, err := AppendRow(st.ResultPath, []byte(`{"__op":"del","id":"rev-ghost"}`)); err != nil {
		t.Fatal(err)
	}
	r := &agyReplyRunner{}
	_, covered, err := p.collectLayerCandidates(context.Background(), r, st, PassReview, reviewPrompt, true)
	if err != nil {
		t.Fatal(err)
	}
	if covered != 2 || len(r.prompts) != 1 {
		t.Fatalf("agy must review all layers in one invocation: covered=%d prompts=%d", covered, len(r.prompts))
	}
	// File-reference prompts carry @inputs refs to both staged batches,
	// not the record text itself.
	if !strings.Contains(r.prompts[0], "@inputs/review-01-") || !strings.Contains(r.prompts[0], "@inputs/review-02-") {
		t.Fatal("single invocation must reference both layer batches")
	}
}

func TestSingleInvocationAcceptsEvidenceAcrossParts(t *testing.T) {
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
	cands, covered, err := p.collectLayerCandidates(context.Background(), r, st, PassReview, reviewPrompt, false)
	if err != nil || covered != 2 || len(cands) != 1 {
		t.Fatalf("cross-part evidence: candidates=%d covered=%d err=%v", len(cands), covered, err)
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

func TestFailedBatchDoesNotClaimItsCoverage(t *testing.T) {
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
	cands, covered, err := p.collectLayerCandidates(context.Background(), partialLayerRunner{}, st, PassReview, reviewPrompt, false)
	// Layer 2's batch failed (empty output) and must not claim its
	// coverage; layer 1's successful batch stands on its own with its
	// candidate — partial successes are the point of per-batch delivery.
	if err != nil || covered != 1 || len(cands) != 1 {
		t.Fatalf("partial failure: candidates=%d covered=%d err=%v", len(cands), covered, err)
	}
	// The real pipeline creates the run artifact dir at staging; mirror
	// that so the diagrams merge can publish.
	if err := os.MkdirAll(p.runArtifactDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (DiagramsPass{}).Run(context.Background(), passEnv{p: p, st: st, runners: map[PassName]RunnerConfig{}}); err != nil {
		t.Fatal(err)
	}
	// The failed layer-2 batch publishes nothing for that layer; the
	// successful layer-1 batch's diagrams stand.
	if len(p.layerDiagrams) != 1 || len(p.layerDiagrams[0].Diagrams) == 0 {
		t.Fatalf("only the successful batch's diagrams must publish: %+v", p.layerDiagrams)
	}
	passFailed := false
	for _, state := range p.passes {
		if state.Name == PassDiagrams && state.Status == PassFailed {
			passFailed = true
		}
	}
	if passFailed {
		for _, state := range p.passes {
			if state.Name == PassDiagrams {
				t.Fatalf("a single failed batch must not fail the diagrams pass when others drew; error: %v", state.Error)
			}
		}
	}
}
