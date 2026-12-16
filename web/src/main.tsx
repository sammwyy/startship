import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import { initTheme } from "./lib/theme";
import { watchDashboardChunks } from "./lib/dashboardReload";
import "../style.css";
import "../traffic.css";
import "../access.css";
import "./styles.css";
import "./uptime.css";
import "./layouts/DashboardHierarchy.css";
import "./layouts/DashboardIdentity.css";

initTheme();
watchDashboardChunks(import.meta.url);
createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App pathname={window.location.pathname} />
  </StrictMode>,
);
