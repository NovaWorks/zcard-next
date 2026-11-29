import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";
import { fileURLToPath, URL } from "node:url";

export default defineConfig({
  plugins: [vue({ template: { transformAssetUrls: false } })],
  base: "/service-page/",
  publicDir: "service-public",
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  build: {
    outDir: "dist/service-page",
    emptyOutDir: true,
    rollupOptions: { input: "service.html" },
  },
});
