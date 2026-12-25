package layergen

// Append affordance tests (QALAMIO-78): external behavior only — the tool
// is dumb by design (shape check plus append; semantics are fold's job),
// so these tests assert framing (compact lines, seq reports, error text,
// all-or-nothing batches) and never semantic acceptance.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func appendResultPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "result.jsonl")
}

func readResult(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAppendRowAppendsOneCompactLine(t *testing.T) {
	path := appendResultPath(t)
	// Whitespace ceremony in, canonical compact line out. Input is one
	// line (JSONL framing); leading/trailing padding is trimmed.
	raw := []byte("   {\"__op\" : \"add\" , \"kind\" : \"security\" , \"title\" : \"t\" }   ")
	seq, err := AppendRow(path, raw)
	if err != nil {
		t.Fatalf("valid shape must append: %v", err)
	}
	if seq != 1 {
		t.Fatalf("first seq = %d, want 1", seq)
	}
	if got := string(readResult(t, path)); got != "{\"__op\":\"add\",\"kind\":\"security\",\"title\":\"t\"}\n" {
		t.Fatalf("file bytes = %q", got)
	}
	seq, err = AppendRow(path, []byte(`{"__op":"del","id":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if seq != 2 {
		t.Fatalf("second seq = %d, want 2", seq)
	}
}

func TestAppendRowAcceptsAnyObjectShape(t *testing.T) {
	path := appendResultPath(t)
	// Forged ids, unknown kinds, unknown fields, even an empty del id:
	// fold judges, the tool only frames.
	rows := []string{
		`{"__op":"add","id":"row-1","kind":"style","primaryEvidence":"e-999","title":"t"}`,
		`{"__op":"add","id":"row-2","row":"grouping","fileId":"file-9","whatever":[1,2,3]}`,
		`{"__op":"del","id":"nope"}`,
		`{"__op":"del","id":""}`,
	}
	for i, row := range rows {
		if _, err := AppendRow(path, []byte(row)); err != nil {
			t.Fatalf("shape row %d must append: %v", i+1, err)
		}
	}
	lines := strings.Split(strings.TrimSuffix(string(readResult(t, path)), "\n"), "\n")
	if len(lines) != len(rows) {
		t.Fatalf("want %d lines, got %d", len(rows), len(lines))
	}
}

func TestAppendRowRejectsBadShapes(t *testing.T) {
	cases := map[string]struct {
		row  []byte
		want string
	}{
		"empty":            {[]byte{}, "no rows"},
		"whitespace":       {[]byte("  \n "), "no rows"},
		"array":            {[]byte(`[]`), "must be a JSON object"},
		"scalar":           {[]byte(`42`), "must be a JSON object"},
		"malformed":        {[]byte(`{"__op":`), "not valid JSON"},
		"trailing content": {[]byte(`{"__op":"del","id":"x"} garbage`), "not valid JSON"},
		"missing op":       {[]byte(`{"kind":"security"}`), `needs "__op"`},
		"unknown op":       {[]byte(`{"__op":"upsert"}`), `needs "__op"`},
		"bad utf8":         {[]byte("{\"__op\":\"del\",\"id\":\"\xff\"}"), "UTF-8"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := appendResultPath(t)
			if _, err := AppendRow(path, tc.row); err == nil {
				t.Fatal("bad shape must fail")
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err, tc.want)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("failed append must not create the file, stat err = %v", err)
			}
		})
	}
}

func TestAppendRowRejectsOversizeLine(t *testing.T) {
	path := appendResultPath(t)
	big := `{"__op":"add","blob":"` + strings.Repeat("y", MaxAppendRowBytes) + `"}`
	if _, err := AppendRow(path, []byte(big)); err == nil ||
		!strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversize row must fail, got %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("failed append must not create the file, stat err = %v", err)
	}
}

func TestAppendRowsBatchAppendsAllLines(t *testing.T) {
	path := appendResultPath(t)
	batch := "{\"__op\":\"add\",\"n\":1}\n{\"__op\":\"add\",\"n\":2}\n{\"__op\":\"del\",\"id\":\"x\"}\n"
	first, count, err := AppendRows(path, []byte(batch))
	if err != nil {
		t.Fatalf("valid batch must append: %v", err)
	}
	if first != 1 || count != 3 {
		t.Fatalf("first = %d count = %d, want 1 and 3", first, count)
	}
	want := "{\"__op\":\"add\",\"n\":1}\n{\"__op\":\"add\",\"n\":2}\n{\"__op\":\"del\",\"id\":\"x\"}\n"
	if got := string(readResult(t, path)); got != want {
		t.Fatalf("file bytes = %q, want %q", got, want)
	}
	// Sequencing continues across calls.
	first, count, err = AppendRows(path, []byte("{\"__op\":\"add\",\"n\":3}\n"))
	if err != nil || first != 4 || count != 1 {
		t.Fatalf("first = %d count = %d err = %v, want 4 and 1", first, count, err)
	}
}

func TestAppendRowsAllOrNothing(t *testing.T) {
	path := appendResultPath(t)
	if _, err := AppendRow(path, []byte(`{"__op":"add","seed":true}`)); err != nil {
		t.Fatal(err)
	}
	before := readResult(t, path)
	batch := "{\"__op\":\"add\",\"n\":1}\n{\"__op\":\"upsert\"}\n{\"__op\":\"add\",\"n\":2}\n"
	if _, _, err := AppendRows(path, []byte(batch)); err == nil {
		t.Fatal("batch with a bad line must fail")
	} else if !strings.Contains(err.Error(), "row 2") {
		t.Fatalf("error must name the line, got %q", err)
	}
	if after := readResult(t, path); string(after) != string(before) {
		t.Fatalf("rejected batch changed the file: before %q after %q", before, after)
	}
}

func TestAppendRowsRejectsOversizeBatch(t *testing.T) {
	path := appendResultPath(t)
	line := "{\"__op\":\"add\"}\n"
	batch := strings.Repeat(line, MaxAppendBatchBytes/len(line)+1)
	if _, _, err := AppendRows(path, []byte(batch)); err == nil ||
		!strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversize batch must fail, got %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("failed append must not create the file, stat err = %v", err)
	}
}

func TestAppendRowsConcurrentKeepsWholeLines(t *testing.T) {
	path := appendResultPath(t)
	const writers = 8
	const perWriter = 25
	var wg sync.WaitGroup
	errs := make(chan error, writers*perWriter)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				raw := fmt.Sprintf("{\"__op\":\"add\",\"w\":%d,\"i\":%d}\n{\"__op\":\"del\",\"id\":\"%d-%d\"}\n", w, i, w, i)
				if _, _, err := AppendRows(path, []byte(raw)); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent append failed: %v", err)
	}
	raw := readResult(t, path)
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != writers*perWriter*2 {
		t.Fatalf("want %d lines, got %d", writers*perWriter*2, len(lines))
	}
	for _, ln := range lines {
		if !strings.HasPrefix(ln, `{"__op":"`) {
			t.Fatalf("broken line: %q", ln)
		}
	}
}

func TestStampRowStampsHostOwnedOpFirst(t *testing.T) {
	// Whitespace ceremony in, compact stamped line out; the model's field
	// order is preserved after the discriminator.
	line, err := StampRow([]byte("  { \"id\" : \"f-1\" , \"title\" : \"Lost update\" }  "), "add")
	if err != nil {
		t.Fatalf("valid row must stamp: %v", err)
	}
	if got := string(line); got != `{"__op":"add","id":"f-1","title":"Lost update"}` {
		t.Fatalf("stamped = %q", got)
	}
	line, err = StampRow([]byte(`{"id":"x"}`), "del")
	if err != nil {
		t.Fatalf("del row must stamp: %v", err)
	}
	if got := string(line); got != `{"__op":"del","id":"x"}` {
		t.Fatalf("stamped = %q", got)
	}
	// Escapes ride through compaction untouched, keeping one line.
	line, err = StampRow([]byte(`{"id":"a\"b\nc"}`), "add")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(line); got != `{"__op":"add","id":"a\"b\nc"}` {
		t.Fatalf("stamped = %q", got)
	}
}

func TestStampRowFeedsAppendCore(t *testing.T) {
	// The stamped line must pass the CLI's shapeRow unchanged: the MCP
	// surface and the stdin CLI share one append core and one seq
	// contract.
	path := appendResultPath(t)
	for i, op := range []string{"add", "add", "del"} {
		raw := fmt.Sprintf(`{"id":"r-%d"}`, i)
		line, err := StampRow([]byte(raw), op)
		if err != nil {
			t.Fatal(err)
		}
		seq, err := AppendRow(path, line)
		if err != nil {
			t.Fatalf("stamped row must append: %v", err)
		}
		if seq != i+1 {
			t.Fatalf("seq = %d, want %d", seq, i+1)
		}
	}
	want := "{\"__op\":\"add\",\"id\":\"r-0\"}\n{\"__op\":\"add\",\"id\":\"r-1\"}\n{\"__op\":\"del\",\"id\":\"r-2\"}\n"
	if got := string(readResult(t, path)); got != want {
		t.Fatalf("file bytes = %q, want %q", got, want)
	}
}

func TestStampRowRejectsBadMCPRows(t *testing.T) {
	cases := map[string]struct {
		row  []byte
		op   string
		want string
	}{
		"empty":            {[]byte{}, "add", "row is empty"},
		"whitespace":       {[]byte("   "), "add", "row is empty"},
		"array":            {[]byte(`[]`), "add", "must be a JSON object"},
		"scalar":           {[]byte(`42`), "add", "must be a JSON object"},
		"malformed":        {[]byte(`{"id":`), "add", "not valid JSON"},
		"trailing content": {[]byte(`{"id":"x"} garbage`), "add", "not valid JSON"},
		"forged op":        {[]byte(`{"id":"x","__op":"del"}`), "add", `must not carry "__op"`},
		"missing id":       {[]byte(`{"kind":"security"}`), "add", `non-empty string "id"`},
		"empty id":         {[]byte(`{"id":""}`), "add", `non-empty string "id"`},
		"null id":          {[]byte(`{"id":null}`), "add", `non-empty string "id"`},
		"numeric id":       {[]byte(`{"id":7}`), "del", `non-empty string "id"`},
		"oversize":         {[]byte(`{"id":"x","blob":"` + strings.Repeat("y", MaxAppendRowBytes) + `"}`), "add", "exceeds"},
		"unknown op arg":   {[]byte(`{"id":"x"}`), "upsert", "unknown operation"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := StampRow(tc.row, tc.op); err == nil {
				t.Fatal("bad row must fail")
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err, tc.want)
			}
		})
	}
}
