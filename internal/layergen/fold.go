// WAL fold seam (QALAMIO-79 rev 2): the single shared read path that
// turns output/result.jsonl into the validated pass outputs the merge
// step consumes today.
//
// Envelope decisions (this revision):
//   - Every row carries required "__op": "add" | "del" (mutually
//     exclusive, required — the MCP server stamps it; the stdin CLI
//     receives it pre-stamped). Unknown or missing __op drops the row
//     with a diagnostic.
//   - Every row carries a required model-provided "id", unique within
//     the pass's namespace. add upserts by (pass, id): a later add
//     reusing an id replaces the earlier row. del retracts the live row
//     with that id; log lines are never edited.
//   - The strict-empty marker is gone (rev 2 decision, reversing
//     QALAMIO-53's contract): a WAL with zero live rows for a pass
//     folds to a legitimate empty result — no marker, no pass failure
//     for silence. An empty result is simply no add calls (or del of
//     every row). Observability lives in the pass log (every append
//     reply) and harness stderr, not in a marker row.
//   - del of an unknown id is a per-row drop with a diagnostic, never a
//     whole-fold failure. Ids are opaque here: a del from another
//     pass's namespace is simply unknown in this fold and drops the
//     same way. Cross-namespace confusion cannot silently retract a
//     row: adds are filtered into the fold by their row kind (explicit
//     "row" field, or inferred from row shape when the agent skipped
//     it — foldRowKind; live agents do), and for candidates by kind
//     validation, so only same-namespace rows are ever live to match.
//   - Id conventions (prompt- and tool-schema-taught, never parsed
//     here): grouping rows use the manifest file id, grouping-summary
//     uses "summary", describe rows use "describe:<fileId>" and
//     "describe:summary", diagram rows use "layer-N", candidate rows
//     pick a short unique id ("sec-1", "rev-2"). The conventions keep
//     namespaces distinct across the shared log; fold itself only
//     matches ids against its own live rows.
//   - Structural requirements stay: grouping must cover files (zero
//     file rows fail — there is no empty grouping) and describe needs
//     its overview; candidates and diagrams fold zero live rows to
//     valid empties.
//
// Line framing: the WAL is line-delimited compact JSON. Fold splits on
// '\n' and decodes each non-blank line with the strict per-row decoder
// (decodeStrict, i.e. a json.Decoder with DisallowUnknownFields plus
// trailing-content rejection). A single json.Decoder over the whole file
// would let one broken line consume its siblings as value continuation;
// line framing keeps one malformed row from discarding valid siblings.
// Blank lines (including the trailing newline) are ignored, never
// diagnostics. Every other skipped line produces exactly one diag call.
//
// Reuse: candidate rows validate through ValidateCandidatesForPass
// (per-row tolerant drops, final authoritative check); grouping files
// rebuild a GroupingOutput validated by DecodeGrouping then the existing
// backfill/attach/ValidateGrouping/HydrateLayersJSON pipeline in the
// same order as LayeringPass; diagram rows rebuild a DiagramOutput
// validated by DecodeDiagrams. Mapping to public artifacts stays with
// the existing mapSecurityCandidates / mapReviewCandidates helpers
// (exercised in tests); passes are NOT rewired here (QALAMIO-80).
package layergen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

// foldGroupingRow assigns one manifest file to one model-named layer.
// The row id is the model-chosen identity (convention: the manifest
// file id); fileId stays the semantic payload and must name a manifest
// file. The layer side is free text the host validates for bounds here
// and for membership in ValidateGrouping.
type foldGroupingRow struct {
	Op               string        `json:"__op"`
	ID               string        `json:"id"`
	Row              string        `json:"row"`
	FileID           string        `json:"fileId"`
	LayerTitle       string        `json:"layerTitle"`
	LayerDescription string        `json:"layerDescription"`
	Summary          string        `json:"summary"`
	Summaries        flexSummaries `json:"summaries,omitempty"`
}

// foldGroupingSummaryRow carries the grouping overview summary
// (WhatChanged). Single value: last valid row wins; the row id
// (convention: "summary") is what a del retracts.
type foldGroupingSummaryRow struct {
	Op      string `json:"__op"`
	ID      string `json:"id"`
	Row     string `json:"row"`
	Summary string `json:"summary"`
}

