// Mock project list for ?mock=1 (Task 1.1).
// Two projects so the vertical tab strip is demonstrably multi-project;
// consumed by app.js mock mode as window.MOCK_PROJECTS.
// proj-alpha hash/risk must match fixtures/walkthrough.json (diff-example).
window.MOCK_PROJECTS = [
  { id: "proj-alpha", repo: "resume-cli-ruby", repoPath: "/tmp/alpha", dirty: true, walkthrough: { status: "idle", hash: "652f8f7a95694f1864bd1c419bd3f1161b7a7c0e759f71a7961c6d3e6d75ac98", risk: "low" } },
  { id: "proj-beta", repo: "other-repo", repoPath: "/tmp/beta", dirty: false, walkthrough: { status: "scheduled", hash: "", risk: "" } }
];
