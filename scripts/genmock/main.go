// Command genmock regenerates the mock fixtures from the real diff fixture
// (internal/server/web/fixtures/diff-example) using the production
// internal/gitdiff parser, so mock mode always carries the exact session JSON
// shape the live API serves.
//
// It emits three artifacts:
//   - internal/server/web/fixtures/mock-session.js — window.MOCK_SESSION
//   - internal/server/web/fixtures/walkthrough-scaffold.json — mechanical
//     scaffold: one patch per hunk (file+hunk, new-side range) + heuristic
//     layers array. Input for hand/curated finishing.
//   - internal/server/web/fixtures/walkthrough.json — full spec-v3 walkthrough:
//     the five fixed layers, every patch assigned exactly once, curated rich
//     summaries for the biggest patches (table below), findings, risk.
//
// Usage (from the repo root):
//
//	GOCACHE=/private/tmp/letsreview-gocache go run ./scripts/genmock
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

const (
	diffPath         = "internal/server/web/fixtures/diff-example"
	sessionOutPath   = "internal/server/web/fixtures/mock-session.js"
	scaffoldOutPath  = "internal/server/web/fixtures/walkthrough-scaffold.json"
	walkthroughOutPt = "internal/server/web/fixtures/walkthrough.json"
)

type sessionMock struct {
	ID      string            `json:"id"`
	Title   string            `json:"title"`
	Request map[string]string `json:"request"`
	Files   []gitdiff.File    `json:"files"`
	Summary string            `json:"summary"`
	Stats   map[string]int    `json:"stats"`
}

type scaffoldPatch struct {
	FilePath   string `json:"filePath"`
	HunkIndex  int    `json:"hunkIndex"`
	StartLine  int    `json:"startLine"`
	EndLine    int    `json:"endLine"`
	Additions  int    `json:"additions"`
	Deletions  int    `json:"deletions"`
	Summary    string `json:"summary"`
	LayerGuess string `json:"layerGuess"`
}

type scaffoldLayer struct {
	Order int      `json:"order"`
	Key   string   `json:"key"`
	Files []string `json:"files"`
}

type scaffold struct {
	DiffHash   string          `json:"diffHash"`
	Backend    string          `json:"backend"`
	Model      string          `json:"model"`
	Truncated  bool            `json:"truncated"`
	Layers     []scaffoldLayer `json:"layers"`
	Patches    []scaffoldPatch `json:"patches"`
	LayerFiles map[string]int  `json:"layerFileCounts"`
}

type patchRef struct {
	FilePath  string `json:"filePath"`
	HunkIndex int    `json:"hunkIndex"`
}

type layer struct {
	Order       int        `json:"order"`
	Key         string     `json:"key"`
	Label       string     `json:"label"`
	Icon        string     `json:"icon"`
	Description string     `json:"description"`
	Patches     []patchRef `json:"patches"`
}

type walkthroughPatch struct {
	FilePath    string `json:"filePath"`
	HunkIndex   int    `json:"hunkIndex"`
	StartLine   int    `json:"startLine"`
	EndLine     int    `json:"endLine"`
	LayerKey    string `json:"layerKey"`
	Summary     string `json:"summary"`
	Explanation string `json:"explanation"`
}

