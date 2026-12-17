import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import { PreferencesProvider } from "@/lib/context";
import { App } from "./app";
import "./styles.css";

const client = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 10_000,
      retry: (count, error) => count < 1 && (!(error instanceof ApiError) || error.status >= 500),
    },
  },
});

const root = document.getElementById("root");
if (!root) throw new Error("RunIsle mount is missing.");
createRoot(root).render(
  <StrictMode>
    <BrowserRouter>
      <QueryClientProvider client={client}>
        <PreferencesProvider><App /></PreferencesProvider>
      </QueryClientProvider>
    </BrowserRouter>
  </StrictMode>,
);
