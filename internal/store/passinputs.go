package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// MaxInputFileBytes mirrors the layergen capture cap: a payload file's
// stored content is at most this many bytes, with the full size kept in
// the size column and a truncated flag marking a cut.
const MaxInputFileBytes = 512 << 10

// PassInputFile is one staged prompt payload of a captured invocation.
// Size is the payload's full byte length; Content holds at most
// MaxInputFileBytes of it, with Truncated marking a cut.
type PassInputFile struct {
	Name      string `json:"name"`
	Size      int    `json:"size"`
	Truncated bool   `json:"truncated"`
	Content   string `json:"content"`
}

// PassInputs is one harness invocation's captured inputs (QALAMIO-65).
// Invocation is 1-based per pass per run; Bin/Args/Dir describe the
// launched subprocess (empty for test fakes); Files are the staged (or
// inlined) prompt payloads in staging order.
type PassInputs struct {
	Invocation int             `json:"invocation"`
	Bin        string          `json:"bin"`
	Args       []string        `json:"args"`
	Dir        string          `json:"dir"`
	Prompt     string          `json:"prompt"`
	Files      []PassInputFile `json:"files"`
}

// AppendPassInputs persists one invocation's captured inputs, replacing
// any prior capture for the same (run, pass, invocation) — a retried pass
// overwrites its inputs exactly like AppendPassLog overwrites its log.
// Payload content is deduped per run by sha256. The whole capture lands in
// one transaction: a reader never sees an invocation with half its files.
func (d *DB) AppendPassInputs(runRowID int64, pass string, inv PassInputs) error {
	const op = "store: append pass inputs"
	if inv.Args == nil {
		inv.Args = []string{}
	}
	argsJSON, err := json.Marshal(inv.Args)
	if err != nil {
		return fmt.Errorf("%s: encode args: %w", op, err)
	}
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer tx.Rollback()

	_, err = tx.Exec(`
		INSERT INTO pipeline_pass_inputs (run_row_id, pass, invocation, prompt, bin, args, dir, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (run_row_id, pass, invocation) DO UPDATE SET
			prompt = excluded.prompt,
			bin = excluded.bin,
			args = excluded.args,
			dir = excluded.dir,
			created_at = excluded.created_at
	`, runRowID, pass, inv.Invocation, inv.Prompt, inv.Bin, string(argsJSON), inv.Dir, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	for _, f := range inv.Files {
		content := f.Content
		truncated := 0
		if f.Truncated {
			truncated = 1
		}
		sum := sha256.Sum256([]byte(content))
		sha := hex.EncodeToString(sum[:])
		if _, err := tx.Exec(`
			INSERT INTO pipeline_input_blobs (run_row_id, sha256, content)
			VALUES (?, ?, ?)
			ON CONFLICT (run_row_id, sha256) DO NOTHING
		`, runRowID, sha, content); err != nil {
			return fmt.Errorf("%s: blob %s: %w", op, f.Name, err)
		}
		if _, err := tx.Exec(`
			INSERT INTO pipeline_pass_input_files (run_row_id, pass, invocation, name, size, truncated, sha256)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (run_row_id, pass, invocation, name) DO UPDATE SET
				size = excluded.size,
				truncated = excluded.truncated,
				sha256 = excluded.sha256
		`, runRowID, pass, inv.Invocation, f.Name, f.Size, truncated, sha); err != nil {
			return fmt.Errorf("%s: file %s: %w", op, f.Name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return nil
}

// GetPassInputs returns one pass's captured invocations of one run,
// ordered by invocation, or ErrNotFound when the pass never started
// (mirrors GetPassLog). File content resolves through the per-run blob
// dedupe.
func (d *DB) GetPassInputs(runRowID int64, pass string) ([]PassInputs, error) {
	const op = "store: get pass inputs"
	rows, err := d.Query(`
		SELECT invocation, bin, args, dir, prompt
		FROM pipeline_pass_inputs
		WHERE run_row_id = ? AND pass = ?
		ORDER BY invocation
	`, runRowID, pass)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer rows.Close()

	var out []PassInputs
	for rows.Next() {
		var inv PassInputs
		var argsJSON string
		if err := rows.Scan(&inv.Invocation, &inv.Bin, &argsJSON, &inv.Dir, &inv.Prompt); err != nil {
			return nil, fmt.Errorf("%s: %w", op, err)
		}
		inv.Args = []string{}
		if err := json.Unmarshal([]byte(argsJSON), &inv.Args); err != nil {
			return nil, fmt.Errorf("%s: decode args: %w", op, err)
		}
		files, err := d.passInputFiles(runRowID, pass, inv.Invocation)
		if err != nil {
			return nil, err
		}
		inv.Files = files
		out = append(out, inv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}

// passInputFiles resolves one invocation's payload files with their
// deduped content, in staging order.
func (d *DB) passInputFiles(runRowID int64, pass string, invocation int) ([]PassInputFile, error) {
	const op = "store: get pass input files"
	rows, err := d.Query(`
		SELECT f.name, f.size, f.truncated, COALESCE(b.content, '')
		FROM pipeline_pass_input_files f
		LEFT JOIN pipeline_input_blobs b
		       ON b.run_row_id = f.run_row_id AND b.sha256 = f.sha256
		WHERE f.run_row_id = ? AND f.pass = ? AND f.invocation = ?
		ORDER BY f.rowid
	`, runRowID, pass, invocation)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer rows.Close()

	var files []PassInputFile
	for rows.Next() {
		var f PassInputFile
		var truncated int
		if err := rows.Scan(&f.Name, &f.Size, &truncated, &f.Content); err != nil {
			return nil, fmt.Errorf("%s: %w", op, err)
		}
		f.Truncated = truncated != 0
		files = append(files, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if files == nil {
		files = []PassInputFile{}
	}
	return files, nil
}
