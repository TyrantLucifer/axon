import "./polyfills";
import React from "react";
import ReactDOM from "react-dom/client";
import { AxonApp } from "./app/AxonApp";
import { initPwaLifecycle } from "./stores/pwaStore";
import { installBasePathFetchPatch } from "./utils/basePath";
import { installGlobalChunkErrorRecovery } from "./utils/chunkRecovery";

installBasePathFetchPatch();
installGlobalChunkErrorRecovery();
initPwaLifecycle();

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <AxonApp />
  </React.StrictMode>
);
