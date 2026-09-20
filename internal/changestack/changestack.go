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

// Row is one logical diff line. Type is "ctx", "add" or "del"; the JSON shape
// matches the UI clone's DiffRow union. OldCode/NewCode are always emitted
// (possibly "") — an omitted key would become undefined in the UI and crash
// the syntax highlighter on legitimately empty added lines.
type Row struct {
	Type    string `json:"type"`
	OldNo   int    `json:"oldNo,omitempty"`
	NewNo   int    `json:"newNo,omitempty"`
	OldCode string `json:"oldCode"`
	NewCode string `json:"newCode"`
}

// Section is either a collapsed bar ("collapsed", Count unmodified lines) or a
// run of rendered rows ("rows").
type Section struct {
	Type  string `json:"type"`
	Count int    `json:"count,omitempty"`
	Rows  []Row  `json:"rows,omitempty"`
}

// File is one changed file inside a layer.
type File struct {
	Path           string    `json:"path"`
	Lang           string    `json:"lang"`
	Status         string    `json:"status"`
	Added          int       `json:"added"`
	Deleted        int       `json:"deleted"`
	Binary         bool      `json:"binary"`
	WhitespaceOnly bool      `json:"whitespaceOnly"`
	Summary        string    `json:"summary,omitempty"`
	Sections       []Section `json:"sections"`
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
}

