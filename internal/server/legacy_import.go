package server

// One-time, best-effort import of the pre-SQLite on-disk review history:
//
//   - <repo>/.git/letsreview/reviews.json (submitted reviews) becomes
//     sessions plus agent-source comments, keyed by the recorded session id
//     with a branch-name snapshot per comment.
//   - findings-output.json (the merged pipeline artifact) becomes summaries
//     rows plus per-layer diagrams, anchored to one synthetic ready run row.
//
// The import runs when a server opens an otherwise EMPTY database (schema
// present, zero projects) and is guarded by a meta key per project, so it
// happens exactly once per repo even if the first attempt only got halfway.
// Every error is logged and swallowed: importing history must never keep a
// server from starting.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mohammed-io/letsreview/internal/changestack"
	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/store"
)

// legacyImportKey is the meta key marking one project's history as
// imported: "imported_v1:<projectID>".
func legacyImportKey(projectID string) string {
	return "imported_v1:" + projectID
}

func metaGet(db *store.DB, key string) string {
	var value string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&value); err != nil {
		return ""
	}
	return value
}

func metaSet(db *store.DB, key, value string) {
	// Defensive DDL: databases migrated before the meta table joined
	// 0001_init.sql need it created on first use. Harmless otherwise.
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: legacy import: create meta table: %v\n", err)
		return
	}
	if _, err := db.Exec(`
		INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, key, value); err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: legacy import: record %s: %v\n", key, err)
	}
}

// importLegacyRepo imports one repo's legacy history into an empty
// database. explicitFindings is the server's --findings-json flag ("" when
// unset); otherwise the default artifact directory is consulted.
func importLegacyRepo(db *store.DB, repoPath string, explicitFindings string) {
	projects, err := db.ListProjects()
	if err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: legacy import: list projects: %v\n", err)
		return
	}
	if len(projects) > 0 {
		return // not an empty database: nothing to import
	}
	if version, err := db.Version(); err != nil || version < 1 {
		return // schema not ready (or unreadable): skip silently
	}
	projectID, err := store.ProjectID(repoPath)
	if err != nil {
		return
	}
	if metaGet(db, legacyImportKey(projectID)) != "" {
		return // already imported
	}

	// The project row must exist before its branches/sessions: the import
	// runs before the server registers the owner (the empty check above
	// needs zero projects), so it seeds the row itself. The owner
	// registration afterwards just refreshes it.
	if _, _, err := db.UpsertProject(repoPath, store.ProjectActive); err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: legacy import: seed project: %v\n", err)
		return
	}

	imported := importLegacyReviews(db, repoPath, projectID)
	imported = importLegacyFindings(db, repoPath, projectID, explicitFindings) || imported

	// The guard is set once the attempt ran: a partial import must not
	// duplicate earlier rows on the next open.
	metaSet(db, legacyImportKey(projectID), time.Now().UTC().Format(time.RFC3339))
	_ = imported
}

// importLegacyReviews replays reviews.json: one session per recorded
// session id (multiple submits share it), agent-source comment rows with a
// branch-name snapshot.
func importLegacyReviews(db *store.DB, repoPath string, projectID string) bool {
	data, err := os.ReadFile(reviewsPath(repoPath))
	if err != nil {
		return false // missing file is the normal case
	}
	var records []ReviewRecord
	if err := json.Unmarshal(data, &records); err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: legacy import: parse %s: %v\n", reviewsPath(repoPath), err)
		return false
	}
	current := gitdiff.Branch(context.Background(), repoPath)
	importedAny := false
	for _, rec := range records {
		branch := rec.Branch
		if branch == "" {
			branch = current
		}
		if branch == "" {
			branch = "HEAD"
		}
		branchRow, err := db.UpsertBranch(projectID, branch)
		if err != nil {
			fmt.Fprintf(os.Stderr, "letsreview: legacy import: branch %q: %v\n", branch, err)
			continue
		}

		sessionID := rec.SessionID
		if sessionID == "" {
			sessionID = "imported-" + rec.ID
		}
		if _, err := db.GetSession(sessionID); errors.Is(err, store.ErrNotFound) {
			meta := map[string]string{"repo": filepath.Base(repoPath), "importedFrom": "reviews.json"}
			if _, err := db.CreateSession(store.Session{
				ID:        sessionID,
				ProjectID: projectID,
				BranchID:  branchRow.ID,
				Title:     "Imported review",
				Mode:      store.SessionModeWorking,
				BaseRef:   rec.BaseRef,
				Stats:     map[string]int{},
				Meta:      meta,
				CreatedAt: rec.SubmittedAt,
			}); err != nil {
				fmt.Fprintf(os.Stderr, "letsreview: legacy import: session %s: %v\n", sessionID, err)
				continue
			}
		} else if err != nil {
			fmt.Fprintf(os.Stderr, "letsreview: legacy import: lookup session %s: %v\n", sessionID, err)
			continue
		}

		for _, c := range rec.Comments {
			id := c.ID
			if id == "" {
				id = newID()
			}
			if _, err := db.GetComment(id); err == nil {
				continue // already imported
			} else if !errors.Is(err, store.ErrNotFound) {
				fmt.Fprintf(os.Stderr, "letsreview: legacy import: lookup comment %s: %v\n", id, err)
				continue
			}
			createdAt := c.CreatedAt
			if createdAt.IsZero() {
				createdAt = rec.SubmittedAt
			}
			if _, err := db.AddComment(store.Comment{
				ID:         id,
				SessionID:  sessionID,
				BranchID:   branchRow.ID,
				BranchName: branch,
				ProjectID:  projectID,
				FilePath:   c.FilePath,
				StartLine:  c.StartLine,
				EndLine:    c.EndLine,
				Body:       c.Body,
				Source:     store.CommentSourceAgent,
				CreatedAt:  createdAt,
				Resolved:   c.Resolved,
				ResolvedAt: c.ResolvedAt,
			}); err != nil {
				fmt.Fprintf(os.Stderr, "letsreview: legacy import: comment %s: %v\n", id, err)
				continue
			}
			importedAny = true
		}
		importedAny = true
	}
	return importedAny
}

// importLegacyFindings replays findings-output.json: one summary row per
// finding and the per-layer diagrams, anchored to one synthetic ready run
// row (the artifact was produced by a finished, unrecorded run).
func importLegacyFindings(db *store.DB, repoPath string, projectID string, explicitFindings string) bool {
	path := explicitFindings
	if path == "" || !fileExists(path) {
		path = filepath.Join(defaultPipelineDir(repoPath), "findings-output.json")
	}
	if path == "" || !fileExists(path) {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: legacy import: read %s: %v\n", path, err)
		return false
	}
	var findings changestack.FindingsJSON
	if err := json.Unmarshal(data, &findings); err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: legacy import: parse %s: %v\n", path, err)
		return false
	}

	branch := gitdiff.Branch(context.Background(), repoPath)
	if branch == "" {
		branch = "HEAD"
	}
	branchRow, err := db.UpsertBranch(projectID, branch)
	if err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: legacy import: branch for findings: %v\n", err)
		return false
	}
	runRowID, err := db.CreatePipelineRun(store.PipelineRun{
		RunID:     "imported-" + newID(),
		ProjectID: projectID,
		BranchID:  branchRow.ID,
		State:     store.RunReady,
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: legacy import: synthetic run row: %v\n", err)
		return false
	}

	for _, f := range findings.Findings {
		if _, err := db.AddSummary(store.Summary{
			PipelineRunID: runRowID,
			ProjectID:     projectID,
			FileName:      f.File,
			FromLine:      f.Line,
			ToLine:        f.Line,
			Severity:      normalizeLegacySeverity(f.Severity),
			Text:          strings.TrimSpace(f.Title + "\n" + f.Detail),
			Kind:          store.SummaryKindHunk,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "letsreview: legacy import: summary for %s: %v\n", f.File, err)
		}
	}
	for _, layer := range findings.Diagrams {
		diagrams := make([]store.DiagramDetail, 0, len(layer.Diagrams))
		for _, d := range layer.Diagrams {
			messages := make([]store.DiagramMessage, 0, len(d.Messages))
			for _, m := range d.Messages {
				messages = append(messages, store.DiagramMessage{From: m.From, To: m.To, Label: m.Label, Self: m.Self})
			}
			diagrams = append(diagrams, store.DiagramDetail{Title: d.Title, Participants: d.Participants, Messages: messages})
		}
		if len(diagrams) == 0 {
			continue
		}
		if err := db.SaveDiagrams(runRowID, layer.LayerID, diagrams); err != nil {
			fmt.Fprintf(os.Stderr, "legacy import: diagrams for layer %d: %v\n", layer.LayerID, err)
		}
	}
	return len(findings.Findings) > 0 || len(findings.Diagrams) > 0
}

// normalizeLegacySeverity maps a finding severity onto the store's CHECK
// list; unknown or empty values fall back to info.
func normalizeLegacySeverity(severity string) string {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case store.SeverityTrivial:
		return store.SeverityTrivial
	case store.SeverityMinor:
		return store.SeverityMinor
	case store.SeverityMajor:
		return store.SeverityMajor
	case store.SeverityCritical:
		return store.SeverityCritical
	default:
		return store.SeverityInfo
	}
}
