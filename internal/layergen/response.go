package layergen

// Strict stage-A response validation. Model output is an untrusted
// proposal: every path, count, anchor, enum, and reference is verified
// against the Go-built trusted manifest before an artifact is written.
// Validation never repairs — a bad reference is an error, not a
// nearest-line guess — and rejects unknown fields, duplicate IDs, secret
// echo, oversized text, and trailing content.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Bounds keep hostile or runaway output from flooding artifacts. They are
// deliberately generous compared to anything a real review produces.
const (
	maxLayers          = 256
	maxFilesReported   = 100000
	maxFindings        = 512
	maxConcerns        = 512
	maxSimplifications = 3
	maxTitleLen        = 200
	maxTextLen         = 8000
	maxSummaryLen      = 2000
	maxLabels          = 8
	maxLabelLen        = 64
	maxEvidenceRefs    = 32
)

// decodeStrict decodes exactly one JSON value with unknown fields
// rejected and the full input consumed (trailing content other than
// whitespace is an error). Invalid UTF-8 is rejected up front because
// encoding/json silently replaces it.
func decodeStrict(data []byte, v any) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("response is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("strict decode: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("unexpected trailing content after the JSON object")
	}
	return nil
}

// checkText enforces bounded, control-free, non-secret text.
func checkText(field, s string, max int) error {
	if len(s) > max {
		return fmt.Errorf("%s exceeds %d bytes", field, max)
	}
	if err := rejectControlChars(s); err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	for _, re := range secretPatterns {
		if re.MatchString(s) {
			return fmt.Errorf("%s contains a secret-shaped value; cite the location and redact the value", field)
		}
	}
	return nil
}