// foldDiagramRow carries one layer's sequence diagrams. The row id
// (convention: "layer-N") is the identity; layerId stays the semantic
// payload naming the layer, and one live row per layerId is enforced by
// replacement.
type foldDiagramRow struct {
	Op       string          `json:"__op"`
	ID       string          `json:"id"`
	Row      string          `json:"row"`
	LayerID  int             `json:"layerId"`
	Diagrams []DiagramDetail `json:"diagrams"`
}

// foldDescribeRow carries one file's prose: a one-line summary plus
// per-hunk digests. The row id (convention: "describe:<fileId>") is the
// identity; fileId must name a manifest file.
type foldDescribeRow struct {
	Op        string        `json:"__op"`
	ID        string        `json:"id"`
	Row       string        `json:"row"`
	FileID    string        `json:"fileId"`
	Summary   string        `json:"summary"`
	Summaries flexSummaries `json:"summaries,omitempty"`
}

// foldDescribeSummaryRow carries the run's overview summary
// (WhatChanged). Single value: last valid row wins; the row id
// (convention: "describe:summary") is what a del retracts.
type foldDescribeSummaryRow struct {
	Op      string `json:"__op"`
	ID      string `json:"id"`
	Row     string `json:"row"`
	Summary string `json:"summary"`
}

// flexSummaries decodes a row's summaries array in both shapes agents
// send: hunk digests ({lines,severity,text} objects, the taught shape)
// and bare one-liner strings — the live layering run showed a flash
// model improvising the elided element shape as strings. A coerced
// string becomes a text-only digest; the existing per-entry validation
// (range/severity drops that leave the file row standing) then treats it
// like any other unusable digest, so improvisation costs a diagnostic,
// never the row.
type flexSummaries []HunkSummaryIn

func (f *flexSummaries) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := make(flexSummaries, 0, len(raw))
	for _, el := range raw {
		t := bytes.TrimSpace(el)
		if len(t) > 0 && t[0] == '"' {
			var s string
			if err := json.Unmarshal(t, &s); err != nil {
				return err
			}
			out = append(out, HunkSummaryIn{Text: s})
			continue
		}
		var h HunkSummaryIn
		if err := json.Unmarshal(t, &h); err != nil {
			return err
		}
		out = append(out, h)
	}
	*f = out
	return nil
}

// foldProbe peeks at the envelope only. Plain unmarshal on purpose:
// strictness (unknown fields, trailing content) is enforced per op below
// so each dropped line gets its kind-specific reason.
type foldProbe struct {
	Op string `json:"__op"`
}

// foldRowKind routes one WAL add line to its row kind: the explicit
// "row" field when the model sent it, otherwise inferred from the row's
// own shape. The inference exists because live agents follow the add
// tool's schema — id plus finding fields — and drop the prompt-taught
// discriminator (observed live: a flash model omitted "row" on every
// grouping row of a 359-file run, orphaning them from the fold). Only
// unambiguous shape signals count: layerTitle is grouping-only, diagrams
// is diagram-only, object summaries are describe-only; the two overview
// rows and prefixed ids fall back to the taught id conventions. The
// second return reports whether "row" was explicitly present, so folds
// keep dropping unknown explicit kinds while silently skipping other
// passes' inferred rows.
func foldRowKind(line []byte) (kind string, explicit bool) {
	var probe struct {
		Row        string            `json:"row"`
		ID         string            `json:"id"`
		LayerTitle json.RawMessage   `json:"layerTitle"`
		Diagrams   json.RawMessage   `json:"diagrams"`
		Summaries  []json.RawMessage `json:"summaries"`
	}
	if err := json.Unmarshal(line, &probe); err != nil {
		return "", false
	}
	if probe.Row != "" {
		return probe.Row, true
	}
	if len(probe.LayerTitle) > 0 && !bytes.Equal(bytes.TrimSpace(probe.LayerTitle), []byte("null")) {
		return "grouping", false
	}
	if len(probe.Diagrams) > 0 && !bytes.Equal(bytes.TrimSpace(probe.Diagrams), []byte("null")) {
		return "diagram", false
	}
	for _, el := range probe.Summaries {
		if trimmed := bytes.TrimSpace(el); len(trimmed) > 0 && trimmed[0] == '{' {
			return "describe", false
		}
	}
	switch {
	case probe.ID == layersSummaryRowID:
		return "grouping-summary", false
	case probe.ID == describeSummaryRowID:
		return "describe-summary", false
	case strings.HasPrefix(probe.ID, "describe:"):
		return "describe", false
	case strings.HasPrefix(probe.ID, "layer-"):
		return "diagram", false
	}
	return "", false
}

