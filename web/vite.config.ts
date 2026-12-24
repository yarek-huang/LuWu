import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// 前端构建产物交给 Go 侧嵌入分发（方案 §2.2）：生产下页面与 /api/v1 同源，
// 页面不携带任何凭据，写操作仍走 Origin/CSRF/幂等键。
// 开发期本页面由 vite 提供，/api 代理到本地控制服务（默认 127.0.0.1:7777），
// 不直接访问任何节点或运行时；跨源开发需要服务端加 --allow-origin。
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: "dist",
    emptyOutDir: true,
  },
  server: {
    proxy: {
      "/api": {
        target: "http://127.0.0.1:7777",
        ws: true,
        changeOrigin: false,
      },
    },
  },
});
