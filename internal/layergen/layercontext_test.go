package layergen

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildLayerContextAttachesContentByID(t *testing.T) {
	m := testManifest("a.ts", "b.ts", "gone.ts")
	g := GroupingOutput{Layers: []GroupingLayer{
		{Title: "Work", Description: "Does things.", Files: []GroupingFile{{ID: "file-1"}, {ID: "file-3"}}},
		{Title: "Other", Description: "Other things.", Files: []GroupingFile{{ID: "file-2"}}},
	}}
	hydrated, err := HydrateLayersJSON(m, g)
	if err != nil {
		t.Fatal(err)
	}
	bounded := "diff --git a/a.ts b/a.ts\n+++ b/a.ts\n@@ -0,0 +1,1 @@\n+x\n" +
		"diff --git a/b.ts b/b.ts\n+++ b/b.ts\n@@ -0,0 +1,1 @@\n+y\n"

	doc := BuildLayerContext(bounded, m, hydrated)
	if len(doc.Layers) != 2 {
		t.Fatalf("expected 2 layers, got %d", len(doc.Layers))
	}
	work := doc.Layers[0]
	if work.ID != 1 || work.Title != "Work" || len(work.Files) != 2 {
		t.Fatalf("unexpected work layer: %+v", work)
	}
	// file-1 (a.ts) carries its section verbatim; file-3 (gone.ts, no
	// section in the bounded diff) is elided but keeps its identity.
	if doc.Layers[0].Files[0].ID != "file-1" || !strings.Contains(doc.Layers[0].Files[0].Content, "+x") {
		t.Fatalf("file-1 content not attached: %+v", doc.Layers[0].Files[0])
	}
	gone := doc.Layers[0].Files[1]
	if gone.ID != "file-3" || gone.Path != "gone.ts" || gone.Content != "" || !gone.Elided {
		t.Fatalf("missing section must be elided with identity kept: %+v", gone)
	}
	if doc.Layers[1].Files[0].ID != "file-2" || !strings.Contains(doc.Layers[1].Files[0].Content, "+y") {
		t.Fatalf("file-2 content not attached: %+v", doc.Layers[1].Files[0])
	}

	// The serialized doc matches the handoff schema: layer members are
	// {id, ...} objects with content, never bare ids.
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"title":"Work"`, `"description":"Does things."`,
		`"id":"file-1"`, `"content":"diff --git a/a.ts b/a.ts`,
		`"id":"file-3"`, `"elided":true`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("doc JSON missing %q:\n%s", want, raw)
		}
	}
}

func TestLayersLegendText(t *testing.T) {
	doc := LayerContextDoc{Layers: []LayerContextLayer{{
		ID: 2, Title: "Object Storage", Description: "R2 storage and CORS.",
		Files: []LayerContextFile{
			{ID: "file-189", Path: "a.go"}, {ID: "file-190", Path: "b.go"},
		},
	}}}
	legend := layersLegendText(doc)
	for _, want := range []string{"layer 2 — Object Storage", "R2 storage and CORS.", "file-189", "file-190"} {
		if !strings.Contains(legend, want) {
			t.Fatalf("legend missing %q:\n%s", want, legend)
		}
	}
	if strings.Contains(legend, "+x") {
		t.Fatalf("legend must not carry diff content:\n%s", legend)
	}
}