// foldDiag normalizes a nil diagnostic sink to a no-op.
func foldDiag(diag func(string)) func(string) {
	if diag != nil {
		return diag
	}
	return func(string) {}
}

// foldLines streams line-delimited bytes: blank lines skipped silently,
// every other line delivered with its 1-based file line number.
func foldLines(raw []byte, fn func(lineNo int, line []byte)) {
	no := 0
	for _, ln := range bytes.Split(raw, []byte{'\n'}) {
		no++
		if len(bytes.TrimSpace(ln)) == 0 {
			continue
		}
		fn(no, ln)
	}
}

// foldDrop reports one per-row drop. Never silent: every skipped
// non-blank line funnels through here exactly once.
func foldDrop(diag func(string), lineNo int, reason string) {
	diag(fmt.Sprintf("fold: line %d dropped (%s)", lineNo, reason))
}

// foldRowID validates the required model-provided row id every add
// carries. Ids are opaque strings: unique within the pass's namespace,
// matched exactly by del.
func foldRowID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf(`"add" needs a non-empty string "id": choose one per row; a later add reusing it upserts, "del" retracts by it`)
	}
	return nil
}

// foldDelID validates one del tombstone's target id.
func foldDelID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf(`"del" needs an "id" naming the prior add to retract`)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Candidates
// ---------------------------------------------------------------------------

// FoldCandidates streams WAL bytes and returns the live candidates for
// one pass ("security" or "review"): add upserts by row id, del
// retracts by id, per-row failures drop with a diagnostic, and zero
// live rows fold to a valid empty result.
//
// Non-candidate rows (row:"grouping", row:"diagram", …) belong to other
// passes and are ignored silently; truly unknown row kinds and every
// invalid line surface through diag. Pass-kind mismatches drop with a
// diagnostic (the sandbox carries no pass context at append time; this
// fold is the authoritative per-pass gate). Foreign-namespace dels are
// unknown ids here and drop with a diagnostic too — ids are opaque.
func FoldCandidates(raw []byte, reg *evidenceRegistry, pass string, diag func(string)) ([]Candidate, error) {
	diag = foldDiag(diag)
	if passKinds[pass] == nil {
		return nil, fmt.Errorf("unknown pass %q", pass)
	}
	live := map[string]Candidate{}
	var order []string
	foldLines(raw, func(lineNo int, line []byte) {
		if len(line) > MaxAppendRowBytes {
			foldDrop(diag, lineNo, fmt.Sprintf("row is %d bytes, exceeds the %d-byte limit", len(line), MaxAppendRowBytes))
			return
		}
		var probe foldProbe
		if err := json.Unmarshal(line, &probe); err != nil {
			foldDrop(diag, lineNo, fmt.Sprintf("not valid JSON: %v", err))
			return
		}
		switch probe.Op {
		case "":
			foldDrop(diag, lineNo, `missing required "__op": use "__op":"add" or "__op":"del"`)
			return
		case "del":
			var del appendDelRow
			if err := decodeStrict(line, &del); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if err := foldDelID(del.ID); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if _, ok := live[del.ID]; !ok {
				foldDrop(diag, lineNo, fmt.Sprintf("del of unknown id %q: no live add carries that id", del.ID))
				return
			}
			delete(live, del.ID)
			for i, k := range order {
				if k == del.ID {
					order = append(order[:i], order[i+1:]...)
					break
				}
			}
			return
		case "add":
			// Other passes' rows are out of scope here. Kind routing
			// infers from row shape when the model skipped the "row"
			// field (foldRowKind); only explicit unknown kinds drop.
			kind, explicit := foldRowKind(line)
			if kind != "" {
				if !explicit {
					return
				}
				if kind == "grouping" || kind == "grouping-summary" || kind == "diagram" ||
					kind == "describe" || kind == "describe-summary" {
					return
				}
				foldDrop(diag, lineNo, fmt.Sprintf("unknown row kind %q: want a candidate add, grouping, describe, or diagram", kind))
				return
			}
			var row appendAddRow
			if err := decodeStrict(line, &row); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if err := foldRowID(row.ID); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			// Authoritative per-row gate: the same checks stdout output
			// faces today, one row at a time so a single bad row drops
			// with feedback instead of failing the pass. This is also
			// the namespace filter: the other candidate pass's kinds
			// never enter this fold's live set.
			if _, err := ValidateCandidatesForPass(pass, []Candidate{row.Candidate}, reg); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if _, ok := live[row.ID]; !ok {
				order = append(order, row.ID)
			}
			live[row.ID] = row.Candidate
			return
		default:
			foldDrop(diag, lineNo, fmt.Sprintf(`unknown "__op" %q: want "add" or "del"`, probe.Op))
			return
		}
	})
	// Collapse accidental duplicates: two live ids describing one
	// finding (same identity) keep the last write, like an upsert;
	// each collapse surfaces as a diagnostic instead of failing the
	// authoritative check below.
	last := map[string]int{}
	for i, id := range order {
		last[identity(live[id])] = i
	}
	out := make([]Candidate, 0, len(order))
	for i, id := range order {
		if last[identity(live[id])] != i {
			diag(fmt.Sprintf("fold: duplicate finding under id %q collapses into its later add", id))
			continue
		}
		out = append(out, live[id])
	}
	// Final authoritative check: cross-row rules (a failure here fails
	// the pass loudly like stdout output does today).
	kept, err := ValidateCandidatesForPass(pass, out, reg)
	if err != nil {
		return nil, err
	}
	return kept, nil
}

