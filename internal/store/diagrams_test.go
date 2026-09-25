package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

// diagramOf builds one DiagramDetail with the given flow.
func diagramOf(title string, participants []string, messages ...DiagramMessage) DiagramDetail {
	return DiagramDetail{Title: title, Participants: participants, Messages: messages}
}

// msg is a plain arrow; selfMsg marks a reflexive arrow.
func msg(from, to int, label string) DiagramMessage {
	return DiagramMessage{From: from, To: to, Label: label}
}

func selfMsg(from, to int, label string) DiagramMessage {
	return DiagramMessage{From: from, To: to, Label: label, Self: true}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return raw
}

// TestDiagramsRoundTrip saves a multi-layer diagram set and verifies the
// loaded slice is JSON-identical to what went in: participant order,
// message order, self flags, and per-layer isolation.
func TestDiagramsRoundTrip(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/diagrams", "main")
	run := seedRun(t, db, pid, bid, "diag0001", base)

	layer0 := []DiagramDetail{
		diagramOf("Share link flow",
			[]string{"Client", "Server", "DB"},
			msg(0, 1, "POST /share"), msg(1, 2, "Insert token"),
			msg(2, 1, "Row id"), msg(1, 0, "201 Created")),
		diagramOf("Resolve link",
			[]string{"Client", "Server"},
			msg(0, 1, "GET /s/token"), msg(1, 0, "Redirect")),
		diagramOf("Revoke link",
			[]string{"Owner", "Server", "DB", "Audit"},
			msg(0, 1, "DELETE /s/token"), msg(1, 2, "Mark revoked"),
			msg(1, 3, "Emit event"), selfMsg(3, 3, "Append log"),
			msg(2, 1, "Ack")),
	}
	layer2 := []DiagramDetail{
		diagramOf("Retry with backoff",
			[]string{"Worker", "Queue"},
			msg(0, 1, "Nack"), msg(1, 0, "Redeliver"), selfMsg(0, 0, "Sleep")),
	}

	if err := db.SaveDiagrams(run, 0, layer0); err != nil {
		t.Fatalf("SaveDiagrams layer 0: %v", err)
	}
	if err := db.SaveDiagrams(run, 2, layer2); err != nil {
		t.Fatalf("SaveDiagrams layer 2: %v", err)
	}

	for _, tc := range []struct {
		layer int
		want  []DiagramDetail
	}{
		{0, layer0},
		{2, layer2},
	} {
		got, err := db.LoadLayerDiagrams(run, tc.layer)
		if err != nil {
			t.Fatalf("LoadLayerDiagrams(%d): %v", tc.layer, err)
		}
		if !bytes.Equal(mustJSON(t, tc.want), mustJSON(t, got)) {
			t.Fatalf("layer %d round-trip mismatch:\n want %s\n got  %s", tc.layer,
				mustJSON(t, tc.want), mustJSON(t, got))
		}
	}

	// A layer that was never saved yields an empty result, not an error.
	got, err := db.LoadLayerDiagrams(run, 7)
	if err != nil {
		t.Fatalf("LoadLayerDiagrams(unsaved): %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("unsaved layer = %v, want empty non-nil slice", got)
	}
	// Unknown run row behaves the same (content lookup, not identity).
	got, err = db.LoadLayerDiagrams(run+100, 0)
	if err != nil {
		t.Fatalf("LoadLayerDiagrams(unknown run): %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("unknown run = %v, want empty non-nil slice", got)
	}
}

// TestSaveDiagramsRejectsCapViolations mirrors the generator caps at save
// time: every rejected call must leave the previously stored layer untouched
// (no partial rows, no destructive clear of the old content).
func TestSaveDiagramsRejectsCapViolations(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/diagram-caps", "main")
	run := seedRun(t, db, pid, bid, "diag0002", base)

	baseline := []DiagramDetail{diagramOf("Baseline",
		[]string{"A", "B"}, msg(0, 1, "Ping"))}
	if err := db.SaveDiagrams(run, 0, baseline); err != nil {
		t.Fatalf("seed baseline: %v", err)
	}

	var fourDiagrams []DiagramDetail
	for i := 0; i < 4; i++ {
		fourDiagrams = append(fourDiagrams, diagramOf(fmt.Sprintf("Diagram %d", i),
			[]string{"A", "B"}, msg(0, 1, "Ping")))
	}
	nineParticipants := []string{"p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8"}
	var seventeenMessages []DiagramMessage
	for i := 0; i < 17; i++ {
		seventeenMessages = append(seventeenMessages, msg(0, 1, fmt.Sprintf("Step %d", i)))
	}

	cases := []struct {
		name     string
		diagrams []DiagramDetail
	}{
		{"4 diagrams rejected", fourDiagrams},
		{"9 participants rejected", []DiagramDetail{
			diagramOf("Too many actors", nineParticipants, msg(0, 1, "Ping"))}},
		{"1 participant rejected (generator needs 2)", []DiagramDetail{
			diagramOf("Lone actor", []string{"A"}, selfMsg(0, 0, "Loop"))}},
		{"17 messages rejected", []DiagramDetail{
			diagramOf("Chatty flow", []string{"A", "B"}, seventeenMessages...)}},
		{"0 messages rejected", []DiagramDetail{
			{Title: "Silent flow", Participants: []string{"A", "B"}}}},
		{"empty diagram set rejected", nil},
		{"from out of range rejected", []DiagramDetail{
			diagramOf("Dangling source", []string{"A", "B"}, msg(2, 1, "Ghost"))}},
		{"negative to rejected", []DiagramDetail{
			diagramOf("Dangling target", []string{"A", "B"}, msg(0, -1, "Ghost"))}},
		{"empty title rejected", []DiagramDetail{
			diagramOf("", []string{"A", "B"}, msg(0, 1, "Ping"))}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := db.SaveDiagrams(run, 0, tc.diagrams); err == nil {
				t.Fatal("SaveDiagrams = nil error, want cap violation")
			}
			// No partial rows: every table still holds exactly the baseline.
			for _, probe := range []string{
				`SELECT COUNT(*) FROM diagrams WHERE pipeline_run_id = ?`,
				`SELECT COUNT(*) FROM diagram_participants
					WHERE diagram_id IN (SELECT id FROM diagrams WHERE pipeline_run_id = ?)`,
				`SELECT COUNT(*) FROM diagram_messages
					WHERE diagram_id IN (SELECT id FROM diagrams WHERE pipeline_run_id = ?)`,
			} {
				if got := mustCount(t, db, probe, run); got == 0 {
					t.Fatalf("table emptied after rejected save, baseline must survive (%s)", probe)
				}
			}
			got, err := db.LoadLayerDiagrams(run, 0)
			if err != nil {
				t.Fatalf("LoadLayerDiagrams after rejected save: %v", err)
			}
			if !bytes.Equal(mustJSON(t, baseline), mustJSON(t, got)) {
				t.Fatalf("rejected save corrupted stored layer:\n want %s\n got  %s",
					mustJSON(t, baseline), mustJSON(t, got))
			}
		})
	}

	t.Run("unknown run row is ErrNotFound", func(t *testing.T) {
		err := db.SaveDiagrams(run+42, 0, baseline)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("SaveDiagrams(unknown run) = %v, want ErrNotFound", err)
		}
	})
}