func enumIn(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Layering response (legacy stage-A shape)
// ---------------------------------------------------------------------------

type strictLayersFile struct {
	Path          string              `json:"path"`
	Status        string              `json:"status"`
	Added         int                 `json:"added"`
	Deleted       int                 `json:"deleted"`
	Summary       string              `json:"summary"`
	HunkSummaries []strictHunkSummary `json:"hunkSummaries,omitempty"`
}

// strictHunkSummary is one validated per-hunk change summary: a new-file
// line range, an attention severity for the human reviewer, and the text.
type strictHunkSummary struct {
	Start    int    `json:"start"`
	End      int    `json:"end"`
	Severity string `json:"severity"`
	Text     string `json:"text"`
}

type strictLayersLayer struct {
	ID          int                `json:"id"`
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Files       []strictLayersFile `json:"files"`
}

type strictLayersOverview struct {
	Totals struct {
		Files   int `json:"files"`
		Added   int `json:"added"`
		Removed int `json:"removed"`
	} `json:"totals"`
	Summary struct {
		WhatChanged  string `json:"whatChanged"`
		WhyItMatters string `json:"whyItMatters"`
		Risk         string `json:"risk"`
	} `json:"summary"`
}

type strictGitignored struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type strictLayers struct {
	Layers     []strictLayersLayer  `json:"layers"`
	Overview   strictLayersOverview `json:"overview"`
	Gitignored []strictGitignored   `json:"gitignored"`
}

// LayerIDs returns the validated layer id set for downstream reference
// checks.
func (s *strictLayers) LayerIDs() map[int]bool {
	ids := make(map[int]bool, len(s.Layers))
	for _, l := range s.Layers {
		ids[l.ID] = true
	}
	return ids
}

// validateLayersResponse enforces the stage-A layering contract against
// the trusted manifest: every changed file appears in exactly one layer
// with exact path, status, and counts; integers agree with Go-computed
// facts; enums, bounds, and uniqueness hold.
func validateLayersResponse(raw []byte, rc *ReviewContext) (*strictLayers, error) {
	var out strictLayers
	if err := decodeStrict(raw, &out); err != nil {
		return nil, err
	}
	if len(out.Layers) == 0 {
		return nil, fmt.Errorf("no layers")
	}
	if len(out.Layers) > maxLayers {
		return nil, fmt.Errorf("%d layers exceeds bound %d", len(out.Layers), maxLayers)
	}
	seenLayerIDs := map[int]bool{}
	seenPaths := map[string]string{}
	totalFiles := 0
	for _, l := range out.Layers {
		if seenLayerIDs[l.ID] {
			return nil, fmt.Errorf("duplicate layer id %d", l.ID)
		}
		seenLayerIDs[l.ID] = true
		if err := checkText("layer title", l.Title, maxTitleLen); err != nil {
			return nil, err
		}
		if err := checkText("layer description", l.Description, maxSummaryLen); err != nil {
			return nil, err
		}
		for _, f := range l.Files {
			if f.Path == "" {
				return nil, fmt.Errorf("layer %d contains a file with an empty path", l.ID)
			}
			if prev, dup := seenPaths[f.Path]; dup {
				return nil, fmt.Errorf("file %q appears in both layer %s and layer %d; a file belongs to exactly one layer", f.Path, prev, l.ID)
			}
			seenPaths[f.Path] = strconv.Itoa(l.ID)
			mf, ok := rc.FileByPath(f.Path)
			if !ok {
				return nil, fmt.Errorf("layer %d references path %q which is not in the diff", l.ID, f.Path)
			}
			if !enumIn(f.Status, "added", "modified", "renamed", "deleted") {
				return nil, fmt.Errorf("file %q has unknown status %q", f.Path, f.Status)
			}
			if f.Status != mf.Status {
				return nil, fmt.Errorf("file %q status %q disagrees with the diff (%q)", f.Path, f.Status, mf.Status)
			}
			if f.Added != mf.Added || f.Deleted != mf.Deleted {
				return nil, fmt.Errorf("file %q counts (%d+%d/%d-%d) disagree with the diff (%d+%d/%d-%d)",
					f.Path, f.Added, mf.Added, f.Deleted, mf.Deleted, mf.Added, mf.Deleted, f.Added, f.Deleted)
			}
			if err := checkText("file summary", f.Summary, maxSummaryLen); err != nil {
				return nil, err
			}
			totalFiles++
		}
	}
	// Exact coverage: the manifest set and the reported set are equal.
	for _, mf := range rc.Files {
		if _, ok := seenPaths[mf.Path]; !ok {
			return nil, fmt.Errorf("changed file %q is missing from every layer", mf.Path)
		}
	}
	if totalFiles != len(seenPaths) || totalFiles > maxFilesReported {
		return nil, fmt.Errorf("file coverage count mismatch")
	}
	if out.Overview.Totals.Files != len(rc.Files) {
		return nil, fmt.Errorf("overview totals.files %d != %d changed files", out.Overview.Totals.Files, len(rc.Files))
	}
	added, deleted := 0, 0
	for _, mf := range rc.Files {
		added += mf.Added
		deleted += mf.Deleted
	}
	if out.Overview.Totals.Added != added || out.Overview.Totals.Removed != deleted {
		return nil, fmt.Errorf("overview totals (%d+/%d-) disagree with the diff (%d+/%d-)",
			out.Overview.Totals.Added, out.Overview.Totals.Removed, added, deleted)
	}
	if !enumIn(out.Overview.Summary.Risk, "Low risk", "Medium risk", "High risk") {
		return nil, fmt.Errorf("unknown risk %q", out.Overview.Summary.Risk)
	}
	if err := checkText("whatChanged", out.Overview.Summary.WhatChanged, maxSummaryLen); err != nil {
		return nil, err
	}
	if err := checkText("whyItMatters", out.Overview.Summary.WhyItMatters, maxSummaryLen); err != nil {
		return nil, err
	}
	seenIgnored := map[string]bool{}
	for _, g := range out.Gitignored {
		if _, ok := seenPaths[g.Path]; !ok {
			return nil, fmt.Errorf("gitignored path %q is not a reported diff file", g.Path)
		}
		if seenIgnored[g.Path] {
			return nil, fmt.Errorf("duplicate gitignored path %q", g.Path)
		}
		seenIgnored[g.Path] = true
		if err := checkText("gitignored reason", g.Reason, maxSummaryLen); err != nil {
			return nil, err
		}
	}
	return &out, nil
}

// ---------------------------------------------------------------------------
// Security response (legacy stage-A shape; blast/diagrams are Go-built)
// ---------------------------------------------------------------------------

type strictConcern struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Severity string   `json:"severity"`
	Status   string   `json:"status"`
	Files    []string `json:"files"`
	LayerID  int      `json:"layerId"`
	Evidence []string `json:"evidence"`
}

type strictSecurity struct {
	Security struct {
		Concerns []strictConcern `json:"concerns"`
		Blast    struct {
			Stats []json.RawMessage `json:"stats"`
			Nodes []json.RawMessage `json:"nodes"`
			Edges []json.RawMessage `json:"edges"`
		} `json:"blast"`
	} `json:"security"`
	Diagrams []json.RawMessage `json:"diagrams"`
}