// FoldCandidatesFile reads a result.jsonl file and folds it for one pass.
func FoldCandidatesFile(path string, reg *evidenceRegistry, pass string, diag func(string)) ([]Candidate, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read result file: %w", err)
	}
	return FoldCandidates(raw, reg, pass, diag)
}

// ---------------------------------------------------------------------------
// Grouping
// ---------------------------------------------------------------------------

// FoldGrouping streams WAL bytes and returns the validated grouping plus
// the hydrated layers artifact: file rows upsert by row id (the
// convention is the manifest file id), dels retract by row id, the
// summary row carries the overview (last wins, retracted by its id), and
// manifest-unknown file ids drop with a diagnostic. Zero file rows still
// fail — grouping has no empty shape; coverage comes from the manifest,
// never from silence.
//
// One live row per file is enforced by replacement: a row claiming a
// fileId another live row already owns replaces it (last write wins),
// whether it reuses the same id or not — a reused id always replaces its
// own prior row, wherever it sat.
func FoldGrouping(raw []byte, m DiffManifest, diag func(string)) (GroupingOutput, *changestack.LayersJSON, error) {
	diag = foldDiag(diag)
	type entry struct {
		layerTitle, layerDesc, summary string
		summaries                      []HunkSummaryIn
		rowID                          string
	}
	files := map[string]*entry{}
	var fileOrder []string
	byRowID := map[string]string{}
	summary, summaryID := "", ""
	removeFile := func(fid string) {
		if e, ok := files[fid]; ok {
			delete(byRowID, e.rowID)
			delete(files, fid)
		}
		for i, k := range fileOrder {
			if k == fid {
				fileOrder = append(fileOrder[:i], fileOrder[i+1:]...)
				break
			}
		}
	}
	byID := make(map[string]ManifestFile, len(m.Files))
	for _, mf := range m.Files {
		byID[mf.ID] = mf
	}
	foldLines(raw, func(lineNo int, line []byte) {
		if len(line) > MaxAppendRowBytes {
			foldDrop(diag, lineNo, fmt.Sprintf("row is %d bytes, exceeds the %d-byte limit", len(line), MaxAppendRowBytes))
			return
		}
		var probe foldProbe
		if err := json.Unmarshal(line, &probe); err != nil {
			foldDrop(diag, lineNo, fmt.Sprintf("not valid JSON: %v", err))
			return
		}
		switch probe.Op {
		case "":
			foldDrop(diag, lineNo, `missing required "__op": use "__op":"add" or "__op":"del"`)
			return
		case "del":
			var del appendDelRow
			if err := decodeStrict(line, &del); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if err := foldDelID(del.ID); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if summaryID != "" && del.ID == summaryID {
				summary, summaryID = "", ""
				return
			}
			if fid, ok := byRowID[del.ID]; ok {
				removeFile(fid)
				return
			}
			// Unknown ids (never added, already retracted, or another
			// pass's namespace) drop with feedback, never silent.
			foldDrop(diag, lineNo, fmt.Sprintf("del of unknown id %q: no live grouping row carries that id", del.ID))
			return
		case "add":
			kind, _ := foldRowKind(line)
			switch kind {
			case "grouping-summary":
				var row foldGroupingSummaryRow
				if err := decodeStrict(line, &row); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				if err := foldRowID(row.ID); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				if err := checkText("summary", row.Summary, maxSummaryLen); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				summary, summaryID = row.Summary, row.ID
				return
			case "grouping":
				var row foldGroupingRow
				if err := decodeStrict(line, &row); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				if err := foldRowID(row.ID); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				mf, ok := byID[row.FileID]
				if !ok {
					foldDrop(diag, lineNo, fmt.Sprintf("unknown file id %q: use only ids from the trusted manifest", row.FileID))
					return
				}
				if err := checkText("layer title", row.LayerTitle, maxTitleLen); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				if err := checkText("layer description", row.LayerDescription, maxSummaryLen); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				if err := checkText("file summary", row.Summary, maxSummaryLen); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				// Hunk summaries are supplementary: bad entries drop
				// with a diagnostic while the file row stands.
				span := manifestNewSpan(mf)
				kept := row.Summaries[:0]
				for _, s := range row.Summaries {
					if reason := dropReason(s, span); reason != "" {
						foldDrop(diag, lineNo, fmt.Sprintf("dropping hunk summary for %s (%s)", row.FileID, reason))
						continue
					}
					kept = append(kept, s)
				}
				// Upsert by row id; one live row per fileId via
				// replacement (last write wins).
				if prev, ok := byRowID[row.ID]; ok && prev != row.FileID {
					removeFile(prev)
				}
				if e, ok := files[row.FileID]; ok {
					if e.rowID != row.ID {
						delete(byRowID, e.rowID)
					}
				} else {
					fileOrder = append(fileOrder, row.FileID)
				}
				byRowID[row.ID] = row.FileID
				files[row.FileID] = &entry{layerTitle: row.LayerTitle, layerDesc: row.LayerDescription, summary: row.Summary, summaries: kept, rowID: row.ID}
				return
			case "":
				return // candidate rows belong to other folds
			case "diagram", "describe", "describe-summary":
				return // other pass
			default:
				foldDrop(diag, lineNo, fmt.Sprintf("unknown row kind %q: want \"grouping\", \"grouping-summary\", or \"diagram\"", kind))
				return
			}
		default:
			foldDrop(diag, lineNo, fmt.Sprintf(`unknown "__op" %q: want "add" or "del"`, probe.Op))
			return
		}
	})
	if len(files) == 0 {
		return GroupingOutput{}, nil, fmt.Errorf("grouping contains no file rows: add one {\"row\":\"grouping\",...} row per file in the index")
	}
	// Rebuild layers in first-seen order, then run the exact pipeline
	// LayeringPass runs: backfill omissions, reattach tests, tolerant
	// validation with warnings, strict decode reuse, hydrate.
	layerIdx := map[string]int{}
	g := GroupingOutput{Summary: summary}
	for _, fid := range fileOrder {
		e := files[fid]
		i, ok := layerIdx[e.layerTitle]
		if !ok {
			g.Layers = append(g.Layers, GroupingLayer{Title: e.layerTitle, Description: e.layerDesc})
			i = len(g.Layers) - 1
			layerIdx[e.layerTitle] = i
		}
		g.Layers[i].Files = append(g.Layers[i].Files, GroupingFile{ID: fid, Summary: e.summary, Summaries: e.summaries})
	}
	if placed := backfillMissingFiles(m, &g); len(placed) > 0 {
		diag(fmt.Sprintf("fold: placed %d unassigned files into Additional changes", len(placed)))
	}
	if n := attachTestsToBehavior(m, &g); n > 0 {
		diag(fmt.Sprintf("fold: attached %d test files to the behavior they verify", n))
	}
	ValidateGrouping(m, &g, func(msg string) { diag("fold: " + msg) })
	// Reuse the strict decode checks stdout output faces: a grouping the
	// host assembled must still pass them.
	if rawDoc, err := json.Marshal(g); err != nil {
		return GroupingOutput{}, nil, fmt.Errorf("render grouping: %w", err)
	} else if _, err := DecodeGrouping(rawDoc); err != nil {
		return GroupingOutput{}, nil, fmt.Errorf("folded grouping invalid: %w", err)
	}
	hydrated, err := HydrateLayersJSON(m, g)
	if err != nil {
		return GroupingOutput{}, nil, err
	}
	return g, hydrated, nil
}

