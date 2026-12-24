import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import "./styles/base.css";
import { App } from "./App.tsx";

const rootElement = document.getElementById("root");
if (rootElement === null) {
  throw new Error("HookFlow root container #root was not found");
}

createRoot(rootElement).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
