// Package changestack builds the "change stack" view model consumed by the web
// UI: an ordered stack of layers (capability-level units of work), per-file
// diff sections, diagrams, security findings and a blast-radius graph.
//
// Diff sections are produced mechanically from the unified diff — a faithful
// Go port of the UI clone's scripts/parse-diff.mjs, so rows, collapsed runs,
// the 900-row cap and whitespace-only detection render exactly like the clone.
// Layer groupings, summaries, findings, diagrams and the blast graph come from
// the optional JSON files produced offline by the review pipeline
// (layers-output.json / findings-output.json); without them every changed file
// lands in a single "All changes" layer.
package changestack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---------- view model (JSON-shaped for the web UI) ----------

// HunkSummary is one per-hunk change summary from the layering pass: a
// new-file line range, an attention severity for the human reviewer, and
// the text. Rendered in the file's Summaries list; never a finding.
type HunkSummary struct {
	Start    int    `json:"start"`
	End      int    `json:"end"`
	Severity string `json:"severity"`
	Text     string `json:"text"`
}

// File is one changed file inside a layer. Diff carries the file's raw
// unified diff — the frontend parses, aligns, and highlights it; the server
// never ships prebuilt row models.
type File struct {
	Path           string        `json:"path"`
	Lang           string        `json:"lang"`
	Status         string        `json:"status"`
	Added          int           `json:"added"`
	Deleted        int           `json:"deleted"`
	Binary         bool          `json:"binary"`
	WhitespaceOnly bool          `json:"whitespaceOnly"`
	Summary        string        `json:"summary,omitempty"`
	Hunks          []HunkRange   `json:"hunks,omitempty"`
	HunkSummaries  []HunkSummary `json:"hunkSummaries,omitempty"`
	Diff           string        `json:"diff"`
	// MaybeIgnored marks alert-layer files classified by suggestion rather
	// than by an exact .gitignore match (heuristic generated-artifact
	// pattern or AI flag from the layering pass).
	MaybeIgnored bool `json:"maybeIgnored,omitempty"`
}

// HunkRange is one changed hunk of the file, in new-file line numbers. A
// deletion-only hunk collapses to the insertion point (NewEnd == NewStart).
// Derived deterministically from the diff's @@ headers — never from a model.
type HunkRange struct {
	NewStart int `json:"newStart"`
	NewEnd   int `json:"newEnd"`
}

// Diagram is a sequence diagram shown on a layer's Diagrams view.
type Diagram struct {
	Title        string        `json:"title"`
	Participants []Participant `json:"participants"`
	Messages     []Message     `json:"messages"`
}

// Participant is one lifeline in a sequence diagram.
type Participant struct {
	Name string `json:"name"`
}

// Message is one arrow in a sequence diagram.
type Message struct {
	From  int    `json:"from"`
	To    int    `json:"to"`
	Label string `json:"label"`
	Self  bool   `json:"self,omitempty"`
}

// Layer is one capability-level unit of work.
type Layer struct {
	ID          int       `json:"id"`
	Title       string    `json:"title"`
	ShortTitle  string    `json:"shortTitle"`
	Description string    `json:"description"`
	Findings    int       `json:"findings"`
	Critical    int       `json:"critical,omitempty"`
	Major       int       `json:"major,omitempty"`
	Minor       int       `json:"minor,omitempty"`
	Trivial     int       `json:"trivial,omitempty"`
	Additions   int       `json:"additions"`
	Deletions   int       `json:"deletions"`
	Files       []File    `json:"files"`
	Diagrams    []Diagram `json:"diagrams"`
}

// SecurityConcern is a security finding highlighted on the blast-radius page.
type SecurityConcern struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Severity string   `json:"severity"`
	Status   string   `json:"status"`
	Files    []string `json:"files"`
	LayerID  int      `json:"layerId"`
	Extra    string   `json:"extra,omitempty"`
	Evidence []string `json:"evidence"`
}

// BlastStat is one counter in the blast-radius header.
type BlastStat struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

// BlastNode is a card in the blast-radius graph.
type BlastNode struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"` // "layer" | "file"
	Title      string   `json:"title"`
	Sub        string   `json:"sub,omitempty"`
	X          int      `json:"x"`
	Y          int      `json:"y"`
	W          int      `json:"w,omitempty"`
	Lines      int      `json:"lines,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Dependents int      `json:"dependents,omitempty"`
	Security   []string `json:"security,omitempty"`
	Impact     string   `json:"impact,omitempty"`
	Stack      int      `json:"stack,omitempty"`
	FilePath   string   `json:"filePath,omitempty"`
	LayerID    int      `json:"layerId,omitempty"`
	Why        string   `json:"why,omitempty"`
}

// BlastEdge is a dependency arrow in the blast-radius graph.
type BlastEdge struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Kind       string `json:"kind"`
	Label      string `json:"label,omitempty"`
	Badge      string `json:"badge,omitempty"`
	Confidence string `json:"confidence,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// Finding is a review finding shown on the overview page.
type Finding struct {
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

// Chip is a small labeled badge on the summary card.
type Chip struct {
	Label string `json:"label"`
	Tone  string `json:"tone"`
}

// PR fills the header / overview identity card.
type PR struct {
	Title      string `json:"title"`
	StackTitle string `json:"stackTitle"`
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	Owner      string `json:"owner"`
	Branch     string `json:"branch"`
	TotalFiles int    `json:"totalFiles"`
	OpenedBy   string `json:"openedBy"`
	Updated    string `json:"updated"`
	State      string `json:"state"`
}

// Stats powers the three stat cards on the overview page.
type Stats struct {
	Layers struct {
		Count  int    `json:"count"`
		Note   string `json:"note"`
		Active int    `json:"active"`
	} `json:"layers"`
	Files struct {
		Count   int    `json:"count"`
		Added   string `json:"added"`
		Removed string `json:"removed"`
	} `json:"files"`
	Severity struct {
		Count    int `json:"count"`
		Critical int `json:"critical"`
		Major    int `json:"major"`
		Minor    int `json:"minor"`
		Trivial  int `json:"trivial"`
	} `json:"severity"`
}

// Summary is the "what changed / why it matters" card.
type Summary struct {
	WhatChanged  string `json:"whatChanged"`
	WhyItMatters string `json:"whyItMatters"`
	Chips        []Chip `json:"chips"`
}

// PreMergeChecks is the overview card; local review collects none.
type PreMergeChecks struct {
	Severity string   `json:"severity"`
	Heading  string   `json:"heading"`
	Sub      string   `json:"sub"`
	Failed   []string `json:"failed"`
	Passing  int      `json:"passing"`
}

// SecurityReview is the security architecture review card.
type SecurityReview struct {
	Risk       string `json:"risk"`
	Assessment string `json:"assessment"`
	Scope      string `json:"scope"`
}

// ConcernIn is one security concern from the findings pass.
type ConcernIn struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Severity string   `json:"severity"`
	Status   string   `json:"status"`
	Files    []string `json:"files"`
	LayerID  int      `json:"layerId"`
	Evidence []string `json:"evidence"`
}

// BlastNodeIn is one graph node from the findings pass.
type BlastNodeIn struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Title      string   `json:"title"`
	Sub        string   `json:"sub"`
	Lines      int      `json:"lines"`
	Tags       []string `json:"tags"`
	Dependents int      `json:"dependents"`
	Security   []string `json:"security"`
	Impact     string   `json:"impact"`
	Stack      int      `json:"stack"`
	FilePath   string   `json:"filePath"`
	LayerID    int      `json:"layerId"`
	Why        string   `json:"why"`
}

