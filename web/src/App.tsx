import { BrowserRouter } from "react-router";

import { AppProviders } from "./app/AppProviders.tsx";
import { AppRoutes } from "./app/router.tsx";
import { AppErrorBoundary } from "./components/errors/AppErrorBoundary.tsx";

export function App() {
  return (
    <AppErrorBoundary>
      <BrowserRouter>
        <AppProviders>
          <AppRoutes />
        </AppProviders>
      </BrowserRouter>
    </AppErrorBoundary>
  );
}