// ---------------------------------------------------------------------------
// Describe
// ---------------------------------------------------------------------------

// FoldDescribe streams WAL bytes and returns the describe pass's prose:
// one file row per summarized manifest file upserts by row id (the
// convention is "describe:<fileId>"), the summary row carries the
// overview (last wins, retracted by its id), and manifest-unknown file
// ids drop with a diagnostic. Hunk digests stay verbatim here —
// usability drops belong to the pass's sanitizeFileSummaries, which runs
// next — and zero usable digests fold to a valid result: a diff whose
// hunks need no digests is a legitimate empty, not a failure.
//
// Other passes' rows (candidates, grouping, diagrams) are out of scope
// and ignored silently; truly unknown row kinds surface through diag.
func FoldDescribe(raw []byte, m DiffManifest, diag func(string)) (DescribeOutput, error) {
	diag = foldDiag(diag)
	type entry struct {
		summary   string
		summaries []HunkSummaryIn
		rowID     string
	}
	files := map[string]*entry{}
	var fileOrder []string
	byRowID := map[string]string{}
	summary, summaryID := "", ""
	usable := 0
	byID := make(map[string]ManifestFile, len(m.Files))
	for _, mf := range m.Files {
		byID[mf.ID] = mf
	}
	removeFile := func(fid string) {
		e, ok := files[fid]
		if !ok {
			return
		}
		if mf, ok := byID[fid]; ok {
			for _, s := range e.summaries {
				if reason := dropReason(s, manifestNewSpan(mf)); reason == "" {
					usable--
				}
			}
		}
		delete(byRowID, e.rowID)
		delete(files, fid)
		for i, k := range fileOrder {
			if k == fid {
				fileOrder = append(fileOrder[:i], fileOrder[i+1:]...)
				break
			}
		}
	}
	foldLines(raw, func(lineNo int, line []byte) {
		if len(line) > MaxAppendRowBytes {
			foldDrop(diag, lineNo, fmt.Sprintf("row is %d bytes, exceeds the %d-byte limit", len(line), MaxAppendRowBytes))
			return
		}
		var probe foldProbe
		if err := json.Unmarshal(line, &probe); err != nil {
			foldDrop(diag, lineNo, fmt.Sprintf("not valid JSON: %v", err))
			return
		}
		switch probe.Op {
		case "":
			foldDrop(diag, lineNo, `missing required "__op": use "__op":"add" or "__op":"del"`)
			return
		case "del":
			var del appendDelRow
			if err := decodeStrict(line, &del); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if err := foldDelID(del.ID); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if summaryID != "" && del.ID == summaryID {
				summary, summaryID = "", ""
				return
			}
			if fid, ok := byRowID[del.ID]; ok {
				removeFile(fid)
				return
			}
			foldDrop(diag, lineNo, fmt.Sprintf("del of unknown id %q: no live describe row carries that id", del.ID))
			return
		case "add":
			kind, _ := foldRowKind(line)
			switch kind {
			case "describe-summary":
				var row foldDescribeSummaryRow
				if err := decodeStrict(line, &row); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				if err := foldRowID(row.ID); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				if err := checkText("summary", row.Summary, maxSummaryLen); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				summary, summaryID = row.Summary, row.ID
				return
			case "describe":
				var row foldDescribeRow
				if err := decodeStrict(line, &row); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				if err := foldRowID(row.ID); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				mf, ok := byID[row.FileID]
				if !ok {
					foldDrop(diag, lineNo, fmt.Sprintf("unknown file id %q: use only ids from the trusted manifest", row.FileID))
					return
				}
				if err := checkText("file summary", row.Summary, maxSummaryLen); err != nil {
					foldDrop(diag, lineNo, err.Error())
					return
				}
				// Upsert by row id; one live row per fileId via
				// replacement. Replaced rows stop contributing their
				// usable digests.
				if prev, ok := byRowID[row.ID]; ok && prev != row.FileID {
					removeFile(prev)
				}
				removeUsable := 0
				if e, ok := files[row.FileID]; ok {
					if e.rowID != row.ID {
						delete(byRowID, e.rowID)
					}
					if mf, ok := byID[row.FileID]; ok {
						for _, s := range e.summaries {
							if reason := dropReason(s, manifestNewSpan(mf)); reason == "" {
								removeUsable++
							}
						}
					}
				} else {
					fileOrder = append(fileOrder, row.FileID)
				}
				addUsable := 0
				span := manifestNewSpan(mf)
				for _, s := range row.Summaries {
					if reason := dropReason(s, span); reason == "" {
						addUsable++
					}
				}
				usable += addUsable - removeUsable
				byRowID[row.ID] = row.FileID
				files[row.FileID] = &entry{summary: row.Summary, summaries: row.Summaries, rowID: row.ID}
				return
			case "":
				return // candidate rows belong to other folds
			case "grouping", "grouping-summary", "diagram":
				return // other passes
			default:
				foldDrop(diag, lineNo, fmt.Sprintf("unknown row kind %q: want \"describe\" or \"describe-summary\"", kind))
				return
			}
		default:
			foldDrop(diag, lineNo, fmt.Sprintf(`unknown "__op" %q: want "add" or "del"`, probe.Op))
			return
		}
	})
	if len(files) == 0 {
		return DescribeOutput{}, fmt.Errorf("describe output contains no files: add one {\"row\":\"describe\",...} row per summarized file")
	}
	if strings.TrimSpace(summary) == "" {
		return DescribeOutput{}, fmt.Errorf("describe output contains no overview summary: add one {\"row\":\"describe-summary\",...} row")
	}
	out := DescribeOutput{Summary: summary}
	for _, fid := range fileOrder {
		e := files[fid]
		out.Files = append(out.Files, DescribeFile{ID: fid, Summary: e.summary, Summaries: e.summaries})
	}
	return out, nil
}

