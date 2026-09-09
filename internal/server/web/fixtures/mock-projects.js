// Mock project list for ?mock=1 (Task 1.1).
// Two projects so the vertical tab strip is demonstrably multi-project;
// consumed by app.js mock mode as window.MOCK_PROJECTS.
window.MOCK_PROJECTS = [
  { id: "proj-alpha", repo: "code-review-assistant", repoPath: "/tmp/alpha", dirty: true, walkthrough: { status: "idle", hash: "mock-hash-0001", risk: "medium" } },
  { id: "proj-beta", repo: "other-repo", repoPath: "/tmp/beta", dirty: false, walkthrough: { status: "scheduled", hash: "", risk: "" } }
];
