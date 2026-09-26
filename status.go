package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// ---- letsreview status ----

// apiStatus* mirror the GET /api/status wire shape (internal/server/status.go).
type apiStatusBranch struct {
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
}

type apiStatusRun struct {
	RunID        string     `json:"runId"`
	State        string     `json:"state"`
	ErrorMessage string     `json:"errorMessage,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
}

type apiStatusProject struct {
	ID                 string            `json:"id"`
	Path               string            `json:"path"`
	State              string            `json:"state"`
	Branches           []apiStatusBranch `json:"branches"`
	LatestRun          *apiStatusRun     `json:"latestRun"`
	UnresolvedComments int               `json:"unresolvedComments"`
}

type apiStatus struct {
	Version  string             `json:"version"`
	Projects []apiStatusProject `json:"projects"`
}

// runStatus reads the running server's combined summary and renders it
// read-only. Reaching no server is a clean error — fetchJSON already adds
// the "start one with: letsreview <repo>" hint.
func runStatus(ctx context.Context, stdout io.Writer, addr string, asJSON bool) error {
	var payload apiStatus
	if err := fetchJSON(ctx, addr, "/api/status", &payload); err != nil {
		return err
	}
	if asJSON {
		raw, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s\n", raw)
		return nil
	}

	version := payload.Version
	if version == "" {
		version = "unknown version"
	}
	fmt.Fprintf(stdout, "server %s (letsreview %s)\n", addr, version)
	for _, p := range payload.Projects {
		fmt.Fprintf(stdout, "%s [%s]\n", p.Path, p.State)
		if len(p.Branches) == 0 {
			fmt.Fprintln(stdout, "  no branches seen yet")
		}
		for _, b := range p.Branches {
			fmt.Fprintf(stdout, "  branch %s (last seen %s)\n", b.Name, shortTime(b.LastSeenAt))
		}
		if p.LatestRun == nil {
			fmt.Fprintln(stdout, "  run: none yet")
		} else {
			line := fmt.Sprintf("  run %s (created %s", p.LatestRun.State, shortTime(p.LatestRun.CreatedAt))
			if p.LatestRun.FinishedAt != nil {
				line += fmt.Sprintf(", finished %s", shortTime(*p.LatestRun.FinishedAt))
			}
			line += ")"
			fmt.Fprintln(stdout, line)
			if p.LatestRun.ErrorMessage != "" {
				fmt.Fprintf(stdout, "    error: %s\n", p.LatestRun.ErrorMessage)
			}
		}
		fmt.Fprintf(stdout, "  %d unresolved comment(s)\n", p.UnresolvedComments)
	}
	return nil
}

// shortTime renders a timestamp as local "2006-01-02 15:04"; the zero time
// renders as an em dash (no timestamp recorded).
func shortTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("2006-01-02 15:04")
}
