import { createRoot } from "react-dom/client";
import { VERSION, greeting } from "@example/shared";

createRoot(document.getElementById("root")).render(
  <main>
    <h1>{greeting(import.meta.env.VITE_GREETING)}</h1>
    <p>workspace web {VERSION}</p>
  </main>,
);
