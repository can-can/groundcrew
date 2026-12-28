import { QueryClientProvider } from "@tanstack/react-query";
import { createRoot } from "react-dom/client";
import { client } from "./api/query.ts";
import { App } from "./app/App.tsx";
import "./app/checks.ts";
import "./styles/tokens.css";
import "./styles/app.css";
import "./styles/shell.css";
import "./styles/planes.css";
import "./styles/now.css";
import "./styles/setup.css";
import "./styles/start.css";
import "./styles/tools.css";
import "./styles/tasks.css";
import "./styles/machines.css";
import "./styles/access.css";
import "./onboarding/onboarding.css";

// No StrictMode: it runs each effect two times, and a one-time link works one time.
const root = document.getElementById("root");
if (root)
  createRoot(root).render(
    <QueryClientProvider client={client}>
      <App />
    </QueryClientProvider>,
  );
