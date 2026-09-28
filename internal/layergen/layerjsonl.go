package layergen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

// layerJSONLBatch is one model-sized part of one capability layer. JSONL has
// one trusted file/hunk record per line, never a giant single JSON line.
type layerJSONLBatch struct {
	LayerID  int
	Title    string
	Part     int
	JSONL    []byte
	Evidence map[string]bool
	Files    map[string]bool
}

type layerHunkRecord struct {
	LayerID          int           `json:"layerId"`
	LayerTitle       string        `json:"layerTitle"`
	LayerDescription string        `json:"layerDescription,omitempty"`
	FileID           string        `json:"fileId"`
	Path             string        `json:"path"`
	Status           string        `json:"status"`
	HunkID           string        `json:"hunkId"`
	HunkPart         int           `json:"hunkPart"`
	HunkParts        int           `json:"hunkParts"`
	LineContinuation string        `json:"lineContinuation,omitempty"`
	EvidenceIDs      []string      `json:"evidenceIds"`
	EvidenceRanges   []EvidenceRef `json:"evidenceRanges,omitempty"`
	FileHeader       string        `json:"fileHeader,omitempty"`
	Content          string        `json:"content"`
	Diff             string        `json:"diff"`
}

const maxLayerBatchBytes = 128 << 10

// buildLayerJSONLBatches uses the *full* snapshot diff. Global bounded-diff
// elisions cannot hide a later layer's code from its own analysis pass.
func buildLayerJSONLBatches(raw string, doc LayerContextDoc, rc *ReviewContext, budget int) ([]layerJSONLBatch, error) {
	if budget <= 0 {
		budget = maxLayerBatchBytes
	}
	parsed := map[string]gitdiff.File{}
	for _, f := range gitdiff.ParseUnified(raw) {
		parsed[f.Path] = f
	}
	sections := map[string][]byte{}
	for _, sec := range splitSections([]byte(raw)) {
		sections[sectionPath(sec)] = sec
	}
	context := map[string]ContextFile{}
	for _, f := range rc.Files {
		context[f.Path] = f
	}
	var batches []layerJSONLBatch
	for _, layer := range doc.Layers {
		batch := layerJSONLBatch{LayerID: layer.ID, Title: layer.Title, Part: 1, Evidence: map[string]bool{}, Files: map[string]bool{}}
		flush := func() {
			if len(batch.JSONL) > 0 {
				batches = append(batches, batch)
				batch = layerJSONLBatch{LayerID: layer.ID, Title: layer.Title, Part: batch.Part + 1, Evidence: map[string]bool{}, Files: map[string]bool{}}
			}
		}
		for _, file := range layer.Files {
			parsedFile, ok := parsed[file.Path]
			if !ok {
				return nil, fmt.Errorf("layer %d references file without full diff: %s", layer.ID, file.Path)
			}
			sec := sections[file.Path]
			if len(sec) == 0 {
				return nil, fmt.Errorf("layer %d missing diff section: %s", layer.ID, file.Path)
			}
			chunks := splitHunkSections(sec)
			header := string(chunks[0])
			cf := context[file.Path]
			count := len(parsedFile.Hunks)
			if count == 0 {
				count = 1
			}
			for hi := 0; hi < count; hi++ {
				diff := header
				ids := []string{}
				ranges := []EvidenceRef{}
				hunkID := file.ID + "-meta"
				if len(parsedFile.Hunks) > 0 {
					hunkID = fmt.Sprintf("%s-hunk-%d", file.ID, hi+1)
					if hi+1 >= len(chunks) {
						return nil, fmt.Errorf("missing hunk %s in raw section", hunkID)
					}
					diff = string(chunks[hi+1])
					ranges = evidenceForHunk(parsedFile.Hunks[hi], cf)
					for _, ev := range ranges {
						ids = append(ids, ev.ID)
					}
				}
				// Keep ordinary diff lines intact. An exceptional oversized line
				// carries its original diff prefix on continuation records.
				pieceLimit := budget / 12
				if pieceLimit > 8<<10 {
					pieceLimit = 8 << 10
				}
				if pieceLimit < 256 {
					return nil, fmt.Errorf("JSONL batch budget %d too small", budget)
				}
				pieces := splitDiffPieces(diff, pieceLimit)
				for part, piece := range pieces {
					content := newSideContent(piece.Text)
					if piece.Continuation != "" {
						if piece.Continuation == "+" || piece.Continuation == " " {
							content = piece.Text
						} else {
							content = ""
						}
					}
					row := layerHunkRecord{LayerID: layer.ID, LayerTitle: layer.Title, LayerDescription: layer.Description, FileID: file.ID, Path: file.Path, Status: file.Status, HunkID: hunkID, HunkPart: part + 1, HunkParts: len(pieces), LineContinuation: piece.Continuation, EvidenceIDs: ids, EvidenceRanges: ranges, Content: content, Diff: piece.Text}
					if part == 0 && len(parsedFile.Hunks) > 0 {
						row.FileHeader = header
					}
					encoded, err := json.Marshal(row)
					if err != nil {
						return nil, err
					}
					encoded = append(encoded, '\n')
					if len(encoded) > budget {
						return nil, fmt.Errorf("JSONL hunk record %s exceeds %d-byte batch", hunkID, budget)
					}
					if len(batch.JSONL)+len(encoded) > budget {
						flush()
					}
					batch.JSONL = append(batch.JSONL, encoded...)
					for _, id := range ids {
						batch.Evidence[id] = true
					}
					batch.Files[file.ID] = true
				}
			}
		}
		flush()
	}
	return batches, nil
}

