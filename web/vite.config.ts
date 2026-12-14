/// <reference types="vitest/config" />
import { tanstackRouter } from "@tanstack/router-plugin/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [tanstackRouter({ target: "react", autoCodeSplitting: true }), react()],
  build: {
    outDir: "../services/web/dist",
    emptyOutDir: false,
    sourcemap: false,
    // MapLibre ships as one prebuilt 1.09 MB module that cannot split further;
    // it gets its own chunk below, and the limit sits just above it.
    chunkSizeWarningLimit: 1150,
    rolldownOptions: {
      output: {
        codeSplitting: {
          // Kept apart from app code, which changes far more often, so it stays cached across releases.
          groups: [{ name: "maplibre", test: /node_modules[\\/]maplibre-gl[\\/]/ }],
        },
      },
    },
  },
  test: {
    environment: "jsdom",
    globals: true,
    setupFiles: ["./src/test/setup.ts"],
    css: false,
  },
});
