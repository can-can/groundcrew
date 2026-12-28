import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The build result goes into the broker (go:embed). The content security policy
// of the broker permits only files of the broker: no inline script and no data:
// address of a font.
export default defineConfig({
  base: "./",
  plugins: [react()],
  build: {
    outDir: "../sandbox/internal/broker/page/dist",
    emptyOutDir: true,
    assetsInlineLimit: 0,
    modulePreload: false,
    target: "es2023",
    reportCompressedSize: false,
  },
});
