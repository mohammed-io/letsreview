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
	"path"
	"strings"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

// GroupingFile references one manifest file with a one-line summary and
// optional per-hunk change summaries (attention severity + line range).
type GroupingFile struct {
	ID        string          `json:"id"`
	Summary   string          `json:"summary"`
	Summaries []HunkSummaryIn `json:"summaries,omitempty"`
}

// GroupingLayer is one capability group.
type GroupingLayer struct {
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Files       []GroupingFile `json:"files"`
}

// GroupingOutput is the model's complete new output shape. Layering stays
// lean: grouping only — file entries carry ids, and the overview summary
// is left empty for the describe pass to write.
type GroupingOutput struct {
	Layers  []GroupingLayer `json:"layers"`
	Summary string          `json:"summary"`
}

// DescribeFile is one file's prose from the describe pass: a one-line
// summary plus per-hunk change summaries.
type DescribeFile struct {
	ID        string          `json:"id"`
	Summary   string          `json:"summary"`
	Summaries []HunkSummaryIn `json:"summaries,omitempty"`
}

// DescribeOutput is the describe pass's complete response shape: per-file
// prose plus the run's two-sentence overview summary.
type DescribeOutput struct {
	Files   []DescribeFile `json:"files"`
	Summary string         `json:"summary"`
	// Empty is the model's explicit "no hunks need summarizing" marker;
	// zero summaries without it fails the pass (QALAMIO-53).
	Empty bool `json:"empty,omitempty"`
}

// DecodeDescribe strictly decodes the describe response. Structure,
// non-empty ids, and a non-empty overview summary are enforced here —
// prose quality issues (bad severities, out-of-range lines, oversized
// text) are sanitized with progress notes afterwards, never repaired.
func DecodeDescribe(raw []byte) (DescribeOutput, error) {
	var d DescribeOutput
	if err := decodeStrict(raw, &d); err != nil {
		return DescribeOutput{}, err
	}
	if len(d.Files) == 0 {
		return DescribeOutput{}, fmt.Errorf("describe output contains no files")
	}
	if len(d.Files) > maxFilesReported {
		return DescribeOutput{}, fmt.Errorf("%d files exceeds bound %d", len(d.Files), maxFilesReported)
	}
	for _, f := range d.Files {
		if f.ID == "" {
			return DescribeOutput{}, fmt.Errorf("describe output contains a file with an empty id")
		}
	}
	if strings.TrimSpace(d.Summary) == "" {
		return DescribeOutput{}, fmt.Errorf("describe output contains no overview summary")
	}
	if err := checkText("summary", d.Summary, maxSummaryLen); err != nil {
		return DescribeOutput{}, err
	}
	total := 0
	for _, f := range d.Files {
		total += len(f.Summaries)
	}
	if total == 0 && !d.Empty {
		return DescribeOutput{}, fmt.Errorf(
			`describe output has no hunk summaries for any file — if none of the hunks need summarizing, set top-level "empty": true`)
	}
	return d, nil
}

