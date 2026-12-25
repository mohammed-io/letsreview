package layergen

// Fold seam tests (QALAMIO-79 rev 2): external behavior only — WAL bytes
// in, validated outputs out, per-row drops as diagnostics, never silent.
// Row identity is the model-provided id: adds upsert by id, dels retract
// by id, unknown-id dels are diagnostics, and zero live rows fold to a
// valid empty result.

import (
	"encoding/json"
	"strings"
	"testing"
)

// foldCandRow renders one candidate add row for the fold tests.
func foldCandRow(t *testing.T, id string, c Candidate) []byte {
	t.Helper()
	raw, err := json.Marshal(appendAddRow{Op: "add", ID: id, Candidate: c})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func foldDelRow(id string) []byte {
	raw, _ := json.Marshal(appendDelRow{Op: "del", ID: id})
	return raw
}

func foldWAL(lines ...[]byte) []byte {
	var out []byte
	for _, ln := range lines {
		out = append(out, ln...)
		out = append(out, '\n')
	}
	return out
}

func TestFoldCandidatesUpsertAndDelByID(t *testing.T) {
	reg := fixtureRegistry(t)
	first := secCandidate("e-1")
	second := secCandidate("e-1")
	second.Title = "Unvalidated redirect on logout"
	second.Detail = "e.g. when the logout next parameter is attacker-controlled, the redirect leaves the site because the target is not checked, so users land on hostile origins. Fix: allow-list targets."
	raw := foldWAL(
		foldCandRow(t, "sec-1", first),
		foldCandRow(t, "sec-2", second),
		foldDelRow("sec-1"),
	)
	var diags []string
	got, err := FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) })
	if err != nil {
		t.Fatalf("add/add/del must fold: %v (diags %v)", err, diags)
	}
	if len(got) != 1 || got[0].Title != second.Title {
		t.Fatalf("want the surviving add, got %+v (diags %v)", got, diags)
	}
	if len(diags) != 0 {
		t.Fatalf("known del is not a drop: %v", diags)
	}

	// Upsert: a reused id replaces its row, keeping insertion order and
	// the last write.
	updated := second
	updated.Detail = "Updated detail with the same id."
	raw = foldWAL(foldCandRow(t, "sec-1", second), foldCandRow(t, "sec-1", updated))
	diags = nil
	got, err = FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) })
	if err != nil {
		t.Fatalf("upsert must not fail as duplicate: %v", err)
	}
	if len(got) != 1 || got[0].Detail != updated.Detail {
		t.Fatalf("upsert must keep the last write: %+v", got)
	}

	// Del then re-add: the id is free again.
	raw = foldWAL(
		foldCandRow(t, "sec-1", first),
		foldDelRow("sec-1"),
		foldCandRow(t, "sec-1", second),
	)
	got, err = FoldCandidates(raw, reg, "security", func(m string) {})
	if err != nil || len(got) != 1 || got[0].Title != second.Title {
		t.Fatalf("re-add after del must stand: %+v err %v", got, err)
	}
}

func TestFoldCandidatesDelUnknownIsDiagnostic(t *testing.T) {
	reg := fixtureRegistry(t)
	raw := foldWAL(
		foldCandRow(t, "sec-1", secCandidate("e-1")),
		foldDelRow("sec-9"),
	)
	var diags []string
	got, err := FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) })
	if err != nil {
		t.Fatalf("del-unknown must not fail the fold: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("live add must stand after del-unknown: %+v", got)
	}
	if len(diags) != 1 || !strings.Contains(diags[0], "del of unknown id") || !strings.Contains(diags[0], "sec-9") {
		t.Fatalf("del-unknown must surface with feedback, got %v", diags)
	}

	// Ids are opaque: another pass's del (grouping, describe, diagram
	// conventions) is simply unknown here — a diagnostic, never a
	// failure, and never a silent retract of this pass's rows.
	diags = nil
	raw = foldWAL(
		foldCandRow(t, "sec-1", secCandidate("e-1")),
		foldDelRow("file-1"),
		foldDelRow("describe:file-1"),
		foldDelRow("layer-1"),
	)
	got, err = FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) })
	if err != nil || len(got) != 1 {
		t.Fatalf("foreign-namespace del must not fail or retract: got %+v err %v", got, err)
	}
	if len(diags) != 3 {
		t.Fatalf("each foreign del needs one diagnostic, got %v", diags)
	}
}

