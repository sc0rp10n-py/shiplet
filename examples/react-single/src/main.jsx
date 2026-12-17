import { createRoot } from "react-dom/client";
import { VERSION } from "./version.js";

// VITE_ values are baked into the bundle at build time.
const greeting = import.meta.env.VITE_GREETING ?? "hello";

createRoot(document.getElementById("root")).render(
  <main>
    <h1>{greeting}</h1>
    <p>react-single {VERSION}</p>
  </main>,
);