// ActivityCounts is the counter row on the activity card.
type ActivityCounts struct {
	Comments     int `json:"comments"`
	CodeRabbit   int `json:"coderabbit"`
	Commits      int `json:"commits"`
	Housekeeping int `json:"housekeeping"`
}

// Activity is the overview activity card.
type Activity struct {
	Counts ActivityCounts `json:"counts"`
	Items  []ActivityItem `json:"items"`
}

// ActivityItem is one row on the activity card.
type ActivityItem struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	When  string `json:"when"`
}

// Stack is the whole change-stack view model served to the web UI.
type Stack struct {
	PR            PR                `json:"pr"`
	OverviewStats Stats             `json:"overviewStats"`
	Summary       Summary           `json:"summary"`
	Findings      []Finding         `json:"findings"`
	PreMerge      PreMergeChecks    `json:"preMergeChecks"`
	Security      SecurityReview    `json:"securityReview"`
	Activity      Activity          `json:"activity"`
	Layers        []Layer           `json:"layers"`
	Concerns      []SecurityConcern `json:"securityConcerns"`
	BlastStats    []BlastStat       `json:"blastStats"`
	BlastNodes    []BlastNode       `json:"blastNodes"`
	BlastEdges    []BlastEdge       `json:"blastEdges"`
}

// Summarized returns a copy of the stack whose layer files carry metadata only
// (paths, counts, summaries) and no diff text. It backs the overview
// endpoint; the full per-file diff is served per layer by FullLayer.
func (s *Stack) Summarized() *Stack {
	out := *s
	out.Layers = make([]Layer, len(s.Layers))
	for i, layer := range s.Layers {
		shallow := layer
		shallow.Files = make([]File, len(layer.Files))
		for j, f := range layer.Files {
			f.Diff = ""
			shallow.Files[j] = f
		}
		if shallow.Diagrams == nil {
			shallow.Diagrams = []Diagram{}
		}
		out.Layers[i] = shallow
	}
	return &out
}

// FullLayer returns the layer with the given id including diff sections.
// FullFile returns one file — with full diff sections — from whichever layer
// holds it. Powers the layer-independent per-file files view.
func (s *Stack) FullFile(path string) (File, bool) {
	for i := range s.Layers {
		for _, f := range s.Layers[i].Files {
			if f.Path == path {
				return f, true
			}
		}
	}
	return File{}, false
}

func (s *Stack) FullLayer(id int) (Layer, bool) {
	for _, layer := range s.Layers {
		if layer.ID == id {
			if layer.Files == nil {
				layer.Files = []File{}
			}
			if layer.Diagrams == nil {
				layer.Diagrams = []Diagram{}
			}
			return layer, true
		}
	}
	return Layer{}, false
}

// ---------- input JSON (review pipeline output) ----------