// TestSaveDiagramsIdempotentReplace saves a layer twice: the second call
// replaces the first (no duplicate rows, new content wins) and leaves other
// layers untouched.
func TestSaveDiagramsIdempotentReplace(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/diagram-replace", "main")
	run := seedRun(t, db, pid, bid, "diag0003", base)

	first := []DiagramDetail{
		diagramOf("First pass", []string{"Client", "Server"},
			msg(0, 1, "Request"), msg(1, 0, "Response")),
		diagramOf("Extra pass", []string{"Client", "Server", "DB"},
			msg(0, 1, "Query"), msg(1, 2, "Select"), msg(2, 1, "Rows")),
	}
	if err := db.SaveDiagrams(run, 0, first); err != nil {
		t.Fatalf("first save: %v", err)
	}
	otherLayer := []DiagramDetail{diagramOf("Other layer", []string{"A", "B"},
		msg(0, 1, "Ping"))}
	if err := db.SaveDiagrams(run, 1, otherLayer); err != nil {
		t.Fatalf("other-layer save: %v", err)
	}

	second := []DiagramDetail{
		diagramOf("Second pass", []string{"Worker", "Queue", "Store"},
			msg(0, 1, "Enqueue"), msg(1, 2, "Persist"), msg(2, 1, "OK"),
			selfMsg(1, 1, "Log")),
	}
	if err := db.SaveDiagrams(run, 0, second); err != nil {
		t.Fatalf("second save: %v", err)
	}

	if got := mustCount(t, db,
		`SELECT COUNT(*) FROM diagrams WHERE pipeline_run_id = ? AND layer_id = 0`, run); got != 1 {
		t.Fatalf("layer 0 diagram rows = %d, want 1 (replace, no duplicates)", got)
	}
	if got := mustCount(t, db,
		`SELECT COUNT(*) FROM diagrams WHERE pipeline_run_id = ?`, run); got != 2 {
		t.Fatalf("run diagram rows = %d, want 2 (other layer untouched)", got)
	}

	got, err := db.LoadLayerDiagrams(run, 0)
	if err != nil {
		t.Fatalf("LoadLayerDiagrams: %v", err)
	}
	if !bytes.Equal(mustJSON(t, second), mustJSON(t, got)) {
		t.Fatalf("second content must win:\n want %s\n got  %s",
			mustJSON(t, second), mustJSON(t, got))
	}
	got, err = db.LoadLayerDiagrams(run, 1)
	if err != nil {
		t.Fatalf("LoadLayerDiagrams(other): %v", err)
	}
	if !bytes.Equal(mustJSON(t, otherLayer), mustJSON(t, got)) {
		t.Fatalf("other layer must survive replace:\n want %s\n got  %s",
			mustJSON(t, otherLayer), mustJSON(t, got))
	}
}

