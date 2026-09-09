// Mock session data for ?mock=1 (Task 1.1).
// Shape mirrors the session JSON served by the live API: `files` entries use the
// gitdiff JSON shape verbatim (path, status, additions, deletions, hunks with
// header/lines). Finding line ranges in fixtures/walkthrough.json overlap these
// hunks (fnd-1 → server.go 412–419, fnd-2 → app.js 136–137, fnd-3 →
// server_test.go 88–90) so findings pin visibly on real lines.
window.MOCK_SESSION = {
  id: "mock-session",
  title: "Working tree",
  createdAt: "2025-09-09T12:00:00Z",
  request: { mode: "working" },
  files: [
    {
      path: "internal/server/server.go",
      status: "modified",
      additions: 15,
      deletions: 4,
      hunks: [
        {
          header: "@@ -405,21 +405,32 @@",
          lines: [
            { kind: "context", oldNumber: 405, newNumber: 405, text: "// ValidateToken verifies the bearer token signature, expiry, and audience." },
            { kind: "context", oldNumber: 406, newNumber: 406, text: "// Every authenticated handler funnels through this check." },
            { kind: "context", oldNumber: 407, newNumber: 407, text: "func ValidateToken(tok *Token, revoked *RevocationSet) error {" },
            { kind: "context", oldNumber: 408, newNumber: 408, text: "\tif tok == nil {" },
            { kind: "context", oldNumber: 409, newNumber: 409, text: "\t\treturn ErrMalformedToken" },
            { kind: "context", oldNumber: 410, newNumber: 410, text: "\t}" },
            { kind: "context", oldNumber: 411, newNumber: 411, text: "\tif tok.ExpiresAt.Before(time.Now()) {" },
            { kind: "context", oldNumber: 412, newNumber: 412, text: "\t\treturn ErrExpiredToken" },
            { kind: "context", oldNumber: 413, newNumber: 413, text: "\t}" },
            { kind: "add", newNumber: 414, text: "\t// NOTE: the revocation set is plumbed through but never consulted." },
            { kind: "add", newNumber: 415, text: "\t_ = revoked" },
            { kind: "add", newNumber: 416, text: "\tif tok.Audience == \"\" {" },
            { kind: "add", newNumber: 417, text: "\t\ttok.Audience = defaultAudience" },
            { kind: "add", newNumber: 418, text: "\t}" },
            { kind: "add", newNumber: 419, text: "\tlog.Printf(\"validated token %s for %s\", tok.ID, tok.Subject)" },
            { kind: "context", oldNumber: 414, newNumber: 420, text: "\tif err := verifySignature(tok); err != nil {" },
            { kind: "context", oldNumber: 415, newNumber: 421, text: "\t\treturn err" },
            { kind: "context", oldNumber: 416, newNumber: 422, text: "\t}" },
            { kind: "del", oldNumber: 417, text: "\treturn checkAudience(tok.Audience)" },
            { kind: "add", newNumber: 423, text: "\treturn nil" },
            { kind: "context", oldNumber: 418, newNumber: 424, text: "}" },
            { kind: "del", oldNumber: 419, text: "" },
            { kind: "context", oldNumber: 420, newNumber: 425, text: "func verifySignature(tok *Token) error {" },
            { kind: "del", oldNumber: 421, text: "\tdigest := sha256.Sum256(tok.Secret)" },
            { kind: "del", oldNumber: 422, text: "\treturn hmac.Equal(digest[:], tok.MAC)" },
            { kind: "add", newNumber: 426, text: "\tdigest := sha256.Sum256(tok.Secret)" },
            { kind: "add", newNumber: 427, text: "\tif !hmac.Equal(digest[:], tok.MAC) {" },
            { kind: "add", newNumber: 428, text: "\t\treturn ErrBadSignature" },
            { kind: "add", newNumber: 429, text: "\t}" },
            { kind: "add", newNumber: 430, text: "\treturn nil" },
            { kind: "context", oldNumber: 423, newNumber: 431, text: "}" },
            { kind: "add", newNumber: 432, text: "" },
            { kind: "add", newNumber: 433, text: "// revokedTokens backs the (not yet consulted) revocation check." },
            { kind: "add", newNumber: 434, text: "var revokedTokens = NewRevocationSet()" },
            { kind: "context", oldNumber: 424, newNumber: 435, text: "" },
            { kind: "context", oldNumber: 425, newNumber: 436, text: "func NewRevocationSet() *RevocationSet {" }
          ]
        }
      ]
    },
    {
      path: "internal/server/web/app.js",
      status: "modified",
      additions: 18,
      deletions: 3,
      hunks: [
        {
          header: "@@ -125,21 +125,36 @@",
          lines: [
            { kind: "context", oldNumber: 125, newNumber: 125, text: "function attachFocusListeners() {" },
            { kind: "context", oldNumber: 126, newNumber: 126, text: "  window.addEventListener(\"focus\", () => {" },
            { kind: "context", oldNumber: 127, newNumber: 127, text: "    state.windowFocused = true;" },
            { kind: "context", oldNumber: 128, newNumber: 128, text: "    document.documentElement.classList.remove(\"blurred\");" },
            { kind: "context", oldNumber: 129, newNumber: 129, text: "  });" },
            { kind: "context", oldNumber: 130, newNumber: 130, text: "  window.addEventListener(\"blur\", () => {" },
            { kind: "context", oldNumber: 131, newNumber: 131, text: "    state.windowFocused = false;" },
            { kind: "context", oldNumber: 132, newNumber: 132, text: "    document.documentElement.classList.add(\"blurred\");" },
            { kind: "context", oldNumber: 133, newNumber: 133, text: "  });" },
            { kind: "context", oldNumber: 134, newNumber: 134, text: "  document.addEventListener(\"visibilitychange\", () => {" },
            { kind: "context", oldNumber: 135, newNumber: 135, text: "    state.windowFocused = document.visibilityState === \"visible\";" },
            { kind: "add", newNumber: 136, text: "    if (state.windowFocused) {" },
            { kind: "add", newNumber: 137, text: "      refetchLiveDiff();" },
            { kind: "add", newNumber: 138, text: "    }" },
            { kind: "context", oldNumber: 136, newNumber: 139, text: "  });" },
            { kind: "del", oldNumber: 137, text: "}" },
            { kind: "add", newNumber: 140, text: "}" },
            { kind: "add", newNumber: 141, text: "" },
            { kind: "add", newNumber: 142, text: "function refetchLiveDiff() {" },
            { kind: "add", newNumber: 143, text: "  if (refetchInFlight) return;" },
            { kind: "add", newNumber: 144, text: "  refetchInFlight = true;" },
            { kind: "add", newNumber: 145, text: "  fetch(liveURL())" },
            { kind: "add", newNumber: 146, text: "    .then((r) => r.json())" },
            { kind: "add", newNumber: 147, text: "    .then((data) => {" },
            { kind: "add", newNumber: 148, text: "      applyLiveData(data);" },
            { kind: "add", newNumber: 149, text: "    })" },
            { kind: "add", newNumber: 150, text: "    .finally(() => {" },
            { kind: "add", newNumber: 151, text: "      refetchInFlight = false;" },
            { kind: "add", newNumber: 152, text: "    });" },
            { kind: "add", newNumber: 153, text: "}" },
            { kind: "context", oldNumber: 138, newNumber: 154, text: "" },
            { kind: "context", oldNumber: 139, newNumber: 155, text: "let refetchInFlight = false;" },
            { kind: "del", oldNumber: 140, text: "" },
            { kind: "del", oldNumber: 141, text: "function liveURL() {" },
            { kind: "add", newNumber: 156, text: "function liveURL() {" },
            { kind: "context", oldNumber: 142, newNumber: 157, text: "  const params = new URLSearchParams();" },
            { kind: "context", oldNumber: 143, newNumber: 158, text: "  if (state.windowFocused) params.set(\"focused\", \"1\");" },
            { kind: "context", oldNumber: 144, newNumber: 159, text: "  return projectScoped(\"/live\") + \"?\" + params.toString();" },
            { kind: "context", oldNumber: 145, newNumber: 160, text: "}" }
          ]
        }
      ]
    },
    {
      path: "internal/server/server_test.go",
      status: "modified",
      additions: 28,
      deletions: 5,
      hunks: [
        {
          header: "@@ -80,23 +80,46 @@",
          lines: [
            { kind: "context", oldNumber: 80, newNumber: 80, text: "func TestHandler2(t *testing.T) {" },
            { kind: "context", oldNumber: 81, newNumber: 81, text: "\tt := setupTestServer(t)" },
            { kind: "context", oldNumber: 82, newNumber: 82, text: "\tseed := Walkthrough{DiffHash: \"abc123\", Risk: Risk{Level: \"medium\"}}" },
            { kind: "context", oldNumber: 83, newNumber: 83, text: "\tt.store.SetWalkthrough(\"proj-1\", seed)" },
            { kind: "context", oldNumber: 84, newNumber: 84, text: "" },
            { kind: "context", oldNumber: 85, newNumber: 85, text: "\tfp := FindingFingerprint(seed.Findings[0])" },
            { kind: "add", newNumber: 86, text: "\tif fp == \"\" {" },
            { kind: "add", newNumber: 87, text: "\t\tt.Fatal(\"expected non-empty fingerprint\")" },
            { kind: "add", newNumber: 88, text: "\t}" },
            { kind: "add", newNumber: 89, text: "\tagain := FindingFingerprint(seed.Findings[0])" },
            { kind: "add", newNumber: 90, text: "\tif again != fp {" },
            { kind: "context", oldNumber: 86, newNumber: 91, text: "\t\tt.Errorf(\"fingerprint changed: %s != %s\", fp, again)" },
            { kind: "context", oldNumber: 87, newNumber: 92, text: "\t}" },
            { kind: "del", oldNumber: 88, text: "\tres := t.do(\"PATCH\", \"/api/findings/\"+fp, dismissBody)" },
            { kind: "add", newNumber: 93, text: "\tres := t.do(\"PATCH\", \"/api/projects/proj-1/findings/\"+fp, dismissBody)" },
            { kind: "del", oldNumber: 89, text: "\tif res.Code != http.StatusOK {" },
            { kind: "add", newNumber: 94, text: "\tif res.Code != http.StatusOK {" },
            { kind: "context", oldNumber: 90, newNumber: 95, text: "\t\tt.Fatalf(\"dismiss: %d\", res.Code)" },
            { kind: "context", oldNumber: 91, newNumber: 96, text: "\t}" },
            { kind: "context", oldNumber: 92, newNumber: 97, text: "" },
            { kind: "del", oldNumber: 93, text: "\twalk := t.getWalkthrough(\"\")" },
            { kind: "add", newNumber: 98, text: "\twalk := t.getWalkthrough(\"proj-1\", \"\")" },
            { kind: "context", oldNumber: 94, newNumber: 99, text: "\tif !walk.DismissedFingerprints[fp] {" },
            { kind: "context", oldNumber: 95, newNumber: 100, text: "\t\tt.Fatal(\"dismissal not recorded\")" },
            { kind: "context", oldNumber: 96, newNumber: 101, text: "\t}" },
            { kind: "add", newNumber: 102, text: "" },
            { kind: "add", newNumber: 103, text: "\t// LRU eviction must not resurrect stale cache entries." },
            { kind: "add", newNumber: 104, text: "\tfor i := 0; i < 7; i++ {" },
            { kind: "add", newNumber: 105, text: "\t\thash := fmt.Sprintf(\"hash-%02d\", i)" },
            { kind: "add", newNumber: 106, text: "\t\tt.store.SetWalkthrough(\"proj-1\", Walkthrough{DiffHash: hash})" },
            { kind: "add", newNumber: 107, text: "\t}" },
            { kind: "add", newNumber: 108, text: "\tif _, ok := t.store.Walkthrough(\"proj-1\", \"hash-00\"); ok {" },
            { kind: "add", newNumber: 109, text: "\t\tt.Fatal(\"expected LRU eviction of hash-00\")" },
            { kind: "add", newNumber: 110, text: "\t}" },
            { kind: "add", newNumber: 111, text: "\tif _, ok := t.store.Walkthrough(\"proj-1\", \"hash-02\"); !ok {" },
            { kind: "add", newNumber: 112, text: "\t\tt.Fatal(\"expected hash-02 to remain cached\")" },
            { kind: "add", newNumber: 113, text: "\t}" },
            { kind: "add", newNumber: 114, text: "}" },
            { kind: "del", oldNumber: 97, text: "}" },
            { kind: "context", oldNumber: 98, newNumber: 115, text: "" },
            { kind: "context", oldNumber: 99, newNumber: 116, text: "func TestAnalyzeConflict(t *testing.T) {" },
            { kind: "context", oldNumber: 100, newNumber: 117, text: "\tt := setupTestServer(t)" },
            { kind: "del", oldNumber: 101, text: "\t_ = t" },
            { kind: "add", newNumber: 118, text: "\tt.store.SetRunning(\"proj-1\")" },
            { kind: "add", newNumber: 119, text: "\tres := t.do(\"POST\", \"/api/projects/proj-1/analyze\", \"\")" },
            { kind: "add", newNumber: 120, text: "\tif res.Code != http.StatusConflict {" },
            { kind: "add", newNumber: 121, text: "\t\tt.Fatalf(\"want 409, got %d\", res.Code)" },
            { kind: "add", newNumber: 122, text: "\t}" },
            { kind: "add", newNumber: 123, text: "}" },
            { kind: "add", newNumber: 124, text: "" },
            { kind: "context", oldNumber: 102, newNumber: 125, text: "func setupTestServer(t *testing.T) *testEnv {" }
          ]
        }
      ]
    },
    {
      path: ".letsreview/config.toml",
      status: "added",
      additions: 23,
      deletions: 0,
      hunks: [
        {
          header: "@@ -0,0 +1,23 @@",
          lines: [
            { kind: "add", newNumber: 1, text: "# letsreview project configuration" },
            { kind: "add", newNumber: 2, text: "# Overrides only what this repo needs differently." },
            { kind: "add", newNumber: 3, text: "" },
            { kind: "add", newNumber: 4, text: "agent = \"opencode\"" },
            { kind: "add", newNumber: 5, text: "model = \"zai/glm-5.3-flash\"" },
            { kind: "add", newNumber: 6, text: "timeout_sec = 120" },
            { kind: "add", newNumber: 7, text: "debounce_sec = 8" },
            { kind: "add", newNumber: 8, text: "max_diff_kb = 150" },
            { kind: "add", newNumber: 9, text: "" },
            { kind: "add", newNumber: 10, text: "# Category hints are advisory; the agent may regroup." },
            { kind: "add", newNumber: 11, text: "[categories]" },
            { kind: "add", newNumber: 12, text: "review = [\"internal/server\"]" },
            { kind: "add", newNumber: 13, text: "ui = [\"internal/server/web\"]" },
            { kind: "add", newNumber: 14, text: "" },
            { kind: "add", newNumber: 15, text: "# Severity floors used when filtering findings." },
            { kind: "add", newNumber: 16, text: "[severity]" },
            { kind: "add", newNumber: 17, text: "bug = \"critical\"" },
            { kind: "add", newNumber: 18, text: "security = \"critical\"" },
            { kind: "add", newNumber: 19, text: "perf = \"warning\"" },
            { kind: "add", newNumber: 20, text: "style = \"nit\"" },
            { kind: "add", newNumber: 21, text: "question = \"info\"" },
            { kind: "add", newNumber: 22, text: "" },
            { kind: "add", newNumber: 23, text: "# style.md sits next to this file and is concatenated into every prompt." }
          ]
        }
      ]
    }
  ],
  summary: "4 files",
  stats: { files: 4, additions: 84, deletions: 12 }
};