// LayersJSON is the shape of layers-output.json: the LLM layering pass.
// GitIgnored is optional: paths the pass flags as generated or local-only.
// Absent in older artifacts — nil means the pass offered no suggestions.
type LayersJSON struct {
	Layers []struct {
		ID          int    `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Files       []struct {
			Path          string        `json:"path"`
			Status        string        `json:"status"`
			Added         int           `json:"added"`
			Deleted       int           `json:"deleted"`
			Summary       string        `json:"summary"`
			HunkSummaries []HunkSummary `json:"hunkSummaries"`
		} `json:"files"`
	} `json:"layers"`
	GitIgnored []struct {
		Path   string `json:"path"`
		Reason string `json:"reason"`
	} `json:"gitignored"`
	Overview struct {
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
	} `json:"overview"`
}

// BlastStatIn is one counter in the blast-radius header.
type BlastStatIn struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

// SecurityBlastIn is the blast-radius graph from a security pass.
type SecurityBlastIn struct {
	Stats []BlastStatIn `json:"stats"`
	Nodes []BlastNodeIn `json:"nodes"`
	Edges []BlastEdge   `json:"edges"`
}

// SecurityIn is the security analysis: architecture concerns plus the blast
// graph. Shared by FindingsJSON (merged pipeline output) and SecurityOutput
// (the standalone security pass).
type SecurityIn struct {
	Concerns []ConcernIn     `json:"concerns"`
	Blast    SecurityBlastIn `json:"blast"`
}

// DiagramMessageIn is one arrow in a sequence diagram.
type DiagramMessageIn struct {
	From  int    `json:"from"`
	To    int    `json:"to"`
	Label string `json:"label"`
	Self  bool   `json:"self"`
}

// DiagramDetailIn is one sequence diagram.
type DiagramDetailIn struct {
	Title        string             `json:"title"`
	Participants []string           `json:"participants"`
	Messages     []DiagramMessageIn `json:"messages"`
}

// LayerDiagramsIn groups a layer's sequence diagrams.
type LayerDiagramsIn struct {
	LayerID  int               `json:"layerId"`
	Diagrams []DiagramDetailIn `json:"diagrams"`
}

// FindingsJSON is the shape of findings-output.json: the merged review
// pipeline output the server consumes via --findings-json (review findings
// plus the security analysis and diagrams).
type FindingsJSON struct {
	Findings []Finding         `json:"findings"`
	Security SecurityIn        `json:"security"`
	Diagrams []LayerDiagramsIn `json:"diagrams"`
}

// SecurityOutput is the shape of security-output.json: the standalone
// security pass (architecture concerns, blast-radius graph, diagrams).
type SecurityOutput struct {
	Security SecurityIn        `json:"security"`
	Diagrams []LayerDiagramsIn `json:"diagrams"`
}

// ReviewOutput is the shape of review-output.json: the standalone strict
// code-review pass (inline findings only).
type ReviewOutput struct {
	Findings []Finding `json:"findings"`
}

// MergeFindings combines the security and review pass outputs into the merged
// findings shape the server consumes. Nil inputs yield empty sections.
func MergeFindings(security *SecurityOutput, review *ReviewOutput) *FindingsJSON {
	out := &FindingsJSON{}
	if security != nil {
		out.Security = security.Security
		out.Diagrams = security.Diagrams
	}
	if review != nil {
		out.Findings = review.Findings
	}
	if out.Findings == nil {
		out.Findings = []Finding{}
	}
	if out.Security.Concerns == nil {
		out.Security.Concerns = []ConcernIn{}
	}
	if out.Security.Blast.Stats == nil {
		out.Security.Blast.Stats = []BlastStatIn{}
	}
	if out.Security.Blast.Nodes == nil {
		out.Security.Blast.Nodes = []BlastNodeIn{}
	}
	if out.Security.Blast.Edges == nil {
		out.Security.Blast.Edges = []BlastEdge{}
	}
	if out.Diagrams == nil {
		out.Diagrams = []LayerDiagramsIn{}
	}
	return out
}

// LoadLayersJSON reads and validates a layers-output.json file.
func LoadLayersJSON(path string) (*LayersJSON, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	parsed, err := LoadLayersJSONReader(string(data))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return parsed, nil
}

// LoadLayersJSONReader parses layers JSON text and requires at least one layer.
func LoadLayersJSONReader(body string) (*LayersJSON, error) {
	var parsed LayersJSON
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return nil, fmt.Errorf("decode layers json: %w", err)
	}
	if len(parsed.Layers) == 0 {
		return nil, fmt.Errorf("layers json contains no layers")
	}
	return &parsed, nil
}

// LoadFindingsJSON reads a findings-output.json file. A missing file is not an
// error — findings simply stay empty — but a malformed one is.
func LoadFindingsJSON(path string) (*FindingsJSON, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &FindingsJSON{}, nil
		}
		return nil, err
	}
	parsed, err := LoadFindingsJSONReader(string(data))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return parsed, nil
}

// LoadFindingsJSONReader parses findings JSON text. Missing keys stay zero.
func LoadFindingsJSONReader(body string) (*FindingsJSON, error) {
	var parsed FindingsJSON
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return nil, fmt.Errorf("decode findings json: %w", err)
	}
	return &parsed, nil
}

// LoadSecurityJSONReader parses a security-output.json pass artifact.
// Missing keys stay zero so older or partial outputs still validate.
func LoadSecurityJSONReader(body string) (*SecurityOutput, error) {
	var parsed SecurityOutput
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return nil, fmt.Errorf("decode security json: %w", err)
	}
	return &parsed, nil
}

// LoadReviewJSONReader parses a review-output.json pass artifact (inline
// findings only). Missing keys stay zero.
func LoadReviewJSONReader(body string) (*ReviewOutput, error) {
	var parsed ReviewOutput
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return nil, fmt.Errorf("decode review json: %w", err)
	}
	return &parsed, nil
}

// ---------- diff parsing (port of scripts/parse-diff.mjs) ----------

type parsedHunk struct {
	oldStart, oldCount, newStart, newCount int
	rows                                   []parsedRow
}

type parsedRow struct {
	kind         string // "add" | "del" | "ctx"
	oldNo, newNo int
	text         string
}

type parsedFile struct {
	oldPath, path  string
	lang           string
	status         string
	added, deleted int
	binary         bool
	whitespaceOnly bool
	renamed        bool
	hunks          []parsedHunk
	rawDiff        string
}

func langOf(path string) string {
	ext := "txt"
	if m := langExt.FindStringSubmatch(path); m != nil {
		ext = strings.ToLower(m[1])
	}
	if lang, ok := langMap[ext]; ok {
		return lang
	}
	return "txt"
}

var langExt = regexp.MustCompile(`\.([a-z0-9]+)$`)

var langMap = map[string]string{
	"ts": "ts", "tsx": "tsx", "js": "ts", "jsx": "tsx", "json": "json", "md": "md",
	"yml": "yml", "yaml": "yml", "log": "log", "txt": "txt", "css": "css", "html": "html",
	"sh": "ts", "mjs": "ts", "png": "png", "jpg": "png", "svg": "xml", "lock": "txt",
	"go": "go", "rs": "rs", "py": "py", "rb": "rb", "java": "java",
}

var (
	diffGitRe = regexp.MustCompile(`^diff --git a/(.+?) b/(.+)$`)
	hunkRe    = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
)

// parseDiff ports scripts/parse-diff.mjs: it turns a unified diff into per-file
// render sections (collapsed context runs, 900-row cap, whitespace detection).
func parseDiff(raw string) []*parsedFile {
	lines := strings.Split(raw, "\n")
	files := []*parsedFile{}
	var cur *parsedFile

	newFile := func(oldP, newP string, status string, binary, isRename bool, renamePath string) {
		cur = &parsedFile{
			oldPath: oldP,
			path:    newP,
			status:  status,
			binary:  binary,
			renamed: isRename,
		}
		if renamePath != "" {
			cur.path = renamePath
		}
		if cur.path == "" {
			cur.path = oldP
		}
		cur.lang = langOf(cur.path)
		files = append(files, cur)
	}

	for i := 0; i < len(lines); {
		line := lines[i]
		if strings.HasPrefix(line, "diff --git ") {
			oldP, newP := "?", "?"
			if m := diffGitRe.FindStringSubmatch(line); m != nil {
				oldP, newP = m[1], m[2]
			}
			status := "modified"
			binary, isRename := false, false
			renamePath := ""
			j := i + 1
			for j < len(lines) && !strings.HasPrefix(lines[j], "diff --git ") {
				l := lines[j]
				// stop at the first hunk / file-marker line — the rest is patch body
				if strings.HasPrefix(l, "@@ ") || strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "+++ ") {
					break
				}
				if strings.HasPrefix(l, "new file mode") {
					status = "added"
				} else if strings.HasPrefix(l, "deleted file mode") {
					status = "deleted"
				} else if strings.HasPrefix(l, "rename from ") {
					isRename = true
				} else if strings.HasPrefix(l, "rename to ") {
					isRename = true
					renamePath = strings.TrimPrefix(l, "rename to ")
				} else if strings.HasPrefix(l, "Binary files") || strings.HasPrefix(l, "GIT binary patch") {
					binary = true
				}
				j++
			}
			if isRename {
				status = "renamed"
			}
			newFile(oldP, newP, status, binary, isRename, renamePath)
			i = j
			continue
		}
		if m := hunkRe.FindStringSubmatch(line); m != nil && cur != nil && !cur.binary {
			oldStart, _ := strconv.Atoi(m[1])
			oldCount, _ := strconv.Atoi(m[2])
			newStart, _ := strconv.Atoi(m[3])
			newCount, _ := strconv.Atoi(m[4])
			if m[2] == "" {
				oldCount = 1
			}
			if m[4] == "" {
				newCount = 1
			}
			h := parsedHunk{oldStart: oldStart, oldCount: oldCount, newStart: newStart, newCount: newCount}
			oldNo, newNo := oldStart, newStart
			i++
		hunkRows:
			for i < len(lines) && !strings.HasPrefix(lines[i], "diff --git ") && !strings.HasPrefix(lines[i], "@@ ") {
				l := lines[i]
				if strings.HasPrefix(l, "\\") {
					i++
					continue
				}
				switch {
				case strings.HasPrefix(l, "+"):
					h.rows = append(h.rows, parsedRow{kind: "add", newNo: newNo, text: l[1:]})
					newNo++
					cur.added++
				case strings.HasPrefix(l, "-"):
					h.rows = append(h.rows, parsedRow{kind: "del", oldNo: oldNo, text: l[1:]})
					oldNo++
					cur.deleted++
				case strings.HasPrefix(l, " "):
					h.rows = append(h.rows, parsedRow{kind: "ctx", oldNo: oldNo, newNo: newNo, text: l[1:]})
					oldNo++
					newNo++
				default:
					break hunkRows
				}
				i++
			}
			cur.hunks = append(cur.hunks, h)
			continue
		}
		i++
	}

	attachRawSections(raw, files)
	detectWhitespaceOnly(files)
	return files
}

var rawDiffSectionRe = regexp.MustCompile(`(?m)^diff --git `)

// attachRawSections captures each file's verbatim unified-diff section — the
// frontend parses, aligns, and highlights it client-side. It also flags
// modified files whose diff carries no hunks as "no-diff". File order and
// section order always agree (both follow the diff top to bottom); on any
// mismatch the capture is skipped rather than mis-attached.
func attachRawSections(raw string, files []*parsedFile) {
	idx := rawDiffSectionRe.FindAllStringIndex(raw, -1)
	if len(idx) != len(files) {
		return
	}
	for i, f := range files {
		start := idx[i][0]
		end := len(raw)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		f.rawDiff = raw[start:end]
		if !f.binary && len(f.hunks) == 0 && f.status != "added" {
			f.status = "no-diff"
		}
	}
}

// detectWhitespaceOnly ports the whitespace-only heuristic: every del/add pair
// differs by whitespace only.
func detectWhitespaceOnly(files []*parsedFile) {
	for _, f := range files {
		if f.status != "modified" || f.binary {
			continue
		}
		var dels, adds []string
		for _, h := range f.hunks {
			for _, r := range h.rows {
				if r.kind == "del" {
					dels = append(dels, r.text)
				}
				if r.kind == "add" {
					adds = append(adds, r.text)
				}
			}
		}
		if len(dels) == 0 || len(dels) != len(adds) {
			continue
		}
		only := true
		for k, d := range dels {
			if normalizeSpace(d) != normalizeSpace(adds[k]) {
				only = false
				break
			}
		}
		f.whitespaceOnly = only
	}
}

func normalizeSpace(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

// ---------- stack building (port of scripts/build-data-real.mjs) ----------

// RepoMeta fills the identity card from the live repository.
type RepoMeta struct {
	Repo     string // repository directory name
	Branch   string // checked-out branch
	BaseRef  string // base range under review, empty for working-tree mode
	UserName string // git user name, may be empty
	// Ignored lists diff paths that match the repo's ignore rules even
	// though they are tracked (git check-ignore --no-index). Files in this
	// set — plus heuristic generated-artifact matches — are pulled into the
	// "Should be git ignored" alert layer.
	Ignored map[string]bool
}

// hunkRangesOf derives new-file line ranges from parsed hunk headers. A
// deletion-only hunk (newCount == 0) collapses to the insertion point so the
// range still anchors somewhere in the file.
func hunkRangesOf(hs []parsedHunk) []HunkRange {
	if len(hs) == 0 {
		return nil
	}
	out := make([]HunkRange, 0, len(hs))
	for _, h := range hs {
		end := h.newStart + h.newCount - 1
		if end < h.newStart {
			end = h.newStart
		}
		out = append(out, HunkRange{NewStart: h.newStart, NewEnd: end})
	}
	return out
}

// maybeIgnoredDirPrefixes are well-known generated/artifact directories.
var maybeIgnoredDirPrefixes = []string{
	".playwright-mcp/", "dist/", "build/", "out/", "coverage/", ".next/",
	".nuxt/", ".cache/", "__snapshots__/", "node_modules/", "target/",
	".turbo/", "tmp/",
}

// maybeIgnoredBaseNames and maybeIgnoredSuffixes catch classic ignorable
// files (env secrets, OS junk, logs, editor scratch).
var maybeIgnoredBaseNames = []string{
	".ds_store", "thumbs.db", ".env", ".env.local", ".env.development",
	".env.production",
}
var maybeIgnoredSuffixes = []string{".log", ".tmp", ".swp", ".bak", ".tsbuildinfo"}

// MaybeGitIgnored heuristically reports whether a path looks like a
// generated or machine-written artifact that belongs in .gitignore. Exact
// matches come from the repo's own rules (meta.Ignored), never from here.
// Shared with the review pipeline so hunk sketches skip the same noise the
// alert layer collects.
func MaybeGitIgnored(path string) bool {
	clean := strings.TrimPrefix(strings.ToLower(path), "./")
	for _, d := range maybeIgnoredDirPrefixes {
		if strings.HasPrefix(clean, d) {
			return true
		}
	}
	base := clean
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	for _, n := range maybeIgnoredBaseNames {
		if base == n {
			return true
		}
	}
	for _, s := range maybeIgnoredSuffixes {
		if strings.HasSuffix(base, s) {
			return true
		}
	}
	return false
}

// extractGitIgnoredLayer pulls files that should be gitignored — exact
// matches against the repo's ignore rules, heuristic generated-artifact
// matches, or AI flags from the layering pass (ai, a path set; unknown
// paths are ignored since only files present in layers are visited) — out
// of their layers into one trailing alert layer. The layer is only created
// when at least one such file is present, so it stays a pure signal:
// seeing it means something ignorable reached the review.
func extractGitIgnoredLayer(layers []Layer, ignored map[string]bool, ai map[string]bool) []Layer {
	alert := Layer{
		Title:      "Should be git ignored",
		ShortTitle: "Gitignored?",
		Description: "These files match ignore rules, common generated-artifact patterns, or were flagged by the review AI as generated or local-only, but are part of the review diff. " +
			"Untrack them (git rm --cached) or refine .gitignore so reviews stay about real source.",
		Files:    []File{},
		Diagrams: []Diagram{},
	}
	out := make([]Layer, 0, len(layers)+1)
	for _, l := range layers {
		kept := make([]File, 0, len(l.Files))
		for _, f := range l.Files {
			exact := ignored[f.Path]
			maybe := MaybeGitIgnored(f.Path) || ai[f.Path]
			if exact || maybe {
				f.MaybeIgnored = !exact
				alert.Files = append(alert.Files, f)
			} else {
				kept = append(kept, f)
			}
		}
		if len(l.Files) > 0 && len(kept) == 0 {
			continue // the whole layer was ignorable files
		}
		l.Files = kept
		out = append(out, l)
	}
	if len(alert.Files) == 0 {
		return layers
	}
	next := 0
	for _, l := range out {
		if l.ID > next {
			next = l.ID
		}
	}
	alert.ID = next + 1
	return append(out, alert)
}

// normalizeAdditionalLayers owns the "Additional changes" section
// (QALAMIO-74): whatever the layering data contains, the assembled stack
// carries at most one catch-all, host-titled, holding every file the model
// routed to a catch-all variant plus everything uncovered, deduplicated by
// path. It sits dead last, directly below the "Should be git ignored"
// alert, and disappears entirely when it holds no files — a fully
// categorized diff shows no hollow bucket. The layering prompt keeps
// routing housekeeping files there; the section's existence and contents
// no longer depend on model compliance.
func normalizeAdditionalLayers(layers []Layer) []Layer {
	var main, ignored []Layer
	var extra *Layer
	for _, l := range layers {
		switch strings.ToLower(strings.TrimSpace(l.Title)) {
		case "should be git ignored":
			ignored = append(ignored, l)
		case "additional changes":
			if extra == nil {
				l.Title = "Additional changes"
				l.ShortTitle = "Additional changes"
				if strings.TrimSpace(l.Description) == "" {
					l.Description = "Changed files not covered by the capability layers."
				}
				hosted := l
				extra = &hosted
				continue
			}
			seen := make(map[string]bool, len(extra.Files))
			for _, f := range extra.Files {
				seen[f.Path] = true
			}
			for _, f := range l.Files {
				if !seen[f.Path] {
					extra.Files = append(extra.Files, f)
					seen[f.Path] = true
				}
			}
		default:
			main = append(main, l)
		}
	}
	out := make([]Layer, 0, len(layers))
	out = append(out, main...)
	out = append(out, ignored...)
	if extra != nil && len(extra.Files) > 0 {
		out = append(out, *extra)
	}
	return out
}

// describeWhatChanged prefers the layering pass's own summary — written in
// domain language by the prompt — over the mechanical layer-title
// enumeration, which reads as a parts list on large diffs. Either way it
// closes with the review scope, so file/layer counts are never lost.
func describeWhatChanged(layers []Layer, totalFiles int, modelSummary string) string {
	if s := strings.TrimSpace(modelSummary); s != "" {
		return s + " " + scopeLine(totalFiles, len(layers))
	}
	return summarizeWhatChanged(layers, totalFiles)
}

// scopeLine closes a summary with the review scope ("Across 359 files in 17
// layers.").
func scopeLine(totalFiles, layerCount int) string {
	files := "1 file"
	if totalFiles != 1 {
		files = fmt.Sprintf("%d files", totalFiles)
	}
	layers := "1 layer"
	if layerCount != 1 {
		layers = fmt.Sprintf("%d layers", layerCount)
	}
	return fmt.Sprintf("Across %s in %s.", files, layers)
}

// summarizeWhatChanged enumerates the largest capability layers so the
// overview says what actually changed instead of one model sentence.
// Catch-all buckets (Additional changes, All changes, Should be git
// ignored) are not capabilities: skipped in the enumeration, counted in
// the totals.
func summarizeWhatChanged(layers []Layer, totalFiles int) string {
	type sized struct {
		title string
		files int
	}
	var caps []sized
	for _, l := range layers {
		t := strings.TrimSpace(l.Title)
		switch strings.ToLower(t) {
		case "additional changes", "all changes", "should be git ignored":
			continue
		}
		if t == "" {
			continue
		}
		caps = append(caps, sized{title: t, files: len(l.Files)})
	}
	if len(caps) == 0 {
		return fmt.Sprintf("Working tree changes across %d files.", totalFiles)
	}
	sort.Slice(caps, func(i, j int) bool {
		if caps[i].files != caps[j].files {
			return caps[i].files > caps[j].files
		}
		return caps[i].title < caps[j].title
	})
	if len(caps) > 5 {
		caps = caps[:5]
	}
	names := make([]string, 0, len(caps))
	for _, c := range caps {
		names = append(names, strings.ToLower(c.title))
	}
	var b strings.Builder
	b.WriteString("The change touches ")
	for i, n := range names {
		if i > 0 {
			if i == len(names)-1 {
				b.WriteString(" and ")
			} else {
				b.WriteString(", ")
			}
		}
		b.WriteString(n)
	}
	fmt.Fprintf(&b, " across %d files in %d layers.", totalFiles, len(layers))
	return b.String()
}

func countNoun(n int, noun string) string {
	if n == 0 {
		return "no " + noun + "s"
	}
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

var findingSevRank = map[string]int{"critical": 0, "major": 1, "minor": 2, "trivial": 3}

// summarizeWhyItMatters rolls the top review findings and security
// concerns into an impact statement. Every noun comes from a finding or
// concern title — nothing is invented. With no findings yet (passes still
// running) it says so instead of the static triage line.
func summarizeWhyItMatters(findings []Finding, concerns []ConcernIn) string {
	ordered := make([]Finding, len(findings))
	copy(ordered, findings)
	sort.Slice(ordered, func(i, j int) bool {
		ri := findingSevRank[strings.ToLower(ordered[i].Severity)]
		rj := findingSevRank[strings.ToLower(ordered[j].Severity)]
		if ri != rj {
			return ri < rj
		}
		if ordered[i].File != ordered[j].File {
			return ordered[i].File < ordered[j].File
		}
		return ordered[i].Line < ordered[j].Line
	})
	crit, major := 0, 0
	var names []string
	for _, f := range ordered {
		sev := strings.ToLower(f.Severity)
		switch sev {
		case "critical":
			crit++
		case "major":
			major++
		}
		if len(names) < 3 && f.Title != "" && (sev == "critical" || sev == "major") {
			names = append(names, f.Title)
		}
	}
	var concernNames []string
	concernCount := 0
	for _, c := range concerns {
		if !strings.EqualFold(c.Severity, "high") && !strings.EqualFold(c.Severity, "critical") {
			continue
		}
		concernCount++
		if len(concernNames) < 2 && c.Title != "" {
			concernNames = append(concernNames, c.Title)
		}
	}
	if crit == 0 && major == 0 && concernCount == 0 {
		if len(findings) == 0 && len(concerns) == 0 {
			return "The security and review passes have not reported yet — impact assessment lands with their findings."
		}
		return fmt.Sprintf("No critical or major findings; %d minor notes worth a look.", len(findings)+len(concerns))
	}
	var b strings.Builder
	parts := []string{}
	if crit > 0 {
		parts = append(parts, countNoun(crit, "critical"))
	}
	if major > 0 {
		parts = append(parts, countNoun(major, "major"))
	}
	if len(parts) == 0 {
		b.WriteString("No critical or major review findings")
	} else {
		b.WriteString("Review flagged ")
		b.WriteString(strings.Join(parts, ", "))
		b.WriteString(" finding")
		if crit+major != 1 {
			b.WriteString("s")
		}
	}
	if len(names) > 0 {
		b.WriteString(": ")
		b.WriteString(strings.Join(names, "; "))
	}
	if concernCount > 0 {
		b.WriteString("; plus ")
		b.WriteString(countNoun(concernCount, "security concern"))
		if len(concernNames) > 0 {
			b.WriteString(": ")
			b.WriteString(strings.Join(concernNames, "; "))
		}
	}
	b.WriteString(".")
	return b.String()
}

// DiffPaths lists the changed paths of a raw unified diff, in order.
func DiffPaths(raw string) []string {
	out := make([]string, 0, 64)
	for _, f := range parseDiff(raw) {
		out = append(out, f.path)
	}
	return out
}

// Build merges the parsed diff with the optional pipeline JSON into a Stack.
// layers and findings may be nil.
func Build(raw string, layers *LayersJSON, findings *FindingsJSON, meta RepoMeta) *Stack {
	parsed := parseDiff(raw)
	if findings == nil {
		findings = &FindingsJSON{}
	}
	if len(findings.Findings) > 0 {
		NormalizeFindingLines(raw, findings.Findings)
	}

	parsedByPath := make(map[string]*parsedFile, len(parsed))
	added, removed := 0, 0
	for _, f := range parsed {
		parsedByPath[f.path] = f
		added += f.added
		removed += f.deleted
	}

	stack := &Stack{}

	// ---- layers
	var uncovered []*parsedFile
	if layers != nil {
		covered := make(map[string]bool)
		for _, jl := range layers.Layers {
			layer := Layer{
				ID:          jl.ID,
				Title:       jl.Title,
				ShortTitle:  shortTitle(jl.Title),
				Description: jl.Description,
				Diagrams:    []Diagram{},
			}
			for _, jf := range jl.Files {
				p := parsedByPath[jf.Path]
				if p == nil {
					// Not part of the live diff anymore (the branch moved on
					// since the layering data was produced) — skip it.
					continue
				}
				status := jf.Status
				if status != "renamed" {
					status = p.status
				}
				layer.Files = append(layer.Files, File{
					Path:           jf.Path,
					Lang:           p.lang,
					Status:         status,
					Added:          p.added,
					Deleted:        p.deleted,
					Binary:         p.binary,
					WhitespaceOnly: p.whitespaceOnly,
					Summary:        jf.Summary,
					Hunks:          hunkRangesOf(p.hunks),
					HunkSummaries:  jf.HunkSummaries,
					Diff:           p.rawDiff,
				})
				covered[jf.Path] = true
			}
			if len(layer.Files) > 0 {
				stack.Layers = append(stack.Layers, layer)
			}
		}
		for _, f := range parsed {
			if !covered[f.path] {
				uncovered = append(uncovered, f)
			}
		}
	} else {
		uncovered = parsed
	}
	if len(uncovered) > 0 {
		// Without pipeline JSON the single layer holds the whole live diff;
		// with JSON it catches files the layering data did not cover. The
		// model usually emits its own "Additional changes" layer (the prompt
		// requires one) — uncovered files merge there instead of creating a
		// same-titled duplicate.
		title := "Additional changes"
		description := "Changed files not covered by the layering data."
		if layers == nil {
			title = "All changes"
			description = "Live working tree diff versus HEAD. Provide --layers-json to group these files into capability layers."
		}
		idx := -1
		if layers != nil {
			for i := range stack.Layers {
				if strings.EqualFold(strings.TrimSpace(stack.Layers[i].Title), title) {
					idx = i
					break
				}
			}
		}
		if idx == -1 {
			stack.Layers = append(stack.Layers, Layer{
				ID:          nextLayerID(layers),
				Title:       title,
				ShortTitle:  title,
				Description: description,
				Files:       []File{},
				Diagrams:    []Diagram{},
			})
			idx = len(stack.Layers) - 1
		}
		for _, f := range uncovered {
			stack.Layers[idx].Files = append(stack.Layers[idx].Files, File{
				Path:           f.path,
				Lang:           f.lang,
				Status:         f.status,
				Added:          f.added,
				Deleted:        f.deleted,
				Binary:         f.binary,
				WhitespaceOnly: f.whitespaceOnly,
				Hunks:          hunkRangesOf(f.hunks),
				Diff:           f.rawDiff,
			})
		}
	}

	// ---- "Should be git ignored" alert layer
	var aiIgnored map[string]bool
	if layers != nil && len(layers.GitIgnored) > 0 {
		aiIgnored = make(map[string]bool, len(layers.GitIgnored))
		for _, g := range layers.GitIgnored {
			if g.Path != "" {
				aiIgnored[g.Path] = true
			}
		}
	}
	stack.Layers = extractGitIgnoredLayer(stack.Layers, meta.Ignored, aiIgnored)
	stack.Layers = normalizeAdditionalLayers(stack.Layers)
	if len(stack.Layers) == 0 {
		// No layers JSON and an empty diff: one empty placeholder layer keeps
		// the UI shape stable.
		stack.Layers = []Layer{{
			ID:          1,
			Title:       "All changes",
			ShortTitle:  "All changes",
			Description: "No differences between the working tree and HEAD.",
			Files:       []File{},
			Diagrams:    []Diagram{},
		}}
	}

	// ---- diagrams from the findings pass
	for _, d := range findings.Diagrams {
		for i := range stack.Layers {
			if stack.Layers[i].ID != d.LayerID {
				continue
			}
			for _, gd := range d.Diagrams {
				diagram := Diagram{Title: gd.Title, Participants: []Participant{}, Messages: []Message{}}
				for _, name := range gd.Participants {
					diagram.Participants = append(diagram.Participants, Participant{Name: name})
				}
				for _, gm := range gd.Messages {
					diagram.Messages = append(diagram.Messages, Message{From: gm.From, To: gm.To, Label: gm.Label, Self: gm.Self})
				}
				stack.Layers[i].Diagrams = append(stack.Layers[i].Diagrams, diagram)
			}
			break
		}
	}

	// ---- findings rollup (file-based, so counts match where blocks render)
	// The findings JSON's layerId can drift from the live grouping when the
	// branch moved on; anchor each finding to the layer that actually holds
	// its file. Findings whose file is no longer in the diff are dropped —
	// they would render nowhere.
	layerByPath := map[string]int{}
	for i := range stack.Layers {
		for _, f := range stack.Layers[i].Files {
			layerByPath[f.Path] = i
		}
	}
	liveFindings := make([]Finding, 0, len(findings.Findings))
	for _, f := range findings.Findings {
		if _, changed := parsedByPath[f.File]; !changed {
			continue
		}
		liveFindings = append(liveFindings, f)
		if i, ok := layerByPath[f.File]; ok {
			stack.Layers[i].Findings++
			switch f.Severity {
			case "critical":
				stack.Layers[i].Critical++
			case "major":
				stack.Layers[i].Major++
			case "minor":
				stack.Layers[i].Minor++
			case "trivial":
				stack.Layers[i].Trivial++
			}
		}
	}

	// ---- severity counts + findings (all, for inline diff rendering)
	bySeverity := map[string]int{}
	for _, f := range liveFindings {
		bySeverity[f.Severity]++
	}
	stack.Findings = liveFindings
	sort.Slice(stack.Findings, func(i, j int) bool {
		if stack.Findings[i].File != stack.Findings[j].File {
			return stack.Findings[i].File < stack.Findings[j].File
		}
		return stack.Findings[i].Line < stack.Findings[j].Line
	})

	// ---- summary + chips
	risk := "Unknown risk"
	var chips []Chip
	if layers != nil {
		stack.Summary.WhatChanged = describeWhatChanged(stack.Layers, len(parsed), layers.Overview.Summary.WhatChanged)
		stack.Summary.WhyItMatters = summarizeWhyItMatters(liveFindings, findings.Security.Concerns)
		// The layering artifact's risk stays empty by design (preliminary
		// triage); never let that blank out the rendered badge.
		if r := strings.TrimSpace(layers.Overview.Summary.Risk); r != "" {
			risk = r
		}
	} else {
		stack.Summary.WhatChanged = fmt.Sprintf("Working tree changes across %d files.", len(parsed))
		stack.Summary.WhyItMatters = "No layering or review data was provided for this diff. Run the review pipeline and pass --layers-json / --findings-json to see capability layers, findings and the blast-radius graph."
	}
	if bySeverity["critical"] > 0 {
		chips = append(chips, Chip{Label: fmt.Sprintf("%d Critical", bySeverity["critical"]), Tone: "red"})
	}
	if bySeverity["trivial"] > 0 {
		chips = append(chips, Chip{Label: fmt.Sprintf("%d Trivial", bySeverity["trivial"]), Tone: "neutral"})
	}
	// Empty labels render as empty pills — drop them instead.
	for _, c := range []Chip{{Label: risk, Tone: "orange"}} {
		if strings.TrimSpace(c.Label) != "" {
			chips = append(chips, c)
		}
	}
	stack.Summary.Chips = chips

	// ---- stat cards
	layersWithFindings := 0
	for _, l := range stack.Layers {
		if l.Findings > 0 {
			layersWithFindings++
		}
	}
	stack.OverviewStats.Layers.Count = len(stack.Layers)
	stack.OverviewStats.Layers.Note = fmt.Sprintf("%d layers carry findings", layersWithFindings)
	stack.OverviewStats.Layers.Active = layersWithFindings
	stack.OverviewStats.Files.Count = len(parsed)
	stack.OverviewStats.Files.Added = "+" + formatCount(added)
	stack.OverviewStats.Files.Removed = "−" + formatCount(removed)
	stack.OverviewStats.Severity.Count = len(stack.Findings)
	stack.OverviewStats.Severity.Critical = bySeverity["critical"]
	stack.OverviewStats.Severity.Major = bySeverity["major"]
	stack.OverviewStats.Severity.Minor = bySeverity["minor"]
	stack.OverviewStats.Severity.Trivial = bySeverity["trivial"]

	// ---- identity card
	openedBy := meta.UserName
	if openedBy == "" {
		openedBy = "you"
	}
	title, stackTitle := "Working tree review", "Local changes in "+meta.Repo
	if meta.BaseRef != "" {
		title = "Branch review"
		stackTitle = branchCompareLabel(meta.BaseRef, meta.Branch)
	}
	stack.PR = PR{
		Title:      title,
		StackTitle: stackTitle,
		Repo:       meta.Repo,
		Number:     1,
		Owner:      "local",
		Branch:     meta.Branch,
		TotalFiles: len(parsed),
		OpenedBy:   openedBy,
		Updated:    "just now",
		State:      "Open",
	}

	// ---- static-ish overview cards
	stack.PreMerge = PreMergeChecks{
		Severity: "Trivial",
		Heading:  "Pre-merge checks are not collected for local review.",
		Sub:      "",
		Failed:   []string{},
		Passing:  0,
	}
	stack.Security = SecurityReview{
		Risk:       risk,
		Assessment: stack.Summary.WhyItMatters,
		Scope:      "Security findings mapped to layers and shared components.",
	}
	stack.Activity.Counts = ActivityCounts{}
	stack.Activity.Items = []ActivityItem{{Kind: "pr", Title: stack.PR.Title, When: stack.PR.Updated}}

	// ---- security concerns
	for _, c := range findings.Security.Concerns {
		concern := SecurityConcern{
			ID:       c.ID,
			Title:    c.Title,
			Detail:   c.Detail,
			Severity: c.Severity,
			Status:   c.Status,
			Files:    c.Files,
			LayerID:  c.LayerID,
			Evidence: c.Evidence,
		}
		if concern.Status == "" {
			concern.Status = "Observed"
		}
		if concern.Severity == "" {
			concern.Severity = "High"
		}
		if len(c.Files) > 1 {
			concern.Extra = fmt.Sprintf("+ %d more", len(c.Files)-1)
		}
		if concern.Evidence == nil {
			concern.Evidence = []string{}
		}
		if concern.Files == nil {
			concern.Files = []string{}
		}
		stack.Concerns = append(stack.Concerns, concern)
	}
	if stack.Concerns == nil {
		stack.Concerns = []SecurityConcern{}
	}

	// ---- blast radius
	stack.BlastStats = defaultBlastStats()
	for _, s := range findings.Security.Blast.Stats {
		for i := range stack.BlastStats {
			if stack.BlastStats[i].Label == s.Label {
				stack.BlastStats[i].Count = s.Count
			}
		}
	}
	stack.BlastNodes = layoutBlastNodes(findings.Security.Blast.Nodes, stack.Layers)
	stack.BlastEdges = normalizeBlastEdges(findings.Security.Blast.Edges)
	if stack.BlastEdges == nil {
		stack.BlastEdges = []BlastEdge{}
	}

	// ---- per-layer diffstats (files already carry their own counts)
	for i := range stack.Layers {
		for _, f := range stack.Layers[i].Files {
			stack.Layers[i].Additions += f.Added
			stack.Layers[i].Deletions += f.Deleted
		}
	}
	return stack
}

// layoutBlastNodes ports the auto-layout from build-data-real.mjs: layers in a
// compact two-column grid, file nodes in rows underneath. When the findings
// pass provided no nodes, layer cards are synthesized so the graph still shows
// the stack.
func layoutBlastNodes(nodes []BlastNodeIn, layers []Layer) []BlastNode {
	out := []BlastNode{}
	layerCount := 0
	for _, n := range nodes {
		if n.Kind == "layer" {
			layerCount++
		}
	}
	fileRows := (layerCount + 1) / 2
	if fileRows < 1 {
		fileRows = 1
	}

	fileIdx := 0
	for i, n := range nodes {
		var x, y int
		if n.Kind == "layer" {
			layerIdx := 0
			for j := 0; j < i; j++ {
				if nodes[j].Kind == "layer" {
					layerIdx++
				}
			}
			x = 480 + (layerIdx%2)*330
			y = 40 + (layerIdx/2)*260
		} else {
			x = 480 + (fileIdx%4)*230
			y = 40 + fileRows*260 + 80 + (fileIdx/4)*150
			fileIdx++
		}
		w := 180
		if n.Kind == "layer" {
			w = 230
		}
		node := BlastNode{
			ID:         n.ID,
			Kind:       n.Kind,
			Title:      n.Title,
			Sub:        n.Sub,
			X:          x,
			Y:          y,
			W:          w,
			Lines:      n.Lines,
			Tags:       n.Tags,
			Dependents: n.Dependents,
			Security:   n.Security,
			Impact:     n.Impact,
			Stack:      n.Stack,
			FilePath:   n.FilePath,
			LayerID:    n.LayerID,
			Why:        n.Why,
		}
		if node.Kind == "" {
			node.Kind = "layer"
		}
		if node.Impact == "" {
			node.Impact = "changed"
		}
		if node.Stack == 0 {
			node.Stack = 1
		}
		out = append(out, node)
	}

	if len(nodes) == 0 {
		// Synthesize layer cards so the blast page reflects the stack.
		for i, layer := range layers {
			lines := 0
			for _, f := range layer.Files {
				lines += f.Added + f.Deleted
			}
			var security []string
			if layer.Critical > 0 || layer.Findings > 0 {
				for _, f := range layer.Files {
					security = append(security, f.Path)
					if len(security) >= 3 {
						break
					}
				}
			}
			node := BlastNode{
				ID:       fmt.Sprintf("n%d", layer.ID),
				Kind:     "layer",
				Title:    layer.Title,
				Sub:      fmt.Sprintf("%d files", len(layer.Files)),
				X:        480 + (i%2)*330,
				Y:        40 + (i/2)*260,
				W:        230,
				Lines:    lines,
				Security: security,
				Impact:   "changed",
				Stack:    1,
				LayerID:  layer.ID,
				Why:      layer.Description,
			}
			out = append(out, node)
		}
	}
	enrichBlastNodes(out, layers)
	return out
}

// enrichBlastNodes fills LayerID, FilePath and Why when the findings pass
// left them blank, so the UI inspector can link every card back to its layer
// and file without requiring a regenerated findings JSON.
func enrichBlastNodes(out []BlastNode, layers []Layer) {
	layerByID := map[int]*Layer{}
	fileLayer := map[string]int{}
	var allPaths []string
	for i := range layers {
		layerByID[layers[i].ID] = &layers[i]
		for _, f := range layers[i].Files {
			fileLayer[f.Path] = layers[i].ID
			allPaths = append(allPaths, f.Path)
		}
	}
	for i := range out {
		n := &out[i]
		if n.Kind == "layer" {
			if n.LayerID == 0 {
				if id, ok := parseLayerNodeID(n.ID); ok {
					n.LayerID = id
				}
			}
			if n.Why == "" {
				if l, ok := layerByID[n.LayerID]; ok && l.Description != "" {
					n.Why = l.Description
				}
			}
			continue
		}
		// File cards: resolve the full repo path from the short title so
		// "Open in layer" and evidence grouping keep working on old JSON.
		if n.FilePath == "" && n.Title != "" {
			n.FilePath = resolveBlastFilePath(n.Title, allPaths)
		}
		if n.LayerID == 0 && n.FilePath != "" {
			if id, ok := fileLayer[n.FilePath]; ok {
				n.LayerID = id
			}
		}
	}
}

// parseLayerNodeID reads the conventional n<layerId> node id.
func parseLayerNodeID(id string) (int, bool) {
	if len(id) < 2 || id[0] != 'n' {
		return 0, false
	}
	v, err := strconv.Atoi(id[1:])
	if err != nil {
		return 0, false
	}
	return v, true
}

// resolveBlastFilePath matches a short file-node title (basename or
// symbol-qualified name) against the live diff paths. Exact matches win;
// a unique basename match is accepted; ambiguous titles stay unresolved.
func resolveBlastFilePath(title string, paths []string) string {
	t := strings.TrimSpace(title)
	if t == "" {
		return ""
	}
	for _, p := range paths {
		if p == t {
			return p
		}
	}
	base := t
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	if idx := strings.Index(base, " "); idx >= 0 {
		base = base[:idx]
	}
	var match string
	count := 0
	for _, p := range paths {
		if p == t || strings.HasSuffix(p, "/"+base) || p == base {
			match = p
			count++
		}
	}
	if count == 1 {
		return match
	}
	return ""
}

// normalizeBlastEdges defaults missing edge kinds and keeps the graph
// renderable when the findings pass omits optional relationship metadata.
func normalizeBlastEdges(edges []BlastEdge) []BlastEdge {
	out := make([]BlastEdge, 0, len(edges))
	for _, e := range edges {
		switch e.Kind {
		case "changed", "upstream", "downstream", "impacted":
		default:
			e.Kind = "changed"
		}
		out = append(out, e)
	}
	return out
}

func defaultBlastStats() []BlastStat {
	return []BlastStat{
		{Label: "Changed"},
		{Label: "Upstream"},
		{Label: "Downstream"},
		{Label: "Potentially Impacted"},
	}
}

func nextLayerID(layers *LayersJSON) int {
	if layers == nil {
		return 1
	}
	max := 0
	for _, l := range layers.Layers {
		if l.ID > max {
			max = l.ID
		}
	}
	return max + 1
}

// branchCompareLabel renders a base range as "head vs base" (e.g.
// "main...HEAD" + branch "mohd/changes" → "mohd/changes vs main").
func branchCompareLabel(baseRef, branch string) string {
	label := strings.TrimSpace(baseRef)
	label = strings.TrimSuffix(label, "...HEAD")
	label = strings.TrimSuffix(label, "..."+branch)
	label = strings.ReplaceAll(label, "...", " vs ")
	if label == "" {
		label = baseRef
	}
	return branch + " vs " + label
}

func shortTitle(title string) string {
	runes := []rune(title)
	if len(runes) > 30 {
		trimmed := strings.TrimRight(string(runes[:28]), " ")
		return trimmed + "…"
	}
	return title
}

func formatCount(n int) string {
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var out []string
	for len(s) > 3 {
		out = append([]string{s[len(s)-3:]}, out...)
		s = s[:len(s)-3]
	}
	out = append([]string{s}, out...)
	return strings.Join(out, ",")
}

// Revision returns a stable hash of the diff text and the pipeline JSON files,
// used by the server to cache built stacks and by the UI to detect changes.
func Revision(raw string, layersPath, findingsPath string) string {
	h := sha256.New()
	h.Write([]byte(raw))
	for _, p := range []string{layersPath, findingsPath} {
		if st, err := os.Stat(p); err == nil {
			fmt.Fprintf(h, "%s:%d:%d", p, st.Size(), st.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// NormalizeFindingLines repairs review-finding anchors in place. Reviewer
// models sometimes report positions counted in the concatenated diff document
// instead of per-file new-file line numbers (symptom: line numbers beyond the
// file's real length — e.g. line 1542 in a 300-line file). The raw diff text
// is exactly the document the model saw, so document offsets map back
// deterministically: every raw line inside a hunk anchors to a file line
// (new-file number for context/addition rows, old-file number for deletions).
// Plausible per-file anchors are kept; document offsets are remapped to the
// real file+line; anything unmappable clamps to the nearest hunk anchor in the
// claimed file.
func NormalizeFindingLines(raw string, findings []Finding) {
	type anchor struct {
		file string
		line int
	}
	type fileSpan struct {
		newLines int // highest new-file line number in this file's hunks
		docMin   int // first raw line (1-based) inside the file's hunks
		docMax   int // last raw line inside the file's hunks
	}
	lines := strings.Split(raw, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1] // artifact of the trailing newline, not a row
	}
	docAnchor := make(map[int]anchor, len(lines))
	spans := map[string]*fileSpan{}
	curFile := ""
	curSpan := (*fileSpan)(nil)
	inHunk := false
	oldNo, newNo := 0, 0
	for i, ln := range lines {
		doc := i + 1
		switch {
		case strings.HasPrefix(ln, "diff --git "):
			inHunk = false
			curFile, curSpan = "", nil
		case strings.HasPrefix(ln, "+++ "):
			path := strings.TrimPrefix(strings.TrimSpace(ln[3:]), "b/")
			if path != "" && path != "/dev/null" {
				sp := spans[path]
				if sp == nil {
					sp = &fileSpan{}
					spans[path] = sp
				}
				curFile, curSpan = path, sp
			}
		case strings.HasPrefix(ln, "@@ "):
			if o, n, ok := hunkStarts(ln); ok {
				inHunk = true
				oldNo, newNo = o, n
			}
		case inHunk:
			if curSpan != nil {
				if curSpan.docMin == 0 {
					curSpan.docMin = doc
				}
				curSpan.docMax = doc
				line := newNo
				if strings.HasPrefix(ln, "-") {
					line = oldNo
				}
				if line > 0 {
					docAnchor[doc] = anchor{curFile, line}
				}
				if newNo-1 > curSpan.newLines {
					curSpan.newLines = newNo - 1
				}
			}
			switch {
			case ln == "" || ln[0] == ' ':
				oldNo++
				newNo++
			case ln[0] == '+':
				newNo++
			case ln[0] == '-':
				oldNo++
			}
		}
	}
	for gi := range findings {
		f := &findings[gi]
		if f.File == "" || f.Line <= 0 {
			continue
		}
		if sp, ok := spans[f.File]; ok && f.Line <= sp.newLines {
			continue // plausible per-file anchor; keep it
		}
		if a, ok := docAnchor[f.Line]; ok {
			f.File, f.Line = a.file, a.line
			continue
		}
		// Clamp to the nearest hunk anchor in the claimed file.
		sp, ok := spans[f.File]
		if !ok || sp.docMin == 0 {
			continue
		}
		target := f.Line
		if target < sp.docMin {
			target = sp.docMin
		}
		if target > sp.docMax {
			target = sp.docMax
		}
		best, bestDist := 0, 1<<30
		for d := sp.docMin; d <= sp.docMax; d++ {
			a, ok := docAnchor[d]
			if !ok || a.file != f.File {
				continue
			}
			dist := d - target
			if dist < 0 {
				dist = -dist
			}
			if dist < bestDist {
				best, bestDist = d, dist
			}
		}
		if best != 0 {
			a := docAnchor[best]
			f.File, f.Line = a.file, a.line
		}
	}
}

// hunkStarts parses "@@ -a,b +c,d @@" into its old/new start numbers.
func hunkStarts(ln string) (oldStart, newStart int, ok bool) {
	f := strings.Fields(ln)
	if len(f) < 3 || f[0] != "@@" {
		return 0, 0, false
	}
	num := func(s string) int {
		s = strings.TrimPrefix(s, "-")
		s = strings.TrimPrefix(s, "+")
		if i := strings.IndexByte(s, ','); i >= 0 {
			s = s[:i]
		}
		n, _ := strconv.Atoi(s)
		return n
	}
	return num(f[1]), num(f[2]), true
}
