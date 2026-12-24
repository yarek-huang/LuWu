import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// 前端构建产物交给 Go 侧嵌入分发（方案 §2.2）；开发期只与本地控制服务的
// /api/v1 代理对接，不直接访问任何节点或运行时。
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: "dist",
    emptyOutDir: true,
  },
  server: {
    proxy: {
      "/api": {
        target: "http://127.0.0.1:8787",
        ws: true,
        changeOrigin: false,
      },
    },
  },
});