// FoldDescribeFile reads a result.jsonl file and folds it into describe prose.
func FoldDescribeFile(path string, m DiffManifest, diag func(string)) (DescribeOutput, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return DescribeOutput{}, fmt.Errorf("read result file: %w", err)
	}
	return FoldDescribe(raw, m, diag)
}

// ---------------------------------------------------------------------------
// Diagrams
// ---------------------------------------------------------------------------

// FoldDiagrams streams WAL bytes and returns the validated layer
// diagrams: one add row per layer upserts by row id (the convention is
// "layer-N"), del retracts by row id, and zero live rows fold to a valid
// empty result — no layer with a drawable flow is a legitimate empty.
// One live row per layerId is enforced by replacement, like grouping.
func FoldDiagrams(raw []byte, validLayerIDs map[int]bool, diag func(string)) ([]changestack.LayerDiagramsIn, error) {
	diag = foldDiag(diag)
	live := map[int][]DiagramDetail{}
	owner := map[int]string{}   // layerID -> owning row id
	byRowID := map[string]int{} // row id -> layerID
	var order []int
	removeLayer := func(layerID int) {
		delete(byRowID, owner[layerID])
		delete(owner, layerID)
		delete(live, layerID)
		for i, k := range order {
			if k == layerID {
				order = append(order[:i], order[i+1:]...)
				break
			}
		}
	}
	foldLines(raw, func(lineNo int, line []byte) {
		if len(line) > MaxAppendRowBytes {
			foldDrop(diag, lineNo, fmt.Sprintf("row is %d bytes, exceeds the %d-byte limit", len(line), MaxAppendRowBytes))
			return
		}
		var probe foldProbe
		if err := json.Unmarshal(line, &probe); err != nil {
			foldDrop(diag, lineNo, fmt.Sprintf("not valid JSON: %v", err))
			return
		}
		switch probe.Op {
		case "":
			foldDrop(diag, lineNo, `missing required "__op": use "__op":"add" or "__op":"del"`)
			return
		case "del":
			var del appendDelRow
			if err := decodeStrict(line, &del); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if err := foldDelID(del.ID); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			layerID, ok := byRowID[del.ID]
			if !ok {
				foldDrop(diag, lineNo, fmt.Sprintf("del of unknown id %q: no live diagram row carries that id", del.ID))
				return
			}
			delete(byRowID, del.ID)
			removeLayer(layerID)
			return
		case "add":
			kind, explicit := foldRowKind(line)
			if kind != "diagram" {
				if !explicit {
					return // another pass's row, inferred from shape
				}
				if kind == "grouping" || kind == "grouping-summary" ||
					kind == "describe" || kind == "describe-summary" {
					return // other passes
				}
				foldDrop(diag, lineNo, fmt.Sprintf("unknown row kind %q: want \"diagram\", \"grouping\", or \"describe\"", kind))
				return
			}
			var row foldDiagramRow
			if err := decodeStrict(line, &row); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			if err := foldRowID(row.ID); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			// Authoritative per-row gate via the same checks stdout
			// output faces: decode a singleton document so one bad
			// layer drops with feedback instead of failing the pass.
			single := DiagramOutput{Diagrams: []DiagramLayer{{LayerID: row.LayerID, Diagrams: row.Diagrams}}}
			singleRaw, err := json.Marshal(single)
			if err != nil {
				foldDrop(diag, lineNo, fmt.Sprintf("render diagram row: %v", err))
				return
			}
			if _, err := DecodeDiagrams(singleRaw, validLayerIDs); err != nil {
				foldDrop(diag, lineNo, err.Error())
				return
			}
			// Upsert by row id; one live row per layerId via
			// replacement (last write wins).
			if prev, ok := byRowID[row.ID]; ok && prev != row.LayerID {
				removeLayer(prev)
			}
			if _, ok := live[row.LayerID]; ok {
				if owner[row.LayerID] != row.ID {
					delete(byRowID, owner[row.LayerID])
				}
			} else {
				order = append(order, row.LayerID)
			}
			owner[row.LayerID] = row.ID
			byRowID[row.ID] = row.LayerID
			live[row.LayerID] = row.Diagrams
			return
		default:
			foldDrop(diag, lineNo, fmt.Sprintf(`unknown "__op" %q: want "add" or "del"`, probe.Op))
			return
		}
	})
	if len(order) == 0 {
		return []changestack.LayerDiagramsIn{}, nil
	}
	doc := DiagramOutput{}
	for _, id := range order {
		diags := live[id]
		layer := DiagramLayer{LayerID: id}
		for _, d := range diags {
			layer.Diagrams = append(layer.Diagrams, d)
		}
		doc.Diagrams = append(doc.Diagrams, layer)
	}
	docRaw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("render diagrams: %w", err)
	}
	// Final authoritative check reusing the stdout-path validator.
	drawn, err := DecodeDiagrams(docRaw, validLayerIDs)
	if err != nil {
		return nil, fmt.Errorf("folded diagrams invalid: %w", err)
	}
	return drawn, nil
}

// FoldDiagramsFile reads a result.jsonl file and folds it into diagrams.
func FoldDiagramsFile(path string, validLayerIDs map[int]bool, diag func(string)) ([]changestack.LayerDiagramsIn, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read result file: %w", err)
	}
	return FoldDiagrams(raw, validLayerIDs, diag)
}

// FoldGroupingFile reads a result.jsonl file and folds it into grouping.
func FoldGroupingFile(path string, m DiffManifest, diag func(string)) (GroupingOutput, *changestack.LayersJSON, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return GroupingOutput{}, nil, fmt.Errorf("read result file: %w", err)
	}
	return FoldGrouping(raw, m, diag)
}
