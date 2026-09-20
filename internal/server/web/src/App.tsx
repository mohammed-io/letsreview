import { useMemo } from "react";
import type { ReactNode } from "react";
import { navigate, useRoute } from "./router";
import { routeToHash } from "./types";
import { setUi } from "./store";
import { bus } from "./lib/bus";
import { getProjectID } from "./lib/api";
import Header from "./components/Header";
import Sidebar from "./components/Sidebar";
import RightRail from "./components/RightRail";
import SearchModal from "./components/SearchModal";
import KeyboardHint from "./components/KeyboardHint";
import OverviewPage from "./pages/OverviewPage";
import LayerPage from "./pages/LayerPage";
import { BlastRadiusPage } from "./pages/BlastRadiusPage";
import FilesPage from "./pages/FilesPage";

export default function App() {
  const route = useRoute();
  useMemo(
    () => bus.on("open-search", () => setUi({ searchOpen: true })),
    [],
  );

  // Once the project is known, upgrade the URL to its shareable per-project
  // form (#/project/<id>/…). No-op when the hash already carries the project
  // or when running without a server (demo mode).
  if (!route.projectID) {
    void getProjectID().then((id) => {
      if (!id) return;
      const target = routeToHash(route);
      if (window.location.hash !== target) navigate(target);
    });
  }

  const showRail = route.name !== "blast";

  let content: ReactNode;
  switch (route.name) {
    case "overview":
      content = <OverviewPage />;
      break;
    case "blast":
      content = <BlastRadiusPage />;
      break;
    case "layer":
      content = <LayerPage layerId={route.layerId} />;
      break;
    case "files":
      content = <FilesPage layerId={route.layerId} />;
      break;
  }

  return (
    <div className="flex h-full flex-col bg-ink-950">
      <Header />
      <div className="flex min-h-0 flex-1">
        <Sidebar />
        <main className="relative min-w-0 flex-1">{content}</main>
        {showRail ? <RightRail /> : null}
      </div>
      <SearchModal />
      <KeyboardHint />
    </div>
  );
}