// TestDiagramCascadeOnRunDelete is the file-backed probe: deleting the
// pipeline_runs row must take diagrams, participants, and messages with it.
func TestDiagramCascadeOnRunDelete(t *testing.T) {
	db := openFile(t, nil, "cascade.db")
	pid, bid := seedProjectBranch(t, db, "/repos/diagram-cascade", "main")
	run := seedRun(t, db, pid, bid, "diag0004", base)

	diagrams := []DiagramDetail{
		diagramOf("Flow A", []string{"Client", "Server", "DB"},
			msg(0, 1, "Call"), msg(1, 2, "Write"), msg(2, 1, "Ack"), selfMsg(1, 1, "Log")),
		diagramOf("Flow B", []string{"Client", "Server"},
			msg(0, 1, "Ping")),
	}
	if err := db.SaveDiagrams(run, 0, diagrams); err != nil {
		t.Fatalf("SaveDiagrams: %v", err)
	}
	seeded := []struct {
		table string
		want  int64
	}{
		{"diagrams", 2},
		{"diagram_participants", 5},
		{"diagram_messages", 5},
	}
	for _, tc := range seeded {
		if got := mustCount(t, db, `SELECT COUNT(*) FROM `+tc.table); got != tc.want {
			t.Fatalf("%s seeded rows = %d, want %d", tc.table, got, tc.want)
		}
	}

	if _, err := db.Exec(`DELETE FROM pipeline_runs WHERE id = ?`, run); err != nil {
		t.Fatalf("delete run row: %v", err)
	}
	for _, tc := range seeded {
		if got := mustCount(t, db, `SELECT COUNT(*) FROM `+tc.table); got != 0 {
			t.Fatalf("%s rows after run delete = %d, want 0", tc.table, got)
		}
	}
}

// TestDeleteDiagramsForRun clears one run's diagrams while the run row
// survives; unknown runs are ErrNotFound like the other delete helpers.
func TestDeleteDiagramsForRun(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/diagram-delete", "main")
	run := seedRun(t, db, pid, bid, "diag0005", base)

	if err := db.SaveDiagrams(run, 0, []DiagramDetail{
		diagramOf("Flow", []string{"A", "B"}, msg(0, 1, "Ping")),
	}); err != nil {
		t.Fatalf("SaveDiagrams: %v", err)
	}
	if err := db.DeleteDiagramsForRun(run); err != nil {
		t.Fatalf("DeleteDiagramsForRun: %v", err)
	}
	if got := mustCount(t, db, `SELECT COUNT(*) FROM diagrams WHERE pipeline_run_id = ?`, run); got != 0 {
		t.Fatalf("diagrams after delete = %d, want 0", got)
	}
	if got := mustCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE id = ?`, run); got != 1 {
		t.Fatalf("run row must survive diagram delete")
	}
	if err := db.DeleteDiagramsForRun(run); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteDiagramsForRun = %v, want ErrNotFound", err)
	}
	if err := db.DeleteDiagramsForRun(run + 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteDiagramsForRun(unknown) = %v, want ErrNotFound", err)
	}
}