// validateSecurityResponse enforces the stage-A security contract: only
// High/Critical concerns (a documented legacy limitation), evidence
// ranges that resolve inside the diff, layer references that exist, and
// empty blast/diagrams sections (Go constructs those from parsed
// repository evidence; the model never supplies graph data).
func validateSecurityResponse(raw []byte, rc *ReviewContext, layerIDs map[int]bool) error {
	var out strictSecurity
	if err := decodeStrict(raw, &out); err != nil {
		return err
	}
	if len(out.Security.Concerns) > maxConcerns {
		return fmt.Errorf("%d concerns exceeds bound %d", len(out.Security.Concerns), maxConcerns)
	}
	seenIDs := map[string]bool{}
	for _, c := range out.Security.Concerns {
		if c.ID == "" || seenIDs[c.ID] {
			return fmt.Errorf("concern id %q is empty or duplicated", c.ID)
		}
		seenIDs[c.ID] = true
		if !enumIn(c.Severity, "High", "Critical") {
			return fmt.Errorf("concern %s severity %q is outside the legacy High/Critical range; do not inflate moderate issues", c.ID, c.Severity)
		}
		if c.Status != "Observed" {
			return fmt.Errorf("concern %s has unsupported status %q", c.ID, c.Status)
		}
		if !layerIDs[c.LayerID] {
			return fmt.Errorf("concern %s references layer %d which does not exist", c.ID, c.LayerID)
		}
		if err := checkText("concern title", c.Title, maxTitleLen); err != nil {
			return fmt.Errorf("concern %s: %w", c.ID, err)
		}
		if err := checkText("concern detail", c.Detail, maxTextLen); err != nil {
			return fmt.Errorf("concern %s: %w", c.ID, err)
		}
		if len(c.Files) == 0 {
			return fmt.Errorf("concern %s lists no files", c.ID)
		}
		for _, p := range c.Files {
			if strings.Contains(p, "+ ") || strings.HasPrefix(p, "+") {
				return fmt.Errorf("concern %s file %q looks like a '+ N more' placeholder; list real diff paths", c.ID, p)
			}
			if _, ok := rc.FileByPath(p); !ok {
				return fmt.Errorf("concern %s references path %q which is not in the diff", c.ID, p)
			}
		}
		if len(c.Evidence) > maxEvidenceRefs {
			return fmt.Errorf("concern %s exceeds %d evidence references", c.ID, maxEvidenceRefs)
		}
		for _, e := range c.Evidence {
			if err := validateEvidenceRef(e, rc); err != nil {
				return fmt.Errorf("concern %s: %w", c.ID, err)
			}
		}
	}
	// Stage A: the model returns empty graph sections; Go builds them.
	if len(out.Security.Blast.Stats) > 0 || len(out.Security.Blast.Nodes) > 0 || len(out.Security.Blast.Edges) > 0 || len(out.Diagrams) > 0 {
		return fmt.Errorf("blast stats/nodes/edges and diagrams must be empty; Go constructs graph data from parsed repository evidence")
	}
	return nil
}

// validateEvidenceRef checks one `path:side:Lx` or `path:side:Lx-Ly`
// range against the manifest's valid anchors for that side.
func validateEvidenceRef(e string, rc *ReviewContext) error {
	sideIdx := strings.LastIndex(e, ":new:")
	oldIdx := strings.LastIndex(e, ":old:")
	var path, side, span string
	switch {
	case sideIdx >= 0:
		path, side, span = e[:sideIdx], "new", e[sideIdx+len(":new:"):]
	case oldIdx >= 0:
		path, side, span = e[:oldIdx], "old", e[oldIdx+len(":old:"):]
	default:
		return fmt.Errorf("evidence %q is not path:new:Lx-Ly or path:old:Lx-Ly", e)
	}
	f, ok := rc.FileByPath(path)
	if !ok {
		return fmt.Errorf("evidence %q references path %q which is not in the diff", e, path)
	}
	start, end, err := parseSpan(span)
	if err != nil {
		return fmt.Errorf("evidence %q: %w", e, err)
	}
	if end < start {
		return fmt.Errorf("evidence %q has an inverted range", e)
	}
	for n := start; n <= end; n++ {
		valid := false
		if side == "new" {
			valid = f.HasNewAnchor(n)
		} else {
			valid = f.HasOldAnchor(n)
		}
		if !valid {
			return fmt.Errorf("evidence %q anchors line %d outside the diff's %s-side hunks for %q", e, n, side, path)
		}
	}
	return nil
}

