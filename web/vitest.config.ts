import { defineConfig } from "vitest/config";

// 测试配置单独一份：不需要 React 插件做转换，也避免与 vite 主配置的
// 版本类型互相牵扯。
export default defineConfig({
  test: {
    environment: "jsdom",
    globals: true,
    setupFiles: ["vitest.setup.ts"],
    include: ["src/**/*.test.ts", "src/**/*.test.tsx"],
  },
});
