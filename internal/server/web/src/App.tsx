import { useEffect, useMemo } from "react";
import type { ReactNode } from "react";
import { navigate, useRoute } from "./router";
import { projectsHash } from "./types";
import { setUi } from "./store";
import { bus } from "./lib/bus";
import { probeServer, projectIDFromHash } from "./lib/api";
import Header from "./components/Header";
import Sidebar from "./components/Sidebar";
import SearchModal from "./components/SearchModal";
import KeyboardHint from "./components/KeyboardHint";
import OverviewPage from "./pages/OverviewPage";
import PipelinePage from "./pages/PipelinePage";
import LayerPage from "./pages/LayerPage";
import { BlastRadiusPage } from "./pages/BlastRadiusPage";
import FilesPage from "./pages/FilesPage";
import CommentsPage from "./pages/CommentsPage";
import HistoryPage from "./pages/HistoryPage";
import ProjectsPage from "./pages/ProjectsPage";
import ProvidersPage from "./pages/ProvidersPage";

export default function App() {
  const route = useRoute();
  useMemo(
    () => bus.on("open-search", () => setUi({ searchOpen: true })),
    [],
  );
  // Global ⌘K / Ctrl+K opens search from anywhere. SearchModal handles its
  // own Escape close locally, so this listener only carries the shortcut.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        bus.emit("open-search");
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  // There is no default project: a project-less route only makes sense in
  // static demo preview. With a server, every project-less URL lands on the
  // projects list. (The legacy ?project= query param is gone — the hash is
  // the only carrier.)
  useEffect(() => {
    if (route.name === "projects" || route.name === "settings") return;
    if (route.projectID) return;
    let cancelled = false;
    void probeServer().then((server) => {
      // The hash may have gained a project while the probe ran.
      if (!cancelled && server && !projectIDFromHash()) navigate(projectsHash());
    });
    return () => {
      cancelled = true;
    };
  }, [route.projectID, route.name]);

  let content: ReactNode;
  switch (route.name) {
    case "projects":
      content = <ProjectsPage />;
      break;
    case "overview":
      content = <OverviewPage />;
      break;
    case "blast":
      content = <BlastRadiusPage />;
      break;
    case "pipeline":
      content = <PipelinePage projectID={route.projectID} pass={route.pass} />;
      break;
    case "layer":
      content = <LayerPage layerId={route.layerId} />;
      break;
    case "files":
      content = <FilesPage file={route.file} />;
      break;
    case "comments":
      content = <CommentsPage />;
      break;
    case "history":
      content = <HistoryPage />;
      break;
    case "settings":
      content = <ProvidersPage />;
      break;
  }

  const standalone = route.name === "projects" || route.name === "settings";
  return (
    <div className="flex h-full flex-col bg-ink-950">
      {!standalone ? <Header /> : null}
      {!standalone ? (
        <div className="flex min-h-0 flex-1">
          <Sidebar />
          <main className="relative min-w-0 flex-1">{content}</main>
        </div>
      ) : (
        <main className="min-h-0 flex-1 overflow-y-auto">{content}</main>
      )}
      <SearchModal />
      <KeyboardHint />
    </div>
  );
}