func parseSpan(span string) (int, int, error) {
	trimL := func(s string) (int, error) {
		return strconv.Atoi(strings.TrimPrefix(strings.TrimPrefix(s, "L"), "l"))
	}
	if i := strings.IndexByte(span, '-'); i >= 0 {
		start, err1 := trimL(span[:i])
		end, err2 := trimL(span[i+1:])
		if err1 != nil || err2 != nil {
			return 0, 0, fmt.Errorf("bad range %q", span)
		}
		return start, end, nil
	}
	n, err := trimL(span)
	if err != nil {
		return 0, 0, fmt.Errorf("bad line %q", span)
	}
	return n, n, nil
}

// ---------------------------------------------------------------------------
// Review response (legacy stage-A shape)
// ---------------------------------------------------------------------------

type strictFinding struct {
	ID       string   `json:"id"`
	Severity string   `json:"severity"`
	File     string   `json:"file"`
	Line     int      `json:"line"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Status   string   `json:"status"`
	Labels   []string `json:"labels"`
	LayerID  int      `json:"layerId"`
}

type strictReview struct {
	Findings []strictFinding `json:"findings"`
}

// validateReviewResponse enforces the stage-A review contract: exact diff
// paths, verified new-side anchors (never document offsets — and never a
// guessed nearest line), known enums, unique IDs, at most three optional
// simplifications, and bounded secret-free text.
func validateReviewResponse(raw []byte, rc *ReviewContext, layerIDs map[int]bool) error {
	var out strictReview
	if err := decodeStrict(raw, &out); err != nil {
		return err
	}
	if len(out.Findings) > maxFindings {
		return fmt.Errorf("%d findings exceeds bound %d", len(out.Findings), maxFindings)
	}
	seenIDs := map[string]bool{}
	simplifications := 0
	for _, f := range out.Findings {
		if f.ID == "" || seenIDs[f.ID] {
			return fmt.Errorf("finding id %q is empty or duplicated", f.ID)
		}
		seenIDs[f.ID] = true
		if !enumIn(f.Severity, "critical", "major", "minor", "trivial") {
			return fmt.Errorf("finding %s has unknown severity %q", f.ID, f.Severity)
		}
		if !enumIn(f.Status, "Needs author action", "Observed", "Informational") {
			return fmt.Errorf("finding %s has unknown status %q", f.ID, f.Status)
		}
		if !layerIDs[f.LayerID] {
			return fmt.Errorf("finding %s references layer %d which does not exist", f.ID, f.LayerID)
		}
		mf, ok := rc.FileByPath(f.File)
		if !ok {
			return fmt.Errorf("finding %s references file %q which is not in the diff", f.ID, f.File)
		}
		if !mf.HasNewAnchor(f.Line) {
			return fmt.Errorf("finding %s anchors %s:%d outside the diff's new-side hunks; never guess an approximate line", f.ID, f.File, f.Line)
		}
		if err := checkText("finding title", f.Title, maxTitleLen); err != nil {
			return fmt.Errorf("finding %s: %w", f.ID, err)
		}
		if err := checkText("finding detail", f.Detail, maxTextLen); err != nil {
			return fmt.Errorf("finding %s: %w", f.ID, err)
		}
		if len(f.Labels) > maxLabels {
			return fmt.Errorf("finding %s exceeds %d labels", f.ID, maxLabels)
		}
		isSimplification := false
		for _, l := range f.Labels {
			if l == "" || len(l) > maxLabelLen {
				return fmt.Errorf("finding %s has an empty or oversized label", f.ID)
			}
			if err := rejectControlChars(l); err != nil {
				return fmt.Errorf("finding %s label: %w", f.ID, err)
			}
			if l == "Simplification" {
				isSimplification = true
			}
		}
		if isSimplification {
			simplifications++
			if f.Status != "Informational" || f.Severity != "trivial" {
				return fmt.Errorf("finding %s: simplifications use status Informational and severity trivial", f.ID)
			}
		}
	}
	if simplifications > maxSimplifications {
		return fmt.Errorf("%d simplifications exceeds the maximum of %d", simplifications, maxSimplifications)
	}
	return nil
}
