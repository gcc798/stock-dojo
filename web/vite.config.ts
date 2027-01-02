import { defineConfig } from "vite";

/** Vite 构建与本地开发代理配置（构建产物输出至 dist/ 供 Go 二进制嵌入）。 */
export default defineConfig({
  server: {
    port: 5173,
    proxy: {
      "/api": {
        target: "http://127.0.0.1:8787",
        changeOrigin: true,
      },
    },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
  },
});
