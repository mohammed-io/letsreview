package layergen

import (
	"fmt"
	"strings"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

// LayerContextFile is one layer member with its diff content attached:
// the manifest identity (stable file-N id, path, status, counts) plus the
// file's raw unified diff section from the bounded model-facing diff.
// Elided marks files whose section the context budget dropped (or binary
// files) so a consumer knows its scope is partial, not empty.
type LayerContextFile struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Content string `json:"content"`
	Elided  bool   `json:"elided,omitempty"`
}

// LayerContextLayer is one validated capability layer with every member
// file's content attached.
type LayerContextLayer struct {
	ID          int                `json:"id"`
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Files       []LayerContextFile `json:"files"`
}

// LayerContextDoc is the layering handoff consumed by the downstream
// passes: the grouping result shape, but each file id resolved to its
// content — diagrams reads it whole; security/review render a legend from
// it. Built by Go from the validated grouping plus the bounded diff;
// the model never sees or produces this structure.
type LayerContextDoc struct {
	Layers []LayerContextLayer `json:"layers"`
}

// BuildLayerContext resolves every hydrated layer file to its manifest id
// and unified diff section. Ids come from the manifest (built from the
// full diff — never from the bounded bytes, whose elisions can shift
// numbering); content comes from the bounded diff by path. A member with
// no section in the bounded diff keeps its identity and is marked elided.
func BuildLayerContext(bounded string, m DiffManifest, hydrated *changestack.LayersJSON) LayerContextDoc {
	byPath := make(map[string]ManifestFile, len(m.Files))
	for _, mf := range m.Files {
		byPath[mf.Path] = mf
	}
	content := make(map[string]string)
	for _, sec := range splitSections([]byte(bounded)) {
		content[sectionPath(sec)] = string(sec)
	}
	doc := LayerContextDoc{Layers: make([]LayerContextLayer, 0, len(hydrated.Layers))}
	for _, l := range hydrated.Layers {
		out := LayerContextLayer{
			ID:          l.ID,
			Title:       l.Title,
			Description: l.Description,
			Files:       make([]LayerContextFile, 0, len(l.Files)),
		}
		for _, f := range l.Files {
			cf := LayerContextFile{
				Path:    f.Path,
				Status:  f.Status,
				Added:   f.Added,
				Deleted: f.Deleted,
				Content: content[f.Path],
				Elided:  content[f.Path] == "",
			}
			if mf, ok := byPath[f.Path]; ok {
				cf.ID = mf.ID
			}
			out.Files = append(out.Files, cf)
		}
		doc.Layers = append(doc.Layers, out)
	}
	return doc
}

// layersLegendText renders the compact grouping map embedded in the
// security/review prompts: one line per layer with its id, title,
// description, and member file ids. Those passes already receive every
// file's hunks in the staged diff — the legend adds the capability
// grouping so cross-file reasoning can stay inside a layer. Ids match the
// evidence index; nothing here is citable evidence on its own.
func layersLegendText(doc LayerContextDoc) string {
	var b strings.Builder
	for _, l := range doc.Layers {
		fmt.Fprintf(&b, "layer %d — %s: %s\n  files:", l.ID, l.Title, l.Description)
		for _, f := range l.Files {
			if f.ID != "" {
				b.WriteString(" ")
				b.WriteString(f.ID)
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}
