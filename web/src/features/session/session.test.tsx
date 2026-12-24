import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { LuWuClient, PairingCredential, SessionInfo } from "../../api/client";
import { LuWuClient as RealClient } from "../../api/client";
import { App } from "../../App";
import { SessionControls } from "./SessionControls";

// 这一组用例覆盖 #29 的浏览器侧三条行为：
//   1. 刷新恢复（GET /session）；
//   2. 独立退出（DELETE /session 只注销本端）；
//   3. 已登录端「明确点击」才生成另一端用的一次性配对凭据，且凭据不外泄到 URL。
// xterm 需要 canvas，jsdom 里没有，与其它用例一样用替身。
vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    loadAddon(): void {}
    open(): void {}
    reset(): void {}
    write(): void {}
    dispose(): void {}
    onData(): { dispose: () => void } {
      return { dispose: () => undefined };
    }
    onResize(): { dispose: () => void } {
      return { dispose: () => undefined };
    }
  },
}));
vi.mock("@xterm/addon-fit", () => ({
  FitAddon: class {
    fit(): void {}
  },
}));
vi.mock("@xterm/xterm/css/xterm.css", () => ({}));

const session: SessionInfo = {
  session_id: "ses-1",
  actor_id: "act-1",
  csrf_token: "csrf-token-1",
  expires_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  mode: "active",
  read_only: false,
};

function pairing(credential: string): PairingCredential {
  return {
    credential_id: "cred-" + credential,
    credential,
    issued_by_session: "ses-1",
    issued_at: Date.UTC(2026, 2, 1, 11, 0, 0),
    expires_at: Date.UTC(2026, 2, 1, 11, 5, 0),
    transport: "body",
  };
}

/** shellClient stubs the inbox reads and the session surface. */
function shellClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    setCSRF: vi.fn(),
    session: vi.fn(async () => session),
    logout: vi.fn(async () => undefined),
    issuePairingCredential: vi.fn(async () => pairing("paire-credential-1")),
    inbox: vi.fn(async () => ({ items: [], cursor: 0 })),
    eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & {
    session: ReturnType<typeof vi.fn>;
    logout: ReturnType<typeof vi.fn>;
    issuePairingCredential: ReturnType<typeof vi.fn>;
    setCSRF: ReturnType<typeof vi.fn>;
  };
}

describe("刷新恢复与独立退出", () => {
  it("刷新后凭据没进输入框：GET /session 认出了已有会话就直接进值班台", async () => {
    const client = shellClient();
    render(<App client={client} autoRestore />);

    await waitFor(() => expect(screen.getByRole("button", { name: "收件箱" })).toBeTruthy());
    expect(client.session).toHaveBeenCalledTimes(1);
    // 页面拿不到 Cookie，只把 CSRF 令牌取回来。
    expect(client.session).toHaveBeenCalledWith();
    // 恢复会话不需要重新粘贴凭据。
    expect(screen.queryByLabelText("一次性引导凭据")).toBeNull();
  });

  it("没有会话时回到粘贴凭据的入口，而且不会自己去签发凭据", async () => {
    const client = shellClient({
      session: vi.fn(async () => {
        throw Object.assign(new Error("unauthenticated"), {
          status: 401,
          error: { code: "UNAUTHENTICATED", message: "缺少会话 Cookie", retryable: false },
        });
      }),
    });
    render(<App client={client} autoRestore />);

    await waitFor(() => expect(screen.getByLabelText("一次性引导凭据")).toBeTruthy());
    // 挂载时不签发任何配对凭据：只有明确点击才签发。
    expect(client.issuePairingCredential).not.toHaveBeenCalled();
  });

  it("粘贴凭据换会话后清空输入框", async () => {
    const bootstrap = vi.fn(async () => session);
    const client = shellClient({
      session: vi.fn(async () => {
        throw new Error("unauthenticated");
      }),
      bootstrap,
    });
    render(<App client={client} autoRestore />);

    const input = (await waitFor(() => screen.getByLabelText("一次性引导凭据"))) as HTMLInputElement;
    fireEvent.change(input, { target: { value: "  one-time-credential  " } });
    fireEvent.click(screen.getByRole("button", { name: "换取会话" }));

    await waitFor(() => expect(bootstrap).toHaveBeenCalledWith("one-time-credential"));
    await waitFor(() => expect(screen.getByRole("button", { name: "收件箱" })).toBeTruthy());
  });

  it("退出本端只调用一次 DELETE /session，之后回到登录入口", async () => {
    const client = shellClient();
    render(<App client={client} autoRestore />);
    await waitFor(() => expect(screen.getByRole("button", { name: "退出本端" })).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "退出本端" }));

    await waitFor(() => expect(client.logout).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.getByLabelText("一次性引导凭据")).toBeTruthy());
    // 退出后值班台不再可见，也没有停留的凭据。
    expect(screen.queryByRole("button", { name: "收件箱" })).toBeNull();
  });
});