func TestFoldCandidatesEmptyFoldsToEmpty(t *testing.T) {
	reg := fixtureRegistry(t)
	for name, raw := range map[string][]byte{
		"empty file":       {},
		"whitespace":       []byte("  \n \n"),
		"only del-unknown": foldWAL(foldDelRow("sec-ghost")),
		"only a marker":    foldWAL([]byte(`{"__op":"add","empty":true}`)),
	} {
		var diags []string
		got, err := FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) })
		if err != nil || len(got) != 0 {
			t.Fatalf("%s: zero live rows must fold to a valid empty, got %+v err %v (diags %v)", name, got, err, diags)
		}
	}
	// The removed strict-empty marker is now just an unknown-field row:
	// dropped with a diagnostic, and the result stays a valid empty.
	var diags []string
	raw := foldWAL([]byte(`{"__op":"add","empty":true,"extra":1}`))
	if _, err := FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) }); err != nil {
		t.Fatalf("marker row must not fail the fold, got %v", err)
	}
	if len(diags) != 1 || !strings.Contains(diags[0], "unknown field") {
		t.Fatalf("marker row must drop with exactly one diagnostic, got %v", diags)
	}
}

func TestFoldCandidatesPerRowDropsAreDiagnostics(t *testing.T) {
	reg := fixtureRegistry(t)
	forged := secCandidate("e-1")
	forged.PrimaryEvidence = "e-999"
	raw := foldWAL(
		foldCandRow(t, "sec-1", secCandidate("e-1")),
		foldCandRow(t, "sec-2", forged),
		[]byte(`{"__op":`),
		[]byte(`{"__op":"add","kind":"security"}`),
		[]byte(`{"__op":"upsert"}`),
	)
	var diags []string
	got, err := FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) })
	if err != nil {
		t.Fatalf("sibling drops must not fail the fold: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("valid sibling must stand: %+v (diags %v)", got, diags)
	}
	if len(diags) != 4 {
		t.Fatalf("every bad line needs exactly one diagnostic, got %d: %v", len(diags), diags)
	}
	joined := strings.Join(diags, "\n")
	for _, want := range []string{"forged", "not valid JSON", `"id"`, "unknown"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("diags must name %q: %v", want, diags)
		}
	}
}

func TestFoldCandidatesDuplicateFindingCollapses(t *testing.T) {
	reg := fixtureRegistry(t)
	// Two ids, one finding (same verified anchor): the later add wins,
	// the collapse is a diagnostic, and the authoritative duplicate
	// check must not fail the pass.
	raw := foldWAL(
		foldCandRow(t, "sec-1", secCandidate("e-1")),
		foldCandRow(t, "sec-2", secCandidate("e-1")),
	)
	var diags []string
	got, err := FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) })
	if err != nil {
		t.Fatalf("duplicate finding must collapse, not fail: %v (diags %v)", err, diags)
	}
	if len(got) != 1 {
		t.Fatalf("want one surviving candidate, got %+v", got)
	}
	if len(diags) != 1 || !strings.Contains(diags[0], "duplicate finding") {
		t.Fatalf("collapse must be a diagnostic: %v", diags)
	}
}

func TestFoldCandidatesMapToArtifacts(t *testing.T) {
	reg := fixtureRegistry(t)
	layerByFile := map[string]int{"cmd/app.go": 2, "old.go": 3}
	var diags []string
	diag := func(m string) { diags = append(diags, m) }

	sec, err := FoldCandidates(foldWAL(foldCandRow(t, "sec-1", secCandidate("e-1"))), reg, "security", diag)
	if err != nil {
		t.Fatal(err)
	}
	concerns := mapSecurityCandidates(sec, reg, layerByFile, diag)
	if len(concerns) != 1 || concerns[0].ID != "SEC-1" || concerns[0].Files[0] != "cmd/app.go" || concerns[0].LayerID != 2 {
		t.Fatalf("security mapping wrong: %+v", concerns)
	}

	rev, err := FoldCandidates(foldWAL(foldCandRow(t, "rev-1", revCandidate())), reg, "review", diag)
	if err != nil {
		t.Fatal(err)
	}
	findings := mapReviewCandidates(rev, reg, layerByFile, diag)
	if len(findings) != 1 || findings[0].ID != "REV-1" || findings[0].Line != 6 {
		t.Fatalf("review mapping wrong: %+v", findings)
	}
}