func splitHunkSections(sec []byte) [][]byte {
	indexes := bytes.Split(sec, []byte("\n@@ "))
	if len(indexes) == 1 {
		return [][]byte{sec}
	}
	out := make([][]byte, 0, len(indexes))
	out = append(out, append([]byte(nil), indexes[0]...))
	for _, part := range indexes[1:] {
		out = append(out, append([]byte("@@ "), part...))
	}
	// The split separator owns the preceding newline, so keep it in the
	// previous segment. The header ends at its original newline.
	for i := 0; i < len(out)-1; i++ {
		out[i] = append(out[i], '\n')
	}
	return out
}

type diffPiece struct {
	Text         string
	Continuation string
}

// splitDiffPieces preserves complete diff lines wherever possible. When a
// single line exceeds the record limit, continuation metadata identifies its
// original diff prefix so a fragment remains interpretable on its own.
func splitDiffPieces(s string, limit int) []diffPiece {
	var parts []diffPiece
	var current strings.Builder
	flush := func() {
		if current.Len() > 0 {
			parts = append(parts, diffPiece{Text: current.String()})
			current.Reset()
		}
	}
	for len(s) > 0 {
		n := strings.IndexByte(s, '\n')
		if n < 0 {
			n = len(s)
		} else {
			n++
		}
		line := s[:n]
		s = s[n:]
		if len(line) > limit {
			flush()
			prefix := ""
			if len(line) > 0 && strings.ContainsAny(line[:1], "+- @\\") {
				prefix = line[:1]
			}
			for i, fragment := range splitUTF8(line, limit) {
				piece := diffPiece{Text: fragment}
				if i > 0 {
					piece.Continuation = prefix
				}
				parts = append(parts, piece)
			}
			continue
		}
		if current.Len()+len(line) > limit {
			flush()
		}
		current.WriteString(line)
	}
	flush()
	if len(parts) == 0 {
		return []diffPiece{{Text: ""}}
	}
	return parts
}

func splitUTF8(s string, limit int) []string {
	if s == "" {
		return []string{""}
	}
	var parts []string
	for len(s) > 0 {
		n := len(s)
		if n > limit {
			n = limit
			for n > 0 && !utf8.RuneStart(s[n]) {
				n--
			}
		}
		parts = append(parts, s[:n])
		s = s[n:]
	}
	return parts
}

func newSideContent(diff string) string {
	var b strings.Builder
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") || strings.HasPrefix(line, " ") {
			b.WriteString(line[1:])
			b.WriteByte('\n')
		}
	}
	if b.Len() == 0 {
		return diff
	}
	return b.String()
}

func evidenceForHunk(h gitdiff.Hunk, file ContextFile) []EvidenceRef {
	minNew, maxNew, minOld, maxOld := 0, 0, 0, 0
	for _, line := range h.Lines {
		if line.NewNumber > 0 {
			minNew, maxNew = span(minNew, maxNew, line.NewNumber)
		}
		if line.OldNumber > 0 {
			minOld, maxOld = span(minOld, maxOld, line.OldNumber)
		}
	}
	refs := []EvidenceRef{}
	for _, ev := range file.Evidence {
		if ev.Side == "new" && ev.Start == minNew && ev.End == maxNew || ev.Side == "old" && ev.Start == minOld && ev.End == maxOld {
			refs = append(refs, ev)
		}
	}
	return refs
}