// BlastEdge is a dependency arrow in the blast-radius graph.
type BlastEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Kind  string `json:"kind"`
	Label string `json:"label,omitempty"`
	Badge string `json:"badge,omitempty"`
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
// (paths, counts, summaries) and no diff sections. It backs the overview
// endpoint; full sections are served per layer by FullLayer.
func (s *Stack) Summarized() *Stack {
	out := *s
	out.Layers = make([]Layer, len(s.Layers))
	for i, layer := range s.Layers {
		shallow := layer
		shallow.Files = make([]File, len(layer.Files))
		for j, f := range layer.Files {
			f.Sections = []Section{}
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
type LayersJSON struct {
	Layers []struct {
		ID          int    `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Files       []struct {
			Path    string `json:"path"`
			Status  string `json:"status"`
			Added   int    `json:"added"`
			Deleted int    `json:"deleted"`
			Summary string `json:"summary"`
		} `json:"files"`
	} `json:"layers"`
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

// FindingsJSON is the shape of findings-output.json: the findings/blast pass.
type FindingsJSON struct {
	Findings []Finding `json:"findings"`
	Security struct {
		Concerns []ConcernIn `json:"concerns"`
		Blast    struct {
			Stats []struct {
				Label string `json:"label"`
				Count int    `json:"count"`
			} `json:"stats"`
			Nodes []BlastNodeIn `json:"nodes"`
			Edges []BlastEdge   `json:"edges"`
		} `json:"blast"`
	} `json:"security"`
	Diagrams []struct {
		LayerID  int `json:"layerId"`
		Diagrams []struct {
			Title        string   `json:"title"`
			Participants []string `json:"participants"`
			Messages     []struct {
				From  int    `json:"from"`
				To    int    `json:"to"`
				Label string `json:"label"`
				Self  bool   `json:"self"`
			} `json:"messages"`
		} `json:"diagrams"`
	} `json:"diagrams"`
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
	sections       []Section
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

	buildSections(files)
	detectWhitespaceOnly(files)
	return files
}

const (
	contextRun = 8
	maxRows    = 900
)

// buildSections ports the section builder: walk hunks, insert collapsed bars
// between hunks, collapse context runs longer than 8 lines, cap at 900 rows.
func buildSections(files []*parsedFile) {
	for _, f := range files {
		if f.binary || len(f.hunks) == 0 {
			// Empty slice (not nil): the UI iterates sections unconditionally.
			f.sections = []Section{}
			if !f.binary && len(f.hunks) == 0 {
				if f.status != "added" {
					f.status = "no-diff"
				}
			}
			continue
		}
		sections := []Section{}
		prevOldEnd, prevNewEnd := 0, 0
		rendered := 0
		truncated := false

		flushCtx := func(run []parsedRow) {
			if len(run) == 0 {
				return
			}
			if run[0].kind == "ctx" {
				k := 0
				for k < len(run) {
					end := k + contextRun
					if end > len(run) {
						end = len(run)
					}
					rows := make([]Row, 0, end-k)
					for _, r := range run[k:end] {
						rows = append(rows, Row{Type: "ctx", OldNo: r.oldNo, NewNo: r.newNo, OldCode: r.text, NewCode: r.text})
					}
					sections = append(sections, Section{Type: "rows", Rows: rows})
					k = end
					if k < len(run) {
						count := len(run) - k
						if count > contextRun {
							count = contextRun
						}
						sections = append(sections, Section{Type: "collapsed", Count: count})
					}
				}
			} else {
				rows := make([]Row, 0, len(run))
				for _, r := range run {
					if r.kind == "add" {
						rows = append(rows, Row{Type: "add", NewNo: r.newNo, NewCode: r.text})
					} else {
						rows = append(rows, Row{Type: "del", OldNo: r.oldNo, OldCode: r.text})
					}
				}
				sections = append(sections, Section{Type: "rows", Rows: rows})
			}
			rendered += len(run)
		}

		for hi, h := range f.hunks {
			if hi > 0 {
				gap := h.oldStart - prevOldEnd
				if gap < 0 {
					gap = 0
				}
				gapN := h.newStart - prevNewEnd
				if gapN < 0 {
					gapN = 0
				}
				if gapN > gap {
					gap = gapN
				}
				if gap > 0 {
					sections = append(sections, Section{Type: "collapsed", Count: gap})
				}
			}
			run := []parsedRow{}
			for _, row := range h.rows {
				if rendered >= maxRows {
					truncated = true
					break
				}
				if len(run) > 0 && run[len(run)-1].kind != row.kind {
					if row.kind == "ctx" || run[0].kind == "ctx" {
						flushCtx(run)
						run = []parsedRow{}
					}
				}
				run = append(run, row)
			}
			flushCtx(run)
			if truncated {
				break
			}
			prevOldEnd = h.oldStart + h.oldCount
			prevNewEnd = h.newStart + h.newCount
		}
		if truncated {
			remaining := f.added + f.deleted - rendered
			if remaining > 0 {
				if remaining < 1 {
					remaining = 1
				}
				sections = append(sections, Section{Type: "collapsed", Count: remaining})
			}
		}
		f.sections = sections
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
		for _, s := range f.sections {
			if s.Type != "rows" {
				continue
			}
			for _, r := range s.Rows {
				if r.Type == "del" {
					dels = append(dels, r.OldCode)
				}
				if r.Type == "add" {
					adds = append(adds, r.NewCode)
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
}

// Build merges the parsed diff with the optional pipeline JSON into a Stack.
// layers and findings may be nil.
func Build(raw string, layers *LayersJSON, findings *FindingsJSON, meta RepoMeta) *Stack {
	parsed := parseDiff(raw)
	if findings == nil {
		findings = &FindingsJSON{}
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
					Sections:       p.sections,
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
		// with JSON it catches files the layering data did not cover.
		title := "Additional changes"
		description := "Changed files not covered by the layering data."
		if layers == nil {
			title = "All changes"
			description = "Live working tree diff versus HEAD. Provide --layers-json to group these files into capability layers."
		}
		layer := Layer{
			ID:          nextLayerID(layers),
			Title:       title,
			ShortTitle:  title,
			Description: description,
			Files:       []File{},
			Diagrams:    []Diagram{},
		}
		for _, f := range uncovered {
			layer.Files = append(layer.Files, File{
				Path:           f.path,
				Lang:           f.lang,
				Status:         f.status,
				Added:          f.added,
				Deleted:        f.deleted,
				Binary:         f.binary,
				WhitespaceOnly: f.whitespaceOnly,
				Sections:       f.sections,
			})
		}
		stack.Layers = append(stack.Layers, layer)
	}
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
		stack.Summary.WhatChanged = layers.Overview.Summary.WhatChanged
		stack.Summary.WhyItMatters = layers.Overview.Summary.WhyItMatters
		risk = layers.Overview.Summary.Risk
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
	chips = append(chips, Chip{Label: risk, Tone: "orange"})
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
	stack.BlastEdges = findings.Security.Blast.Edges
	if stack.BlastEdges == nil {
		stack.BlastEdges = []BlastEdge{}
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
			}
			out = append(out, node)
		}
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
