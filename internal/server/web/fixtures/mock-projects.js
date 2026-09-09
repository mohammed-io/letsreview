// Mock project list for ?mock=1 (Task 1.1).
// Two projects so the vertical tab strip is demonstrably multi-project;
// consumed by app.js mock mode as window.MOCK_PROJECTS.
// proj-alpha hash/risk must match fixtures/walkthrough.json (ooom diff-example).
window.MOCK_PROJECTS = [
  { id: "proj-alpha", repo: "ooom", repoPath: "/tmp/alpha", dirty: true, walkthrough: { status: "idle", hash: "51055e4590aee45ce4e25542423517f40a0c69431585925f4da2a7ae42ab67a6", risk: "medium" } },
  { id: "proj-beta", repo: "other-repo", repoPath: "/tmp/beta", dirty: false, walkthrough: { status: "scheduled", hash: "", risk: "" } }
];
