package layergen

import (
	"github.com/mohammed-io/letsreview/internal/changestack"
)

// LayerContextFile is one layer member with its diff content attached:
// the manifest identity (stable file-N id, path, status, counts) plus the
// file's bounded diff section for Describe handoff. Security, Review, and
// Diagrams use full-snapshot per-layer JSONL instead of this content.
// Elided tracks bounded Describe coverage only.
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