type finding struct {
	ID         string `json:"id"`
	FilePath   string `json:"filePath"`
	StartLine  int    `json:"startLine"`
	EndLine    int    `json:"endLine"`
	Severity   string `json:"severity"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Suggestion string `json:"suggestion"`
}

type walkthrough struct {
	DiffHash    string             `json:"diffHash"`
	Backend     string             `json:"backend"`
	Model       string             `json:"model"`
	Risk        risk               `json:"risk"`
	Layers      []layer            `json:"layers"`
	Patches     []walkthroughPatch `json:"patches"`
	Findings    []finding          `json:"findings"`
	GeneratedAt string             `json:"generatedAt"`
	DurationMs  int64              `json:"durationMs"`
	Truncated   bool               `json:"truncated"`
}

type risk struct {
	Level     string `json:"level"`
	Rationale string `json:"rationale"`
}

type categoryDef struct{ Key, Label, Icon, Description string }

var layerDefs = []categoryDef{
	{"shell", "Product shell and canonical sharing", "🖥", "App shell, library, sharing links, and access surfaces"},
	{"recording", "Recording, recovery, and finalization", "🎥", "Capture pipeline, interruption recovery, and finalize flow"},
	{"media", "Media, analytics, and transcription", "🎞", "Playback, captions, editing, comments, and analytics"},
	{"validation", "Validation, snapshots, and design handoff", "✅", "Unit/e2e coverage, specs, and operational config"},
	{"additional", "Additional changes", "📦", "Everything else that does not fit a domain layer"},
}

// curated holds rich summary/explanation pairs for the biggest patches,
// written after reading the actual hunks in the fixture diff.
var curated = map[string][2]string{
	"app/routes/_index.tsx#0": {
		"Rebuilds the marketing landing route",
		"New hero with an SVG logo mark, feature bullets, capability grid, stats flourish, and themed CTA sections — the whole route is re-laid-out on the design-system tokens.",
	},
	"app/components/sharing/ShareDialog.tsx#9": {
		"Renders the share manager body",
		"Access-mode select with an inline password row, the canonical link input with copy/rotate buttons, permission toggles, and skeleton/error states replace the old link-list dialog.",
	},
	"app/routes/finalize.$projectId.tsx#7": {
		"Rebuilds the finalize screen",
		"Verified-segment summary, step progress, the resumable status banner, success/failure navigation timers, and the start button flow move onto the new shell layout.",
	},
	"app/components/shell/AppShell.tsx#5": {
		"Reworks the sidebar",
		"Folder rows with inline creation and hint state, storage quota footer, shared-view filtering, and the responsive collapse of the sidebar into the shell grid.",
	},
	"app/components/player/Controls.tsx#5": {
		"Restyles the player control bar",
		"Ghost buttons, styled range inputs, a captions menu with active state, and visibility driven by the player's auto-hide overlay.",
	},
	"app/routes/share.$token.tsx#0": {
		"Rebuilds the shared-video watch page",
		"Token-addressed page assembles player, CTA overlay, comments, analytics, details, and trim panel from the token payload, with relative dates and share affordances.",
	},
	"app/components/player/Player.tsx#3": {
		"Wires captions into the player",
		"Caption track elements fetch VTT leases, the text-track bridge reports selection changes, and the controls' captions menu reflects enabled/selected state.",
	},
	"tests/view-events.test.ts#2": {
		"Trims view-event collector tests",
		"Drops cases for removed analytics payload paths; remaining coverage focuses on the collector's batching and flush behavior.",
	},
	"app/components/recorder/InterruptionBanner.tsx#0": {
		"Deletes the standalone interruption banner",
		"Interruption recovery now lives in the finalize route's resume banner, so the recorder overlay component is removed outright.",
	},
	"app/components/recorder/ControlBar.tsx#2": {
		"Themes the recorder control bar",
		"Record/stop/pause controls move to the new button tokens with durability-indicator hooks and tighter disabled states.",
	},
	"app/components/recovery/RecoveryDetails.tsx#1": {
		"Expands recovery details",
		"Per-segment status rows, retry affordances, and expanded diagnostics for interrupted recording sessions.",
	},
	"app/components/recorder/SetupPanel.tsx#5": {
		"Adds plain-language capture errors",
		"Maps NotReadable/Security/Overconstrained and missing-API failures to guidance that explains the empty project was discarded and how to retry.",
	},
	"src/server/routes/share-links.ts#6": {
		"Adds applyVideoAccessUpdate",
		"Validated access-mode and capability-flag updates (allowDownload/allowComments/allowEmbedding) with strict boolean/enum checks before persistence.",
	},
	"src/recorder/recorder-project.ts#11": {
		"Adds time-based segment rotation",
		"Seals the open segment after segmentRotationMs and uploads sealed bytes while recording continues; rotation is skipped while paused or interrupted.",
	},
	"tests/share-links.test.ts#13": {
		"Covers share-token metadata",
		"Asserts canonical static-token creation, hash parity with videos.share_token_hash, and metadata returned for token-addressed lookups.",
	},
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "genmock:", err)
		os.Exit(1)
	}
}

func run() error {
	raw, err := os.ReadFile(filepath.Clean(diffPath))
	if err != nil {
		return fmt.Errorf("read diff fixture: %w", err)
	}
	digest := sha256.Sum256(raw)
	diffHash := hex.EncodeToString(digest[:])

	files := gitdiff.ParseUnified(string(raw))
	additions, deletions := 0, 0
	for _, file := range files {
		additions += file.Additions
		deletions += file.Deletions
	}

	if err := writeSession(files, len(files), additions, deletions); err != nil {
		return err
	}
	patches := collectPatches(files)
	if err := writeScaffold(diffHash, files, patches); err != nil {
		return err
	}
	if err := writeWalkthrough(diffHash, patches); err != nil {
		return err
	}

	fmt.Printf("genmock: %d files (+%d/-%d), %d patches, diffHash %s\n", len(files), additions, deletions, len(patches), diffHash[:12])
	return nil
}

func writeSession(files []gitdiff.File, count, additions, deletions int) error {
	session := sessionMock{
		ID:      "mock-session",
		Title:   "Working tree",
		Request: map[string]string{"mode": "working"},
		Files:   files,
		Summary: fmt.Sprintf("%d files", count),
		Stats:   map[string]int{"files": count, "additions": additions, "deletions": deletions},
	}
	encoded, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal session: %w", err)
	}
	header := fmt.Sprintf("// Generated by scripts/genmock from %s — do not edit by hand.\n", diffPath)
	body := fmt.Sprintf("window.MOCK_SESSION = %s;\n", encoded)
	if err := os.WriteFile(filepath.Clean(sessionOutPath), []byte(header+body), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", sessionOutPath, err)
	}
	return nil
}

type patchKey struct {
	path      string
	hunkIndex int
}

func collectPatches(files []gitdiff.File) map[patchKey]scaffoldPatch {
	patches := map[patchKey]scaffoldPatch{}
	for _, file := range files {
		for i, hunk := range file.Hunks {
			adds, dels := 0, 0
			start, end := 0, 0
			for _, line := range hunk.Lines {
				switch line.Kind {
				case "add":
					adds++
					if line.NewNumber > 0 && (start == 0 || line.NewNumber < start) {
						start = line.NewNumber
					}
					if line.NewNumber > end {
						end = line.NewNumber
					}
				case "del":
					dels++
				case "ctx":
					if line.NewNumber > 0 {
						if start == 0 || line.NewNumber < start {
							start = line.NewNumber
						}
						if line.NewNumber > end {
							end = line.NewNumber
						}
					}
				}
			}
			key := patchKey{file.Path, i}
			patches[key] = scaffoldPatch{
				FilePath:   file.Path,
				HunkIndex:  i,
				StartLine:  start,
				EndLine:    end,
				Additions:  adds,
				Deletions:  dels,
				Summary:    fmt.Sprintf("Hunk %d · +%d/−%d", i+1, adds, dels),
				LayerGuess: assignLayer(file.Path),
			}
		}
	}
	return patches
}

func writeScaffold(diffHash string, files []gitdiff.File, patches map[patchKey]scaffoldPatch) error {
	byLayer := map[string][]scaffoldPatch{}
	layerFiles := map[string][]string{}
	for _, file := range files {
		key := assignLayer(file.Path)
		layerFiles[key] = append(layerFiles[key], file.Path)
		for i := range file.Hunks {
			p := patches[patchKey{file.Path, i}]
			byLayer[key] = append(byLayer[key], p)
		}
	}

	layers := make([]scaffoldLayer, 0, len(layerDefs))
	layerFileCounts := map[string]int{}
	for _, def := range layerDefs {
		layers = append(layers, scaffoldLayer{Order: defOrder(def.Key), Key: def.Key, Files: layerFiles[def.Key]})
		layerFileCounts[def.Key] = len(layerFiles[def.Key])
	}

	all := make([]scaffoldPatch, 0, len(patches))
	for _, file := range files {
		for i := range file.Hunks {
			all = append(all, patches[patchKey{file.Path, i}])
		}
	}

	out := scaffold{
		DiffHash: diffHash, Backend: "opencode", Model: "zai/glm-5.3-flash", Truncated: false,
		Layers: layers, Patches: all, LayerFiles: layerFileCounts,
	}
	encoded, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal scaffold: %w", err)
	}
	if err := os.WriteFile(filepath.Clean(scaffoldOutPath), append(encoded, '\n'), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", scaffoldOutPath, err)
	}
	return nil
}

func defOrder(key string) int {
	for i, def := range layerDefs {
		if def.Key == key {
			return i + 1
		}
	}
	return 99
}

func writeWalkthrough(diffHash string, patches map[patchKey]scaffoldPatch) error {
	layerPatches := map[string][]patchRef{}
	walkPatches := make([]walkthroughPatch, 0, len(patches))

	// deterministic order: layerDefs order, then scaffold map iteration is
	// avoided by walking layerDefs and collecting per layer.
	assigned := map[patchKey]bool{}
	for _, def := range layerDefs {
		l := layer{Order: defOrder(def.Key), Key: def.Key, Label: def.Label, Icon: def.Icon, Description: def.Description, Patches: []patchRef{}}
		for key, p := range patches {
			if p.LayerGuess != def.Key {
				continue
			}
			summary, explanation := curated[p.FilePath+"#"+fmt.Sprint(p.HunkIndex)][0], curated[p.FilePath+"#"+fmt.Sprint(p.HunkIndex)][1]
			if summary == "" {
				summary = p.Summary
			}
			l.Patches = append(l.Patches, patchRef{FilePath: p.FilePath, HunkIndex: p.HunkIndex})
			walkPatches = append(walkPatches, walkthroughPatch{
				FilePath: p.FilePath, HunkIndex: p.HunkIndex, StartLine: p.StartLine, EndLine: p.EndLine,
				LayerKey: def.Key, Summary: summary, Explanation: explanation,
			})
			assigned[key] = true
		}
		layerPatches[def.Key] = l.Patches
		_ = layerPatches
	}
	// stragglers (defensive; assignLayer covers everything)
	for key, p := range patches {
		if assigned[key] {
			continue
		}
		summary := p.Summary
		walkPatches = append(walkPatches, walkthroughPatch{
			FilePath: p.FilePath, HunkIndex: p.HunkIndex, StartLine: p.StartLine, EndLine: p.EndLine,
			LayerKey: "additional", Summary: summary, Explanation: "",
		})
	}

	findings := []finding{
		{ID: "fnd-1", FilePath: "app/routes/finalize.$projectId.tsx", StartLine: 298, EndLine: 298, Severity: "critical", Kind: "bug",
			Title:      "Resumable banner crashes the route when a revision has no checkpoint",
			Body:       "Problem: the resume status interpolates context.revision!.checkpoint!.completedSegmentOrdinal with chained non-null assertions inside JSX. Why: a revision persisted before its first checkpoint write (or a partially migrated row) leaves either field undefined, and the resulting TypeError takes down the whole route render — precisely the recovery path this screen exists to serve. Suggested fix: use optional chaining with a fallback ordinal and hide the banner when the checkpoint is missing.",
			Suggestion: "`Resuming after segment ${context.revision?.checkpoint?.completedSegmentOrdinal ?? 1}. Your progress was saved — no completed work repeats.`"},
		{ID: "fnd-2", FilePath: "app/components/comments/Comments.tsx", StartLine: 71, EndLine: 71, Severity: "warning", Kind: "perf",
			Title:      "Intl.RelativeTimeFormat constructed per comment on every render",
			Body:       "Problem: formatRelativeTime builds a new Intl.RelativeTimeFormat instance for every comment on every render, and the same pattern is duplicated in video.$videoId.tsx. Why: Intl constructor calls are expensive (locale-data lookup) and comment lists re-render on selection and reaction updates, so the cost multiplies with thread length. Suggested fix: hoist a module-level formatter (or memoize it per locale) and reuse it across calls.",
			Suggestion: "const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: \"auto\" });"},
		{ID: "fnd-3", FilePath: "app/components/sharing/ShareDialog.tsx", StartLine: 195, EndLine: 195, Severity: "nit", Kind: "style",
			Title:      "Dead `void created;` statement",
			Body:       "Problem: line 195 evaluates and immediately discards the created value with a void expression between two real statements. Why: it reads like leftover debugging and makes readers wonder whether dropping the value is load-bearing. Suggested fix: delete the statement — or actually use `created` if surfacing it was the intent.",
			Suggestion: ""},
		{ID: "fnd-4", FilePath: "app/components/recorder/SetupPanel.tsx", StartLine: 104, EndLine: 104, Severity: "info", Kind: "question",
			Title:      "CaptureTrack type bypassed with `as unknown as`",
			Body:       "Problem: the raw MediaStreamTrack is forced into CaptureTrack through a double cast, so the compiler can no longer catch shape drift between the recorder backend and this call site. Why: the inline comment explains wrappers fail the WebCodecs constructor, but nothing guarantees the track keeps satisfying CaptureTrack as either type evolves. Suggested fix: could CaptureTrack be structural (or carry a narrow runtime guard) so this becomes a checked conversion at one seam?",
			Suggestion: ""},
		{ID: "fnd-5", FilePath: "src/server/routes/share-links.ts", StartLine: 190, EndLine: 193, Severity: "warning", Kind: "security",
			Title:      "Legacy token fallback keeps pre-rotation links valid",
			Body:       "Problem: resolveShareLink falls back to any share_links row matching the token hash, so legacy per-link tokens keep resolving even after the canonical static token is rotated. Why: someone rotating a link to cut off access expects old URLs to die; a leaked legacy token stays live until its row is individually revoked. Suggested fix: honor revocation for legacy rows (check revoked_at and lineage against videos.share_token_hash) or expire legacy tokens after a migration window.",
			Suggestion: "SELECT * FROM share_links WHERE token_hash = ? AND revoked_at IS NULL"},
	}

	out := walkthrough{
		DiffHash: diffHash, Backend: "opencode", Model: "zai/glm-5.3-flash",
		Risk:        risk{Level: "medium", Rationale: "A broad UI-system rebuild plus share-link token and access changes across 556 hunks; test coverage grew alongside, but the breadth, one render-crash finding, and a legacy-token revocation question justify a medium verdict."},
		Layers:      layersFor(walkPatches),
		Patches:     walkPatches,
		Findings:    findings,
		GeneratedAt: "2025-09-09T12:00:00Z", DurationMs: 8400, Truncated: false,
	}
	encoded, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal walkthrough: %w", err)
	}
	if err := os.WriteFile(filepath.Clean(walkthroughOutPt), append(encoded, '\n'), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", walkthroughOutPt, err)
	}
	return nil
}

func layersFor(patches []walkthroughPatch) []layer {
	layers := make([]layer, 0, len(layerDefs))
	for _, def := range layerDefs {
		l := layer{Order: defOrder(def.Key), Key: def.Key, Label: def.Label, Icon: def.Icon, Description: def.Description, Patches: []patchRef{}}
		for _, p := range patches {
			if p.LayerKey == def.Key {
				l.Patches = append(l.Patches, patchRef{FilePath: p.FilePath, HunkIndex: p.HunkIndex})
			}
		}
		layers = append(layers, l)
	}
	return layers
}

// assignLayer buckets a file path into one of the five fixed layers using
// cheap path heuristics (the two-stage prompt replaces this in phase 3).
func assignLayer(path string) string {
	switch {
	case strings.HasPrefix(path, "tests/"), strings.HasPrefix(path, "e2e/"), strings.HasPrefix(path, "docs/"),
		strings.HasSuffix(path, "wrangler.jsonc"), strings.HasSuffix(path, "ops/r2-cors.json"):
		return "validation"
	case strings.HasPrefix(path, "agent-work/"):
		return "additional"
	case strings.HasPrefix(path, "app/components/recorder/"), strings.HasPrefix(path, "app/components/recovery/"),
		strings.HasPrefix(path, "app/components/finalize/"), strings.HasPrefix(path, "app/recorder/"),
		strings.HasPrefix(path, "app/recovery/"), strings.HasPrefix(path, "app/finalize/"),
		strings.HasPrefix(path, "src/recorder/"), strings.HasPrefix(path, "src/finalize/"),
		strings.HasPrefix(path, "src/server/revisions/"), strings.Contains(path, "routes/recording-"),
		strings.Contains(path, "routes/revisions"):
		return "recording"
	case strings.HasPrefix(path, "app/components/captions/"), strings.HasPrefix(path, "app/components/player/"),
		strings.HasPrefix(path, "app/components/comments/"), strings.HasPrefix(path, "app/components/analytics/"),
		strings.HasPrefix(path, "app/components/editor/"),
		strings.HasPrefix(path, "src/transcription/"), strings.HasPrefix(path, "src/server/analytics/"),
		strings.HasPrefix(path, "src/player/"), strings.HasPrefix(path, "src/editor/"),
		strings.Contains(path, "routes/captions"), strings.Contains(path, "routes/comments"),
		strings.Contains(path, "routes/video-metadata"), strings.Contains(path, "routes/editor"),
		strings.Contains(path, "server/editor"), strings.HasPrefix(path, "src/server/storage/"):
		return "media"
	case strings.HasPrefix(path, "app/components/shell/"), strings.HasPrefix(path, "app/components/sharing/"),
		strings.HasPrefix(path, "app/components/library/"), strings.HasPrefix(path, "app/components/video/"),
		strings.HasPrefix(path, "app/components/ui/"), strings.HasPrefix(path, "app/components/notifications/"),
		strings.HasPrefix(path, "app/theme/"),
		strings.HasPrefix(path, "app/routes/library.tsx"), strings.HasPrefix(path, "app/routes/login.tsx"),
		strings.HasPrefix(path, "app/routes/workspace."), strings.HasPrefix(path, "app/routes/embed."),
		strings.HasPrefix(path, "app/routes/share."), strings.HasPrefix(path, "app/routes/exports."),
		strings.HasPrefix(path, "app/routes/imports."), strings.HasPrefix(path, "app/routes/import.tsx"),
		strings.HasPrefix(path, "app/routes/video."), strings.HasPrefix(path, "app/routes/_index.tsx"),
		strings.HasPrefix(path, "src/server/routes/share-links.ts"), strings.HasPrefix(path, "src/server/routes/library.ts"),
		strings.HasPrefix(path, "src/server/routes/imports.ts"), strings.HasPrefix(path, "src/server/access/"),
		strings.HasPrefix(path, "src/server/media/"), strings.HasPrefix(path, "src/server/auth/"),
		strings.HasPrefix(path, "src/server/library/"), strings.HasPrefix(path, "src/server/ssr/"),
		strings.HasSuffix(path, "app/initial-data.ts"):
		return "shell"
	default:
		return "additional"
	}
}