// ApplyDescribeOutput merges validated describe prose into a layers
// artifact: per-file one-line summaries and hunk summaries matched by
// manifest id, plus the overview summary. Unknown file ids fail the pass
// (grouping integrity); a bad one-line summary drops just that field with
// a progress note. Hunk summaries must already be sanitized.
func ApplyDescribeOutput(raw []byte, m DiffManifest, d DescribeOutput, note func(string)) ([]byte, error) {
	var out strictLayers
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode layers artifact: %w", err)
	}
	byID := make(map[string]*strictLayersFile)
	byPath := make(map[string]string, len(m.Files))
	for _, mf := range m.Files {
		byPath[mf.Path] = mf.ID
	}
	for li := range out.Layers {
		for fi := range out.Layers[li].Files {
			id, ok := byPath[out.Layers[li].Files[fi].Path]
			if !ok {
				continue
			}
			byID[id] = &out.Layers[li].Files[fi]
		}
	}
	for _, f := range d.Files {
		entry, ok := byID[f.ID]
		if !ok {
			return nil, fmt.Errorf("describe output references unknown file id %q", f.ID)
		}
		if err := checkText("file summary", f.Summary, maxSummaryLen); err != nil {
			note(fmt.Sprintf("describe: dropping one-line summary for %s (%v)", f.ID, err))
		} else {
			entry.Summary = f.Summary
		}
		entry.HunkSummaries = entry.HunkSummaries[:0]
		for _, s := range f.Summaries {
			entry.HunkSummaries = append(entry.HunkSummaries, strictHunkSummary{
				Start: s.Lines[0], End: s.Lines[1], Severity: s.Severity, Text: s.Text,
			})
		}
	}
	out.Overview.Summary.WhatChanged = d.Summary
	merged, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("render described layers: %w", err)
	}
	return merged, nil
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
		// Empty layers and empty file ids are tolerated here —
		// ValidateGrouping drops them with a warning (a wrong id must not
		// fail the pass).
		for _, f := range l.Files {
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

// ValidateGrouping enforces sane membership against the manifest's fixed
// expected file set. Wrong ids must not fail the pass: empty ids, unknown
// ids, and duplicate memberships are dropped with a warning (first
// membership wins), and layers left empty by the drops are pruned.
// Omitted files never reach this function — backfillMissingFiles sweeps
// them into "Additional changes" first.
func ValidateGrouping(m DiffManifest, g *GroupingOutput, warn func(string)) {
	if warn == nil {
		warn = func(string) {}
	}
	seen := map[string]string{}
	layers := make([]GroupingLayer, 0, len(g.Layers))
	for _, l := range g.Layers {
		files := make([]GroupingFile, 0, len(l.Files))
		for _, f := range l.Files {
			if f.ID == "" {
				warn(fmt.Sprintf("layer %q: dropped a file entry with an empty id", l.Title))
				continue
			}
			if _, ok := m.FileByID(f.ID); !ok {
				warn(fmt.Sprintf("layer %q: dropped unknown file id %q — use only ids from the trusted manifest", l.Title, f.ID))
				continue
			}
			if prev, dup := seen[f.ID]; dup {
				warn(fmt.Sprintf("file %s stays in layer %q; dropped its duplicate membership in layer %q", f.ID, prev, l.Title))
				continue
			}
			seen[f.ID] = l.Title
			files = append(files, f)
		}
		if len(files) == 0 {
			warn(fmt.Sprintf("dropped empty layer %q", l.Title))
			continue
		}
		l.Files = files
		layers = append(layers, l)
	}
	g.Layers = layers
}

// backfillMissingFiles places files the model left out of every layer
// into the "Additional changes" catch-all (creating it when absent), and
// returns the placed manifest IDs. A single dropped file must not nuke the
// whole pass — downstream Build already merges uncovered files there, so
// the validator sees complete coverage after this runs. Duplicates and
// unknown IDs still fail validation; only omissions are repaired. Test
// files placed here are picked up by attachTestsToBehavior next.
func backfillMissingFiles(m DiffManifest, g *GroupingOutput) []string {
	seen := make(map[string]bool, len(m.Files))
	for _, l := range g.Layers {
		for _, f := range l.Files {
			seen[f.ID] = true
		}
	}
	var missing []ManifestFile
	for _, mf := range m.Files {
		if !seen[mf.ID] {
			missing = append(missing, mf)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	idx := -1
	for i := range g.Layers {
		if strings.EqualFold(strings.TrimSpace(g.Layers[i].Title), "additional changes") {
			idx = i
			break
		}
	}
	if idx == -1 {
		if len(g.Layers) >= maxLayers {
			idx = len(g.Layers) - 1 // at the bound: keep coverage, not shape
		} else {
			g.Layers = append(g.Layers, GroupingLayer{
				Title:       "Additional changes",
				Description: "Changed files the grouping left unassigned; placed here by the host.",
			})
			idx = len(g.Layers) - 1
		}
	}
	placed := make([]string, 0, len(missing))
	for _, mf := range missing {
		g.Layers[idx].Files = append(g.Layers[idx].Files, GroupingFile{ID: mf.ID})
		placed = append(placed, mf.ID)
	}
	return placed
}

// Diagram bounds: the prompt allows 3 diagrams per layer; validation
// tolerates the shape below and rejects anything larger or dangling.
const (
	maxDiagramsPerLayer = 3
	maxDiagramParts     = 8
	maxDiagramMessages  = 16
)

// DiagramOutput is the diagrams pass's complete response shape.
type DiagramOutput struct {
	Diagrams []DiagramLayer `json:"diagrams"`
	// Empty marks "no layer has a drawable flow"; an unmarked empty
	// top-level array fails the decode (QALAMIO-53).
	Empty bool `json:"empty,omitempty"`
}

// DiagramLayer groups one layer's sequence diagrams by layer id.
type DiagramLayer struct {
	LayerID  int             `json:"layerId"`
	Diagrams []DiagramDetail `json:"diagrams"`
}

// DiagramDetail is one validated sequence diagram.
type DiagramDetail struct {
	Title        string           `json:"title"`
	Participants []string         `json:"participants"`
	Messages     []DiagramMessage `json:"messages"`
}

// DiagramMessage is one validated arrow between participants.
type DiagramMessage struct {
	From  int    `json:"from"`
	To    int    `json:"to"`
	Label string `json:"label"`
}

// DecodeDiagrams strictly decodes the diagrams response and validates it:
// known layer ids only, bounded participants/messages, in-range indexes,
// no empty diagrams arrays. Invalid output is rejected, never repaired.
func DecodeDiagrams(raw []byte, validLayerIDs map[int]bool) ([]changestack.LayerDiagramsIn, error) {
	var out DiagramOutput
	if err := decodeStrict(raw, &out); err != nil {
		return nil, err
	}
	if len(out.Diagrams) == 0 && !out.Empty {
		return nil, fmt.Errorf(
			`diagrams array is empty without the "empty": true marker — set top-level "empty": true when no layer has a drawable flow`)
	}
	seen := map[int]bool{}
	res := make([]changestack.LayerDiagramsIn, 0, len(out.Diagrams))
	for _, l := range out.Diagrams {
		if !validLayerIDs[l.LayerID] {
			return nil, fmt.Errorf("diagrams reference unknown layer id %d", l.LayerID)
		}
		if seen[l.LayerID] {
			return nil, fmt.Errorf("duplicate diagrams for layer id %d", l.LayerID)
		}
		seen[l.LayerID] = true
		if len(l.Diagrams) == 0 {
			return nil, fmt.Errorf("layer id %d carries an empty diagrams array", l.LayerID)
		}
		if len(l.Diagrams) > maxDiagramsPerLayer {
			return nil, fmt.Errorf("layer id %d has %d diagrams (max %d)", l.LayerID, len(l.Diagrams), maxDiagramsPerLayer)
		}
		entry := changestack.LayerDiagramsIn{LayerID: l.LayerID}
		for _, d := range l.Diagrams {
			if err := checkText("diagram title", d.Title, maxTitleLen); err != nil {
				return nil, err
			}
			if len(d.Participants) < 2 || len(d.Participants) > maxDiagramParts {
				return nil, fmt.Errorf("diagram %q needs 2-%d participants, got %d", d.Title, maxDiagramParts, len(d.Participants))
			}
			for _, p := range d.Participants {
				if err := checkText("diagram participant", p, maxTitleLen); err != nil {
					return nil, err
				}
			}
			if len(d.Messages) == 0 || len(d.Messages) > maxDiagramMessages {
				return nil, fmt.Errorf("diagram %q needs 1-%d messages, got %d", d.Title, maxDiagramMessages, len(d.Messages))
			}
			detail := changestack.DiagramDetailIn{Title: d.Title, Participants: d.Participants}
			for _, m := range d.Messages {
				if m.From < 0 || m.From >= len(d.Participants) || m.To < 0 || m.To >= len(d.Participants) {
					return nil, fmt.Errorf("diagram %q message indexes out of range", d.Title)
				}
				if err := checkText("diagram message", m.Label, maxTitleLen); err != nil {
					return nil, err
				}
				detail.Messages = append(detail.Messages, changestack.DiagramMessageIn{From: m.From, To: m.To, Label: m.Label})
			}
			entry.Diagrams = append(entry.Diagrams, detail)
		}
		res = append(res, entry)
	}
	return res, nil
}

// Test-attachment enforcement. The layering model groups bare paths
// without reading the diff, so every "e2e/*.spec.ts" looks alike and
// collapses into one test-only bucket instead of sitting beside the
// behavior it verifies. The prompt says to keep them together, but the
// model cannot obey what it cannot see — so Go reattaches test files
// deterministically after the merge, before validation. Only moves are
// made (never copies), so exactly-once membership is preserved; layers
// emptied by the move are
// dropped, layers left with unaffined tests are kept as-is.
func attachTestsToBehavior(m DiffManifest, g *GroupingOutput) int {
	byID := make(map[string]string, len(m.Files))
	for _, mf := range m.Files {
		byID[mf.ID] = mf.Path
	}
	type move struct {
		file GroupingFile
		from int
		to   int
	}
	var moves []move
	for i := range g.Layers {
		for _, f := range g.Layers[i].Files {
			p, ok := byID[f.ID]
			if !ok || !isTestPath(p) {
				continue
			}
			if dst := bestBehaviorLayer(g.Layers, i, p, byID); dst >= 0 && dst != i {
				moves = append(moves, move{file: f, from: i, to: dst})
			}
		}
	}
	drop := make(map[string]bool, len(moves))
	for _, mv := range moves {
		drop[mv.file.ID] = true
	}
	for i := range g.Layers {
		kept := make([]GroupingFile, 0, len(g.Layers[i].Files))
		for _, f := range g.Layers[i].Files {
			if !drop[f.ID] {
				kept = append(kept, f)
			}
		}
		g.Layers[i].Files = kept
	}
	for _, mv := range moves {
		g.Layers[mv.to].Files = append(g.Layers[mv.to].Files, mv.file)
	}
	live := make([]GroupingLayer, 0, len(g.Layers))
	for _, l := range g.Layers {
		if len(l.Files) > 0 {
			live = append(live, l)
		}
	}
	g.Layers = live
	return len(moves)
}

// bestBehaviorLayer returns the index of the capability layer a test file
// verifies, or -1 when nothing claims it. Test-only buckets are never
// candidates (tests consolidate into behavior, never into another test
// pile) — and a test sitting in one must leave, so its own layer is not
// scored. A test already in a behavior layer moves only when another layer
// scores strictly higher: the model placed it somewhere plausible, and a
// tie keeps it. Score: shared leading path segments with non-test members
// weigh most, then shared name tokens between the test's stem and the
// layer's title plus its members' basenames — so e2e/finalization.spec.ts
// finds "Video Finalization and Export" by name even with zero shared
// directories.
func bestBehaviorLayer(layers []GroupingLayer, cur int, testPath string, byID map[string]string) int {
	currentTestOnly := isTestOnlyTitle(layers[cur].Title)
	stem := testStem(testPath)
	scoreLayer := func(i int) int {
		if isTestOnlyTitle(layers[i].Title) {
			return -1
		}
		// Closest-sibling affinity, not mass: member contributions take
		// the max so large layers cannot outvote a precise match by
		// accumulating weak hits across dozens of files.
		bestDir, bestMember, colocated := 0, 0, 0
		for _, f := range layers[i].Files {
			mp, ok := byID[f.ID]
			if !ok || isTestPath(mp) {
				continue
			}
			if d := sharedLeadingDirs(testPath, mp); d > bestDir {
				bestDir = d
			}
			if stem != "" && stem == fileStem(mp) && path.Dir(testPath) == path.Dir(mp) {
				colocated = 5 // foo.test.ts beside foo.ts in the same dir
			}
			if s := sharedTokens(stem, path.Base(mp)); s > bestMember {
				bestMember = s
			}
		}
		return 3*bestDir + sharedTokens(stem, layers[i].Title) + colocated + bestMember
	}
	if currentTestOnly {
		best, bestScore := -1, 0
		for i := range layers {
			if i == cur {
				continue
			}
			if s := scoreLayer(i); s > bestScore {
				best, bestScore = i, s
			}
		}
		return best
	}
	best, bestScore := cur, scoreLayer(cur)
	for i := range layers {
		if i == cur {
			continue
		}
		if s := scoreLayer(i); s > bestScore {
			best, bestScore = i, s
		}
	}
	if best == cur {
		return -1 // nowhere strictly better: stay
	}
	return best
}

// testDirNames are directory segments that mark test placement. "spec" is
// the Ruby convention; the plural "specs" is left out — it usually means
// specification documents, not tests.
var testDirNames = map[string]bool{
	"test": true, "tests": true, "testing": true, "e2e": true,
	"spec": true, "__tests__": true, "__test__": true,
}

// testTitleStems are title tokens that mark a test-only bucket.
var testTitleStems = map[string]bool{
	"test": true, "tests": true, "testing": true,
	"spec": true, "specs": true, "e2e": true,
}

// affinityStopwords are glue words ignored in name matching.
var affinityStopwords = map[string]bool{
	"and": true, "or": true, "the": true, "of": true,
	"for": true, "to": true, "with": true, "its": true,
	"api": true,
}

// isTestPath reports whether a path is a test file by anchored naming
// convention: a test suffix (foo.test.ts, foo_test.go), a test directory
// (e2e/, __tests__/), or a test prefix (test_login.py). Substring matches
// do not count — src/testing-utils.ts and src/contest.ts are not tests.
func isTestPath(p string) bool {
	base := path.Base(p)
	lower := strings.ToLower(base)
	for _, suf := range []string{".test.", ".spec.", "_test.", "-test.", ".e2e."} {
		if strings.Contains(lower, suf) {
			return true
		}
	}
	if strings.HasSuffix(lower, ".test") || strings.HasSuffix(lower, ".spec") {
		return true
	}
	for _, pre := range []string{"test_", "spec_"} {
		if strings.HasPrefix(lower, pre) {
			return true
		}
	}
	for _, seg := range strings.Split(strings.ToLower(p), "/") {
		if testDirNames[seg] {
			return true
		}
	}
	return false
}

// isTestOnlyTitle reports whether a layer title is a test bucket rather
// than a capability ("End-to-End Integration Testing" yes; a feature that
// happens to test things keeps its non-test files, so this only ever
// excludes reassignment targets and drops emptied buckets).
func isTestOnlyTitle(title string) bool {
	for _, tok := range wordTokens(title) {
		if testTitleStems[tok] {
			return true
		}
	}
	return false
}

// testStem strips test markers from a test file's basename, leaving the
// behavior name: e2e/finalization.spec.ts → "finalization",
// src/player/controls.test.ts → "controls".
func testStem(p string) string {
	base := strings.ToLower(path.Base(p))
	if i := strings.Index(base, "."); i >= 0 {
		base = base[:i]
	}
	for _, m := range []string{"_test", "-test", "_spec", "-spec", ".test", ".spec"} {
		base = strings.TrimSuffix(base, m)
	}
	for _, m := range []string{"test_", "spec_"} {
		base = strings.TrimPrefix(base, m)
	}
	return base
}

// fileStem is the plain basename without extension.
func fileStem(p string) string {
	base := path.Base(p)
	if i := strings.Index(base, "."); i >= 0 {
		return strings.ToLower(base[:i])
	}
	return strings.ToLower(base)
}

// wordTokens splits on non-letters/digits, dropping stopwords and stubs
// shorter than 3 runes ("a", "ui", version numbers).
func wordTokens(s string) []string {
	var out []string
	for _, tok := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		if len([]rune(tok)) < 3 || affinityStopwords[tok] {
			continue
		}
		out = append(out, tok)
	}
	return out
}

// sharedLeadingDirs counts common leading path segments: src/player/x and
// src/player/y share 2. The first segment of each side is also skipped
// once, so a tests-mirror-src layout still matches: tests/finalize/x and
// src/finalize/y share 1 through the mirror.
func sharedLeadingDirs(a, b string) int {
	best := leadingDirs(a, b)
	if d := leadingDirs(stripFirst(a), stripFirst(b)); d > best {
		best = d
	}
	return best
}

func leadingDirs(a, b string) int {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(as)-1 && n < len(bs)-1 && as[n] == bs[n] {
		n++
	}
	return n
}

// stripFirst drops the path's first segment ("tests/", "src/", "e2e/").
func stripFirst(p string) string {
	if i := strings.Index(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// sharedTokens counts distinct stem tokens with a match in text. Tokens
// match exactly or by shared prefix of 4+ runes, so "finalizer" finds
// "finalization" and "share" finds "sharing" without stemming dictionaries.
func sharedTokens(stem, text string) int {
	n := 0
	for _, h := range wordTokens(stem) {
		for _, tok := range wordTokens(text) {
			if h == tok || (len(h) >= 4 && len(tok) >= 4 && (strings.HasPrefix(h, tok) || strings.HasPrefix(tok, h))) {
				n++
				break
			}
		}
	}
	return n
}

// HydrateLayersJSON builds the public layers artifact with every
// deterministic field overwritten from the manifest: layer IDs assigned in
// order, per-file path/status/counts, totals, and generated/lockfile
// display hints. The overview risk is intentionally empty — preliminary
// triage only; the security pass reports impact. The overview summary and
// hunk summaries stay empty here — the describe pass writes them.
// Model input is limited to titles, descriptions, and grouping.
func HydrateLayersJSON(m DiffManifest, g GroupingOutput) (*changestack.LayersJSON, error) {
	var out strictLayers
	for i, l := range g.Layers {
		layer := strictLayersLayer{ID: i + 1, Title: l.Title, Description: l.Description}
		for _, f := range l.Files {
			mf, ok := m.FileByID(f.ID)
			if !ok {
				return nil, fmt.Errorf("file id %q missing from manifest", f.ID)
			}
			entry := strictLayersFile{
				Path:    mf.Path,
				Status:  mf.Status,
				Added:   mf.Added,
				Deleted: mf.Deleted,
				Summary: f.Summary,
			}
			for _, s := range f.Summaries {
				entry.HunkSummaries = append(entry.HunkSummaries, strictHunkSummary{
					Start:    s.Lines[0],
					End:      s.Lines[1],
					Severity: s.Severity,
					Text:     s.Text,
				})
			}
			layer.Files = append(layer.Files, entry)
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
