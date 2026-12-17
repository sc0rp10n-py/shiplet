import { closeSync, openSync } from "node:fs";
import { resolve } from "node:path";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin, type PluginOption } from "vite";

// emptyOutDir wipes dist/, but the Go repo keeps dist/.gitkeep tracked.
function keepGitkeep(): Plugin {
  let outDir = "dist";
  return {
    name: "keep-gitkeep",
    apply: "build",
    configResolved(config) {
      outDir = resolve(config.root, config.build.outDir);
    },
    closeBundle() {
      closeSync(openSync(resolve(outDir, ".gitkeep"), "a"));
    },
  };
}

export default defineConfig(async () => {
  const mock = process.env.MOCK === "1";
  const plugins: PluginOption[] = [react(), tailwindcss(), keepGitkeep()];
  // The mock API only exists in the dev server. Nothing under mocks/ is imported by src/.
  if (mock) plugins.push((await import("./mocks/plugin.ts")).mockApi());
  const target = "http://127.0.0.1:7474";
  return {
    plugins,
    resolve: { alias: { "@": resolve(import.meta.dirname, "src") } },
    server: {
      port: 5173,
      proxy: mock ? undefined : { "/api": target, "/auth": target, "/hooks": target },
    },
    build: {
      outDir: "dist",
      assetsDir: "assets",
      emptyOutDir: true,
      sourcemap: false,
      chunkSizeWarningLimit: 300,
      // Libraries change less often than the app, so they get their own
      // files and stay cached across Shiplet updates.
      rolldownOptions: {
        output: {
          codeSplitting: {
            groups: [
              { name: "react", test: /node_modules[\\/](react|react-dom|scheduler)[\\/]/ },
              { name: "tanstack", test: /node_modules[\\/]@tanstack[\\/]/ },
              { name: "ui", test: /node_modules[\\/](radix-ui|@radix-ui|cmdk|sonner|@floating-ui|lucide-react)[\\/]/ },
            ],
          },
        },
      },
    },
    test: { include: ["src/**/*.test.ts"], environment: "node" },
  };
});