describe("另一端的一次性配对凭据", () => {
  it("挂载时不签发，明确点击后才签发并只显示这一次", async () => {
    const client = shellClient();
    const onLogout = vi.fn();
    render(<SessionControls client={client} onLogout={onLogout} />);

    expect(client.issuePairingCredential).not.toHaveBeenCalled();
    expect(screen.queryByLabelText("一次性配对凭据")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));

    const field = (await waitFor(() => screen.getByLabelText("一次性配对凭据"))) as HTMLInputElement;
    expect(client.issuePairingCredential).toHaveBeenCalledTimes(1);
    expect(field.value).toBe("paire-credential-1");
    // 只读：不会被误改，也不会被当成表单提交的一部分。
    expect(field.readOnly).toBe(true);
    expect(field.hasAttribute("name")).toBe(false);
  });

  it("第二次点击重新签发，界面上只留最新的一串", async () => {
    const client = shellClient({
      issuePairingCredential: vi
        .fn()
        .mockResolvedValueOnce(pairing("paire-credential-1"))
        .mockResolvedValueOnce(pairing("paire-credential-2")),
    });
    render(<SessionControls client={client} onLogout={vi.fn()} />);

    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
    await waitFor(() => expect((screen.getByLabelText("一次性配对凭据") as HTMLInputElement).value).toBe("paire-credential-1"));

    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
    await waitFor(() => expect((screen.getByLabelText("一次性配对凭据") as HTMLInputElement).value).toBe("paire-credential-2"));
    expect(client.issuePairingCredential).toHaveBeenCalledTimes(2);
    expect(screen.queryByDisplayValue("paire-credential-1")).toBeNull();
  });

  it("凭据不进地址栏、不进链接、不进存储", async () => {
    const before = window.location.href;
    const client = shellClient();
    render(<SessionControls client={client} onLogout={vi.fn()} />);

    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
    await waitFor(() => expect(screen.getByLabelText("一次性配对凭据")).toBeTruthy());

    // 没有任何链接把凭据带出去：页面里没有 a[href] 含凭据。
    const anchors = Array.from(document.querySelectorAll("a[href]"));
    for (const anchor of anchors) {
      expect(anchor.getAttribute("href") ?? "").not.toContain("paire-credential-1");
    }
    // 地址栏与本地存储都没有。
    expect(window.location.href).toBe(before);
    expect(window.location.href).not.toContain("paire-credential-1");
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);
  });

  it("退出本端时抹掉已显示的凭据", async () => {
    const client = shellClient();
    const onLogout = vi.fn();
    render(<SessionControls client={client} onLogout={onLogout} />);

    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
    await waitFor(() => expect(screen.getByLabelText("一次性配对凭据")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "退出本端" }));
    await waitFor(() => expect(onLogout).toHaveBeenCalledTimes(1));
    expect(screen.queryByLabelText("一次性配对凭据")).toBeNull();
  });

  it("签发失败时提示原因，不显示假凭据", async () => {
    const client = shellClient({
      issuePairingCredential: vi.fn(async () => {
        throw Object.assign(new Error("forbidden"), {
          status: 403,
          error: { code: "CSRF_REQUIRED", message: "缺少 CSRF 令牌", retryable: false },
        });
      }),
    });
    render(<SessionControls client={client} onLogout={vi.fn()} />);

    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("缺少 CSRF 令牌"));
    expect(screen.queryByLabelText("一次性配对凭据")).toBeNull();
  });
});

describe("会话接口的线上形状", () => {
  it("GET /session 取回 CSRF；配对凭据走正文 POST，从不带 Idempotency-Key", async () => {
    const calls: { url: string; method: string; headers: Record<string, string>; body?: string }[] = [];
    const fetchImpl = (async (url: string, init?: RequestInit) => {
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ url, method: init?.method ?? "GET", headers, body: init?.body as string | undefined });
      const data =
        url.endsWith("/api/v1/session")
          ? session
          : url.endsWith("/pairing-credentials")
            ? { pairing: pairing("paire-credential-9") }
            : { revoked: true };
      return new Response(JSON.stringify({ data, request_id: "req-1" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }) as unknown as typeof fetch;

    const client = new RealClient({ fetchImpl });
    await client.session();
    const issued = await client.issuePairingCredential();
    await client.logout();

    expect(issued.credential).toBe("paire-credential-9");
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "GET /api/v1/session",
      "POST /api/v1/session/pairing-credentials",
      "DELETE /api/v1/session",
    ]);
    // 凭据走正文，URL 里没有任何凭据。
    for (const call of calls) {
      expect(call.url).not.toContain("paire-credential-9");
      expect(call.url).not.toContain("token=");
    }
    // 会话与配对都豁免幂等键；签发与注销带上会话绑定的 CSRF 令牌。
    expect(calls.some((c) => "Idempotency-Key" in c.headers)).toBe(false);
    expect(calls[1]?.headers["X-LuWu-CSRF"]).toBe("csrf-token-1");
    expect(calls[1]?.body).toBe("{}");
    expect(calls[2]?.headers["X-LuWu-CSRF"]).toBe("csrf-token-1");
    // GET /session 不需要 CSRF。
    expect(calls[0]?.headers["X-LuWu-CSRF"]).toBeUndefined();
  });
});