func makeGroupingRowBytes(t *testing.T, id, fileID, layerTitle string) []byte {
	t.Helper()
	raw, err := json.Marshal(foldGroupingRow{
		Op: "add", ID: id, Row: "grouping", FileID: fileID,
		LayerTitle: layerTitle, LayerDescription: "Group " + layerTitle + ".",
		Summary: "Summary for " + fileID + ".",
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func makeGroupingSummaryBytes(t *testing.T, id, summary string) []byte {
	t.Helper()
	raw, err := json.Marshal(foldGroupingSummaryRow{Op: "add", ID: id, Row: "grouping-summary", Summary: summary})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestFoldGroupingBasicAndHydrate(t *testing.T) {
	m := fixtureManifest(t)
	raw := foldWAL(
		makeGroupingRowBytes(t, "file-1", "file-1", "Wire exit status"),
		makeGroupingRowBytes(t, "file-2", "file-2", "Remove dead helpers"),
		makeGroupingSummaryBytes(t, "summary", "Wires exit status and deletes dead helpers."),
	)
	var diags []string
	g, hydrated, err := FoldGrouping(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("grouping must fold: %v (diags %v)", err, diags)
	}
	if len(g.Layers) != 2 || g.Summary != "Wires exit status and deletes dead helpers." {
		t.Fatalf("grouping wrong: %+v", g)
	}
	if len(hydrated.Layers) != 2 || hydrated.Layers[0].ID != 1 || hydrated.Layers[0].Files[0].Path != "cmd/app.go" {
		t.Fatalf("hydrate mapping wrong: %+v", hydrated.Layers)
	}
	if hydrated.Overview.Totals.Files != 2 {
		t.Fatalf("totals must come from the manifest: %+v", hydrated.Overview.Totals)
	}

	// Upsert by id reassigns the file; the emptied layer prunes with a
	// warning.
	raw = foldWAL(
		makeGroupingRowBytes(t, "file-1", "file-1", "Wire exit status"),
		makeGroupingRowBytes(t, "file-2", "file-2", "Remove dead helpers"),
		makeGroupingRowBytes(t, "file-1", "file-1", "Remove dead helpers"),
	)
	diags = nil
	g, _, err = FoldGrouping(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("reassign must fold: %v", err)
	}
	if len(g.Layers) != 1 || len(g.Layers[0].Files) != 2 {
		t.Fatalf("reassign must collapse to one layer: %+v (diags %v)", g, diags)
	}
}

// TestFoldGroupingFoldsRowlessRows pins the live-proven layering shape
// (QALAMIO-80): agents following the add tool's schema skip the
// prompt-taught "row" discriminator and improvise the elided summaries
// element as one-liner strings. The fold must route on layerTitle, fold
// the overview row by its id convention, coerce the string digests, and
// keep the file rows standing with a diagnostic per unusable digest.
func TestFoldGroupingFoldsRowlessRows(t *testing.T) {
	m := fixtureManifest(t)
	rowless := `{"__op":"add","fileId":"file-1","id":"file-1","layerDescription":"Group it.","layerTitle":"Wire exit status","summaries":["Ignore macOS Finder artifact"],"summary":"Summary for file-1."}`
	rowlessSummary := `{"__op":"add","id":"summary","summary":"Wires exit status."}`
	raw := foldWAL([]byte(rowless), []byte(rowlessSummary))
	var diags []string
	g, _, err := FoldGrouping(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("row-less grouping must fold: %v (diags %v)", err, diags)
	}
	if len(g.Layers) != 2 || g.Layers[0].Title != "Wire exit status" || len(g.Layers[0].Files) != 1 {
		t.Fatalf("row-less file row must fold via layerTitle (file-2 backfills): %+v", g)
	}
	if g.Summary != "Wires exit status." {
		t.Fatalf("row-less overview row must fold via the id convention: %+v", g)
	}
	dropped := false
	for _, d := range diags {
		if strings.Contains(d, "file-1") && strings.Contains(d, "dropping hunk summary") {
			dropped = true
		}
	}
	if !dropped {
		t.Fatalf("coerced string digest must drop with a diagnostic: %v", diags)
	}
}

func TestFoldCandidatesSkipsRowlessOtherPassRows(t *testing.T) {
	reg := fixtureRegistry(t)
	// Row-less rows from the structured passes route away from the
	// candidate namespace silently; the candidate row itself is row-less
	// by contract and folds.
	raw := foldWAL(
		[]byte(`{"__op":"add","fileId":"file-1","id":"file-1","layerTitle":"T","summary":"S."}`),
		[]byte(`{"__op":"add","id":"layer-1","layerId":1,"diagrams":[{"title":"F","participants":["A"],"messages":[]}]}`),
		[]byte(`{"__op":"add","id":"describe:file-1","fileId":"file-1","summary":"S."}`),
		foldCandRow(t, "sec-1", secCandidate("e-1")),
	)
	var diags []string
	got, err := FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) })
	if err != nil {
		t.Fatalf("row-less other-pass rows must not fail the fold: %v (diags %v)", err, diags)
	}
	if len(got) != 1 || got[0].Title != secCandidate("e-1").Title {
		t.Fatalf("candidate must fold beside row-less other-pass rows: %+v (diags %v)", got, diags)
	}
	if len(diags) != 0 {
		t.Fatalf("routed-away rows are silent skips, not drops: %v", diags)
	}

	// Explicit unknown kinds still drop with the unknown-kind reason.
	raw = foldWAL([]byte(`{"__op":"add","row":"banana","id":"x"}`))
	diags = nil
	got, err = FoldCandidates(raw, reg, "security", func(m string) { diags = append(diags, m) })
	if err != nil || len(got) != 0 {
		t.Fatalf("unknown explicit kind must fold to nothing: %+v err %v", got, err)
	}
	if len(diags) != 1 || !strings.Contains(diags[0], "unknown row kind") {
		t.Fatalf("unknown explicit kind must drop with a diagnostic: %v", diags)
	}
}

func TestFoldDiagramsFoldsRowlessDiagramRow(t *testing.T) {
	valid := map[int]bool{1: true}
	raw := foldWAL([]byte(`{"__op":"add","id":"layer-1","layerId":1,"diagrams":[{"title":"F","participants":["A","B"],"messages":[{"from":0,"to":1,"label":"L"}]}]}`))
	var diags []string
	got, err := FoldDiagrams(raw, valid, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("row-less diagram row must fold: %v (diags %v)", err, diags)
	}
	if len(got) != 1 || len(got[0].Diagrams) != 1 {
		t.Fatalf("row-less diagram row must reach the fold via the diagrams field: %+v", got)
	}
}

func TestFoldGroupingOneRowPerFileViaReplacement(t *testing.T) {
	m := fixtureManifest(t)
	// A different id claiming an already-owned fileId replaces the prior
	// owner (last write wins); the replaced id no longer holds a row.
	raw := foldWAL(
		makeGroupingRowBytes(t, "row-a", "file-1", "Wire exit status"),
		makeGroupingRowBytes(t, "row-b", "file-1", "Remove dead helpers"),
	)
	var diags []string
	g, _, err := FoldGrouping(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("replacement must fold: %v (diags %v)", err, diags)
	}
	// file-2 stays unassigned (the host backfills it into Additional
	// changes); what matters is which layer owns file-1.
	var owner string
	for _, l := range g.Layers {
		for _, f := range l.Files {
			if f.ID == "file-1" {
				owner = l.Title
			}
		}
	}
	if owner != "Remove dead helpers" {
		t.Fatalf("later row must own the file: %+v", g)
	}
	// Del by the replaced id is now unknown; del by the owner retracts,
	// and backfill covers the manifest's file again.
	diags = nil
	raw = foldWAL(
		makeGroupingRowBytes(t, "row-a", "file-1", "Wire exit status"),
		makeGroupingRowBytes(t, "row-b", "file-1", "Remove dead helpers"),
		foldDelRow("row-a"),
		foldDelRow("row-b"),
	)
	g, _, err = FoldGrouping(raw, m, func(s string) { diags = append(diags, s) })
	if err == nil {
		t.Fatalf("all rows retracted must leave zero file rows: %+v", g)
	}
	if len(diags) != 1 || !strings.Contains(diags[0], "del of unknown id") {
		t.Fatalf("replaced-id del must be a diagnostic, got %v", diags)
	}
}

func TestFoldGroupingDelRetractsAndBackfills(t *testing.T) {
	m := fixtureManifest(t)
	raw := foldWAL(
		makeGroupingRowBytes(t, "file-1", "file-1", "Wire exit status"),
		makeGroupingRowBytes(t, "file-2", "file-2", "Remove dead helpers"),
		foldDelRow("file-1"),
	)
	var diags []string
	g, _, err := FoldGrouping(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("del must fold with backfill: %v (diags %v)", err, diags)
	}
	found := false
	for _, l := range g.Layers {
		for _, f := range l.Files {
			if f.ID == "file-1" && l.Title == "Additional changes" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("retracted file must backfill into Additional changes: %+v", g)
	}

	// Del of an unknown id is rejected with feedback; siblings stand
	// (backfill still covers the manifest's other file).
	diags = nil
	raw = foldWAL(makeGroupingRowBytes(t, "file-1", "file-1", "Wire exit status"), foldDelRow("file-9"))
	g, _, err = FoldGrouping(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("del-unknown must not fail siblings: %v (diags %v)", err, diags)
	}
	if len(diags) == 0 || !strings.Contains(strings.Join(diags, "\n"), "del of unknown id") {
		t.Fatalf("del-unknown must diagnostic: %v", diags)
	}

	// The overview retracts by the id its add carried.
	raw = foldWAL(
		makeGroupingRowBytes(t, "file-1", "file-1", "Wire exit status"),
		makeGroupingSummaryBytes(t, "summary", "Wires exit status."),
		foldDelRow("summary"),
	)
	g, _, err = FoldGrouping(raw, m, func(s string) {})
	if err != nil || g.Summary != "" {
		t.Fatalf("overview del must retract the summary: %+v err %v", g, err)
	}
}

func TestFoldGroupingZeroFileRowsStillFail(t *testing.T) {
	m := fixtureManifest(t)
	var diags []string
	if _, _, err := FoldGrouping([]byte{}, m, func(s string) { diags = append(diags, s) }); err == nil {
		t.Fatal("zero file rows must fail: grouping has no empty shape")
	}
	// The removed empty marker carries the candidate row shape: foreign
	// namespaces skip it silently, and zero file rows still fail.
	diags = nil
	if _, _, err := FoldGrouping([]byte("{\"__op\":\"add\",\"empty\":true}\n"), m, func(s string) { diags = append(diags, s) }); err == nil {
		t.Fatal("grouping has no empty shape: a marker row must not save zero rows")
	}
	if len(diags) != 0 {
		t.Fatalf("a foreign-namespace marker row is skipped silently, got %v", diags)
	}
}

func makeDiagramRowBytes(t *testing.T, id string, layerID int, title string) []byte {
	t.Helper()
	raw, err := json.Marshal(foldDiagramRow{
		Op: "add", ID: id, Row: "diagram", LayerID: layerID,
		Diagrams: []DiagramDetail{{
			Title:        title,
			Participants: []string{"Client", "Server"},
			Messages:     []DiagramMessage{{From: 0, To: 1, Label: "Fetch the link"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestFoldDiagramsUpsertAndDelByID(t *testing.T) {
	ids := map[int]bool{1: true, 2: true}
	raw := foldWAL(makeDiagramRowBytes(t, "layer-1", 1, "Share link flow"), makeDiagramRowBytes(t, "layer-2", 2, "Second flow"))
	var diags []string
	got, err := FoldDiagrams(raw, ids, func(s string) { diags = append(diags, s) })
	if err != nil || len(got) != 2 {
		t.Fatalf("diagrams must fold: got %+v err %v diags %v", got, err, diags)
	}

	// Upsert by id: last write wins.
	raw = foldWAL(makeDiagramRowBytes(t, "layer-1", 1, "First"), makeDiagramRowBytes(t, "layer-1", 1, "Second"))
	got, err = FoldDiagrams(raw, ids, func(s string) {})
	if err != nil || len(got) != 1 || got[0].Diagrams[0].Title != "Second" {
		t.Fatalf("upsert must keep last: %+v err %v", got, err)
	}

	// Del retracts; zero live rows fold to a valid empty result — no
	// marker, no failure. A del of an unknown id stays a diagnostic.
	raw = foldWAL(makeDiagramRowBytes(t, "layer-1", 1, "Only"), foldDelRow("layer-1"))
	var delDiags []string
	got, err = FoldDiagrams(raw, ids, func(s string) { delDiags = append(delDiags, s) })
	if err != nil || len(got) != 0 || len(delDiags) != 0 {
		t.Fatalf("del-all must fold to a valid empty: %+v err %v diags %v", got, err, delDiags)
	}
	raw = foldWAL(makeDiagramRowBytes(t, "layer-1", 1, "Only"), foldDelRow("layer-9"))
	diags = nil
	got, err = FoldDiagrams(raw, ids, func(s string) { diags = append(diags, s) })
	if err != nil || len(got) != 1 || len(diags) != 1 || !strings.Contains(diags[0], "del of unknown id") {
		t.Fatalf("del-unknown must be a diagnostic with the sibling standing: %+v err %v diags %v", got, err, diags)
	}
}

func TestFoldDiagramsOneRowPerLayerViaReplacement(t *testing.T) {
	ids := map[int]bool{1: true, 2: true}
	// A different id claiming an owned layerId replaces the prior owner;
	// the replaced id no longer holds a row.
	raw := foldWAL(
		makeDiagramRowBytes(t, "layer-1", 1, "First"),
		makeDiagramRowBytes(t, "flow-x", 1, "Replacement"),
	)
	var diags []string
	got, err := FoldDiagrams(raw, ids, func(s string) { diags = append(diags, s) })
	if err != nil || len(got) != 1 || got[0].Diagrams[0].Title != "Replacement" {
		t.Fatalf("later row must own the layer: %+v err %v diags %v", got, err, diags)
	}
	// A reused id moving to another layer frees the old one.
	raw = foldWAL(
		makeDiagramRowBytes(t, "layer-1", 1, "First"),
		makeDiagramRowBytes(t, "layer-1", 2, "Moved"),
	)
	got, err = FoldDiagrams(raw, ids, func(s string) {})
	if err != nil || len(got) != 1 || got[0].LayerID != 2 {
		t.Fatalf("moved row must leave the old layer empty: %+v err %v", got, err)
	}
}

func TestFoldDiagramsUnknownKindsAndDrops(t *testing.T) {
	ids := map[int]bool{1: true, 2: true}
	// Unknown layer, bad shape, and bad JSON each drop with a diagnostic.
	badParts, _ := json.Marshal(foldDiagramRow{Op: "add", ID: "layer-1", Row: "diagram", LayerID: 1,
		Diagrams: []DiagramDetail{{Title: "Bad", Participants: []string{"Solo"}, Messages: []DiagramMessage{{From: 0, To: 0, Label: "L"}}}}})
	raw := foldWAL(
		makeDiagramRowBytes(t, "layer-1", 1, "Kept"),
		makeDiagramRowBytes(t, "layer-9", 9, "Ghost layer"),
		badParts,
		[]byte(`{"__op":"add","row":"diagram"`),
	)
	var diags []string
	got, err := FoldDiagrams(raw, ids, func(s string) { diags = append(diags, s) })
	if err != nil || len(got) != 1 {
		t.Fatalf("bad rows must not fail siblings: %+v err %v diags %v", got, err, diags)
	}
	if len(diags) != 3 {
		t.Fatalf("every bad line needs one diagnostic, got %v", diags)
	}
	// Other passes' adds are silent, and a stale marker row carries the
	// candidate shape — skipped silently like any foreign add.
	diags = nil
	raw = foldWAL(
		makeDiagramRowBytes(t, "layer-1", 1, "Kept"),
		makeGroupingRowBytes(t, "file-1", "file-1", "Wire exit status"),
		[]byte(`{"__op":"add","empty":true}`),
	)
	got, err = FoldDiagrams(raw, ids, func(s string) { diags = append(diags, s) })
	if err != nil || len(got) != 1 || len(diags) != 0 {
		t.Fatalf("foreign adds and marker rows are silent here: %+v err %v diags %v", got, err, diags)
	}
}

// makeDescribeRowBytes renders one describe file row for the fold tests.
// file-1 (cmd/app.go) carries new-side anchors 1-7, so [3,4] is usable;
// file-2 (old.go) is deleted and carries no digests.
func makeDescribeRowBytes(t *testing.T, id, fileID, summary string) []byte {
	t.Helper()
	row := foldDescribeRow{Op: "add", ID: id, Row: "describe", FileID: fileID, Summary: summary}
	if fileID == "file-1" {
		row.Summaries = []HunkSummaryIn{{Lines: [2]int{3, 4}, Severity: "low", Text: "Adds the import and exits."}}
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func makeDescribeSummaryBytes(t *testing.T, id, summary string) []byte {
	t.Helper()
	raw, err := json.Marshal(foldDescribeSummaryRow{Op: "add", ID: id, Row: "describe-summary", Summary: summary})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestFoldDescribeBasic(t *testing.T) {
	m := fixtureManifest(t)
	raw := foldWAL(
		makeDescribeRowBytes(t, "describe:file-1", "file-1", "Wires exit status."),
		makeDescribeRowBytes(t, "describe:file-2", "file-2", "Deletes dead helpers."),
		makeDescribeSummaryBytes(t, "describe:summary", "Wires exit status. Review the handler first."),
	)
	var diags []string
	got, err := FoldDescribe(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("describe must fold: %v (diags %v)", err, diags)
	}
	if len(got.Files) != 2 || got.Files[0].ID != "file-1" || got.Summary != "Wires exit status. Review the handler first." {
		t.Fatalf("describe wrong: %+v", got)
	}
	if len(got.Files[0].Summaries) != 1 || len(diags) != 0 {
		t.Fatalf("digests must survive silently: %+v diags %v", got.Files[0], diags)
	}

	// Upsert keeps the last prose; the overview is last-wins too.
	raw = foldWAL(
		makeDescribeRowBytes(t, "describe:file-1", "file-1", "First."),
		makeDescribeRowBytes(t, "describe:file-1", "file-1", "Second."),
		makeDescribeRowBytes(t, "describe:file-2", "file-2", "Deletes dead helpers."),
		makeDescribeSummaryBytes(t, "describe:summary", "First overview."),
		makeDescribeSummaryBytes(t, "describe:summary", "Second overview."),
	)
	got, err = FoldDescribe(raw, m, func(s string) {})
	if err != nil {
		t.Fatalf("upsert must fold: %v", err)
	}
	if len(got.Files) != 2 || got.Files[0].Summary != "Second." || got.Summary != "Second overview." {
		t.Fatalf("last write must win: %+v", got)
	}
}

func TestFoldDescribeDel(t *testing.T) {
	m := fixtureManifest(t)
	raw := foldWAL(
		makeDescribeRowBytes(t, "describe:file-1", "file-1", "Wires exit status."),
		makeDescribeRowBytes(t, "describe:file-2", "file-2", "Deletes dead helpers."),
		makeDescribeSummaryBytes(t, "describe:summary", "Wires exit status. Review the handler first."),
		foldDelRow("describe:file-2"),
	)
	var diags []string
	got, err := FoldDescribe(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("del must fold: %v (diags %v)", err, diags)
	}
	if len(got.Files) != 1 || got.Files[0].ID != "file-1" {
		t.Fatalf("retracted file must go: %+v (diags %v)", got, diags)
	}
	if len(diags) != 0 {
		t.Fatalf("known del is not a drop: %v", diags)
	}

	// Retracting the overview fails the pass: the summary is required.
	raw = foldWAL(
		makeDescribeRowBytes(t, "describe:file-1", "file-1", "Wires exit status."),
		makeDescribeSummaryBytes(t, "describe:summary", "Wires exit status. Review the handler first."),
		foldDelRow("describe:summary"),
	)
	if _, err := FoldDescribe(raw, m, func(s string) {}); err == nil {
		t.Fatal("retracted overview must fail")
	}

	// Del of unknown describe ids is a diagnostic; siblings stand. Bare
	// file ids belong to grouping's namespace and are unknown here.
	diags = nil
	raw = foldWAL(
		makeDescribeRowBytes(t, "describe:file-1", "file-1", "Wires exit status."),
		makeDescribeSummaryBytes(t, "describe:summary", "Wires exit status. Review the handler first."),
		foldDelRow("describe:file-9"),
		foldDelRow("describe:missing-summary"),
		foldDelRow("file-1"),
	)
	got, err = FoldDescribe(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil || len(got.Files) != 1 {
		t.Fatalf("del-unknown must not fail siblings: %+v err %v diags %v", got, err, diags)
	}
	if len(diags) != 3 {
		t.Fatalf("each unknown del needs a diagnostic, got %v", diags)
	}
}

func TestFoldDescribeStructuralGatesAndEmptyDigests(t *testing.T) {
	m := fixtureManifest(t)
	// No rows at all, and file rows without an overview, both fail:
	// these are structural, not empty-marker, gates.
	if _, err := FoldDescribe([]byte{}, m, func(s string) {}); err == nil {
		t.Fatal("zero file rows must fail")
	}
	raw := foldWAL(makeDescribeRowBytes(t, "describe:file-1", "file-1", "Wires exit status."))
	if _, err := FoldDescribe(raw, m, func(s string) {}); err == nil {
		t.Fatal("missing overview must fail")
	}
	// Zero usable digests fold to a valid result with no marker. Hunk
	// digests stay verbatim at fold — usability drops belong to the
	// pass's sanitizeFileSummaries — so the out-of-range digest survives
	// here and drops later, silently at this seam.
	badDigest, _ := json.Marshal(foldDescribeRow{Op: "add", ID: "describe:file-1", Row: "describe", FileID: "file-1",
		Summary: "Wires exit status.", Summaries: []HunkSummaryIn{{Lines: [2]int{300, 301}, Severity: "low", Text: "Far away."}}})
	raw = foldWAL(badDigest, makeDescribeSummaryBytes(t, "describe:summary", "Wires exit status. Review the handler first."))
	var diags []string
	got, err := FoldDescribe(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil {
		t.Fatalf("zero usable digests must be a valid result: %v (diags %v)", err, diags)
	}
	if len(got.Files) != 1 || len(diags) != 0 {
		t.Fatalf("digests stay verbatim at fold: %+v diags %v", got.Files, diags)
	}
}

func TestFoldDescribeOtherNamespaces(t *testing.T) {
	m := fixtureManifest(t)
	sec, _ := json.Marshal(appendAddRow{Op: "add", ID: "sec-1", Candidate: secCandidate("e-1")})
	raw := foldWAL(
		makeDescribeRowBytes(t, "describe:file-1", "file-1", "Wires exit status."),
		makeDescribeSummaryBytes(t, "describe:summary", "Wires exit status. Review the handler first."),
		sec,
		makeGroupingRowBytes(t, "file-1", "file-1", "Wire exit status"),
		makeDiagramRowBytes(t, "layer-1", 1, "Flow"),
	)
	var diags []string
	got, err := FoldDescribe(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil || len(got.Files) != 1 {
		t.Fatalf("other namespaces' adds must not disturb describe: %+v err %v diags %v", got, err, diags)
	}
	if len(diags) != 0 {
		t.Fatalf("other namespaces' adds are silent here: %v", diags)
	}

	// Their dels are opaque ids here: diagnostics, never retractions.
	raw = foldWAL(
		makeDescribeRowBytes(t, "describe:file-1", "file-1", "Wires exit status."),
		makeDescribeSummaryBytes(t, "describe:summary", "Wires exit status. Review the handler first."),
		foldDelRow("security|e-1|Cross-project review read"),
		foldDelRow("file-1"),
		foldDelRow("layer-1"),
	)
	diags = nil
	got, err = FoldDescribe(raw, m, func(s string) { diags = append(diags, s) })
	if err != nil || len(got.Files) != 1 {
		t.Fatalf("foreign dels must not retract describe rows: %+v err %v diags %v", got, err, diags)
	}
	if len(diags) != 3 {
		t.Fatalf("each foreign del needs a diagnostic, got %v", diags)
	}
}

func TestFoldDescribeUnknownFileID(t *testing.T) {
	m := fixtureManifest(t)
	raw := foldWAL(
		[]byte(`{"__op":"add","id":"describe:file-9","row":"describe","fileId":"file-9","summary":"Ghost."}`),
		makeDescribeSummaryBytes(t, "describe:summary", "Wires exit status. Review the handler first."),
	)
	var diags []string
	if _, err := FoldDescribe(raw, m, func(s string) { diags = append(diags, s) }); err == nil {
		t.Fatal("forged file id must fail the fold (no live file rows remain)")
	}
	if len(diags) == 0 {
		t.Fatal("forged file id needs a diagnostic")
	}
}
