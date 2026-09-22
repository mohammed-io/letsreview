package layergen

// Grouping enforcement: the layering model returns only capability names,
// manifest file IDs, and short summaries. Go validates that grouping
// against the manifest (one membership per file, no invented IDs, nothing
// omitted) and hydrates the public layers artifact with every
// deterministic field. Invalid grouping is rejected — there is no repair
// model call; the pass fails and the UI exposes the raw files with
// grouping unavailable rather than trusting guessed facts.

import (
	"encoding/json"
	"fmt"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

// GroupingFile references one manifest file with a one-line summary.
type GroupingFile struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
}

// GroupingLayer is one capability group.
type GroupingLayer struct {
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Files       []GroupingFile `json:"files"`
}

// GroupingOutput is the model's complete new output shape.
type GroupingOutput struct {
	Layers  []GroupingLayer `json:"layers"`
	Summary string          `json:"summary"`
}

// DecodeGrouping strictly decodes the compact grouping response. Only the
// grouping fields exist; counts, statuses, totals, and risk are not the
// model's to produce and their absence is enforced by the shape itself.
func DecodeGrouping(raw []byte) (GroupingOutput, error) {
	var g GroupingOutput
	if err := decodeStrict(raw, &g); err != nil {
		return GroupingOutput{}, err
	}
	if len(g.Layers) == 0 {
		return GroupingOutput{}, fmt.Errorf("grouping contains no layers")
	}
	if len(g.Layers) > maxLayers {
		return GroupingOutput{}, fmt.Errorf("%d layers exceeds bound %d", len(g.Layers), maxLayers)
	}
	for i, l := range g.Layers {
		if err := checkText("layer title", l.Title, maxTitleLen); err != nil {
			return GroupingOutput{}, fmt.Errorf("layer %d: %w", i+1, err)
		}
		if err := checkText("layer description", l.Description, maxSummaryLen); err != nil {
			return GroupingOutput{}, fmt.Errorf("layer %d: %w", i+1, err)
		}
		if len(l.Files) == 0 {
			return GroupingOutput{}, fmt.Errorf("layer %q contains no files", l.Title)
		}
		for _, f := range l.Files {
			if f.ID == "" {
				return GroupingOutput{}, fmt.Errorf("layer %q contains a file with an empty id", l.Title)
			}
			if err := checkText("file summary", f.Summary, maxSummaryLen); err != nil {
				return GroupingOutput{}, fmt.Errorf("layer %q file %s: %w", l.Title, f.ID, err)
			}
		}
	}
	if err := checkText("summary", g.Summary, maxSummaryLen); err != nil {
		return GroupingOutput{}, err
	}
	return g, nil
}

// ValidateGrouping enforces one membership per changed file against the
// manifest's fixed expected file set — not a count comparison. Duplicate
// IDs, unknown IDs, and omitted files all fail.
func ValidateGrouping(m DiffManifest, g GroupingOutput) error {
	seen := map[string]string{}
	for _, l := range g.Layers {
		for _, f := range l.Files {
			if prev, dup := seen[f.ID]; dup {
				return fmt.Errorf("file %s appears in both layer %q and layer %q; a file belongs to exactly one layer", f.ID, prev, l.Title)
			}
			if _, ok := m.FileByID(f.ID); !ok {
				return fmt.Errorf("unknown file id %q; use only ids from the trusted manifest", f.ID)
			}
			seen[f.ID] = l.Title
		}
	}
	for _, mf := range m.Files {
		if _, ok := seen[mf.ID]; !ok {
			return fmt.Errorf("changed file %s (%s) is missing from every layer", mf.ID, mf.Path)
		}
	}
	return nil
}

// HydrateLayersJSON builds the public layers artifact with every
// deterministic field overwritten from the manifest: layer IDs assigned in
// order, per-file path/status/counts, totals, and generated/lockfile
// display hints. The overview risk is intentionally empty — preliminary
// triage only; the security pass reports impact. Model input is limited
// to titles, descriptions, summaries, and grouping.
func HydrateLayersJSON(m DiffManifest, g GroupingOutput) (*changestack.LayersJSON, error) {
	var out strictLayers
	for i, l := range g.Layers {
		layer := strictLayersLayer{ID: i + 1, Title: l.Title, Description: l.Description}
		for _, f := range l.Files {
			mf, ok := m.FileByID(f.ID)
			if !ok {
				return nil, fmt.Errorf("file id %q missing from manifest", f.ID)
			}
			layer.Files = append(layer.Files, strictLayersFile{
				Path:    mf.Path,
				Status:  mf.Status,
				Added:   mf.Added,
				Deleted: mf.Deleted,
				Summary: f.Summary,
			})
		}
		out.Layers = append(out.Layers, layer)
	}
	out.Overview.Totals.Files = m.Totals.Files
	out.Overview.Totals.Added = m.Totals.Added
	out.Overview.Totals.Removed = m.Totals.Removed
	out.Overview.Summary.WhatChanged = g.Summary
	out.Overview.Summary.WhyItMatters = "Preliminary triage; the security pass reports impact and severity."
	for _, mf := range m.Files {
		if !mf.Hints.IsGenerated && !mf.Hints.IsLockfile {
			continue
		}
		reason := "looks machine-generated"
		if mf.Hints.IsLockfile {
			reason = "dependency lockfile"
		}
		out.Gitignored = append(out.Gitignored, strictGitignored{Path: mf.Path, Reason: reason})
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("hydrate layers: %w", err)
	}
	return changestack.LoadLayersJSONReader(string(raw))
}
