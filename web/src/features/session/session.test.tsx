import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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

describe("管理员口令登录（未登录页）", () => {
  const unauthorized = vi.fn(async () => {
    throw Object.assign(new Error("unauthenticated"), {
      status: 401,
      error: { code: "UNAUTHENTICATED", message: "缺少会话 Cookie", retryable: false },
    });
  });

  it("password_enabled 为 false 时只显示一次性引导凭据", async () => {
    const client = shellClient({
      session: unauthorized,
      sessionMethods: vi.fn(async () => ({ password_enabled: false, mode: "active", read_only: false })),
    });
    render(<App client={client} autoRestore />);

    await waitFor(() => expect(screen.getByLabelText("一次性引导凭据")).toBeTruthy());
    await waitFor(() => expect(client.sessionMethods).toHaveBeenCalledTimes(1));
    expect(screen.queryByLabelText("管理员口令")).toBeNull();
    expect(screen.queryByRole("button", { name: "口令登录" })).toBeNull();
  });

  it("替身客户端没有 sessionMethods 时优雅降级，仍只显示一次性引导凭据", async () => {
    const client = shellClient({ session: unauthorized });
    render(<App client={client} autoRestore />);

    await waitFor(() => expect(screen.getByLabelText("一次性引导凭据")).toBeTruthy());
    expect(screen.queryByLabelText("管理员口令")).toBeNull();
  });

  it("password_enabled 为 true 时显示管理员口令登录，成功后进入值班台", async () => {
    const loginWithPassword = vi.fn(async () => ({ ...session, password_enabled: true }));
    const client = shellClient({
      session: unauthorized,
      sessionMethods: vi.fn(async () => ({ password_enabled: true, mode: "active", read_only: false })),
      loginWithPassword,
    });
    render(<App client={client} autoRestore />);

    const field = (await waitFor(() => screen.getByLabelText("管理员口令"))) as HTMLInputElement;
    expect(field.type).toBe("password");
    // 下方的一次性引导凭据一并保留。
    expect(screen.getByLabelText("一次性引导凭据")).toBeTruthy();

    fireEvent.change(field, { target: { value: "  pass with spaces  " } });
    fireEvent.click(screen.getByRole("button", { name: "口令登录" }));

    await waitFor(() => expect(loginWithPassword).toHaveBeenCalledWith("  pass with spaces  "));
    await waitFor(() => expect(screen.getByRole("button", { name: "收件箱" })).toBeTruthy());
    // 登录成功后口令输入框不再留在界面上。
    expect(screen.queryByLabelText("管理员口令")).toBeNull();
  });

  it("空口令不提交", async () => {
    const loginWithPassword = vi.fn(async () => ({ ...session, password_enabled: true }));
    const client = shellClient({
      session: unauthorized,
      sessionMethods: vi.fn(async () => ({ password_enabled: true, mode: "active", read_only: false })),
      loginWithPassword,
    });
    render(<App client={client} autoRestore />);

    const button = (await waitFor(() => screen.getByRole("button", { name: "口令登录" }))) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    fireEvent.submit(button.closest("form") as HTMLFormElement);
    expect(loginWithPassword).not.toHaveBeenCalled();
  });

  it("429 限流如实显示服务端错误，下方一次性引导凭据仍能登录", async () => {
    const bootstrap = vi.fn(async () => ({ ...session, password_enabled: true }));
    const loginWithPassword = vi.fn(async () => {
      throw Object.assign(new Error("rate limited"), {
        status: 429,
        error: {
          code: "RATE_LIMITED",
          message: "口令尝试过于频繁，请稍后再试或使用一次性引导凭据",
          retryable: true,
        },
      });
    });
    const client = shellClient({
      session: unauthorized,
      sessionMethods: vi.fn(async () => ({ password_enabled: true, mode: "active", read_only: false })),
      loginWithPassword,
      bootstrap,
    });
    render(<App client={client} autoRestore />);

    const field = (await waitFor(() => screen.getByLabelText("管理员口令"))) as HTMLInputElement;
    fireEvent.change(field, { target: { value: "wrong-password-1" } });
    fireEvent.click(screen.getByRole("button", { name: "口令登录" }));

    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toContain("口令尝试过于频繁，请稍后再试或使用一次性引导凭据"),
    );
    // 仍停留在未登录页，一次性引导凭据照常可用。
    const credential = screen.getByLabelText("一次性引导凭据") as HTMLInputElement;
    fireEvent.change(credential, { target: { value: "bootstrap-token-1" } });
    fireEvent.click(screen.getByRole("button", { name: "换取会话" }));

    await waitFor(() => expect(bootstrap).toHaveBeenCalledWith("bootstrap-token-1"));
    await waitFor(() => expect(screen.getByRole("button", { name: "收件箱" })).toBeTruthy());
  });

  it("401 口令被拒同样如实显示服务端错误", async () => {
    const client = shellClient({
      session: unauthorized,
      sessionMethods: vi.fn(async () => ({ password_enabled: true, mode: "active", read_only: false })),
      loginWithPassword: vi.fn(async () => {
        throw Object.assign(new Error("rejected"), {
          status: 401,
          error: { code: "PASSWORD_REJECTED", message: "登录口令无效或未启用", retryable: false },
        });
      }),
    });
    render(<App client={client} autoRestore />);

    const field = (await waitFor(() => screen.getByLabelText("管理员口令"))) as HTMLInputElement;
    fireEvent.change(field, { target: { value: "wrong-password-1" } });
    fireEvent.click(screen.getByRole("button", { name: "口令登录" }));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("登录口令无效或未启用"));
    expect(screen.queryByRole("button", { name: "收件箱" })).toBeNull();
  });
});

describe("已登录端的口令管理", () => {
  it("readOnly 恢复模式下不显示口令管理入口", async () => {
    const client = shellClient({
      session: vi.fn(async () => ({ ...session, read_only: true, password_enabled: true })),
    });
    render(<App client={client} autoRestore />);

    await waitFor(() => expect(screen.getByRole("button", { name: "退出本端" })).toBeTruthy());
    expect(screen.queryByRole("button", { name: /口令/ })).toBeNull();
  });

  it("已启用口令的会话显示「管理口令（已启用）」", async () => {
    const client = shellClient({
      session: vi.fn(async () => ({ ...session, read_only: false, password_enabled: true })),
    });
    render(<App client={client} autoRestore />);

    await waitFor(() => expect(screen.getByRole("button", { name: "管理口令（已启用）" })).toBeTruthy());
  });

  it("首次设置口令：拦截长度不足与两次不一致，成功后回调并收起面板", async () => {
    const setPassword = vi.fn(async () => ({ password_enabled: true, updated_at: 100 }));
    const client = shellClient({ setPassword });
    const onPasswordChanged = vi.fn();
    render(<SessionControls client={client} onLogout={vi.fn()} onPasswordChanged={onPasswordChanged} />);

    fireEvent.click(screen.getByRole("button", { name: "设置登录口令" }));
    const newField = screen.getByLabelText("新口令") as HTMLInputElement;
    const confirmField = screen.getByLabelText("确认新口令") as HTMLInputElement;
    expect(newField.type).toBe("password");
    expect(confirmField.type).toBe("password");

    fireEvent.change(newField, { target: { value: "short" } });
    fireEvent.change(confirmField, { target: { value: "short" } });
    fireEvent.click(screen.getByRole("button", { name: "保存口令" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("新口令至少需要 10 个字符"));
    expect(setPassword).not.toHaveBeenCalled();

    fireEvent.change(newField, { target: { value: "long-enough-pass-1" } });
    fireEvent.change(confirmField, { target: { value: "long-enough-pass-2" } });
    fireEvent.click(screen.getByRole("button", { name: "保存口令" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("两次输入的口令不一致"));
    expect(setPassword).not.toHaveBeenCalled();

    fireEvent.change(confirmField, { target: { value: "long-enough-pass-1" } });
    fireEvent.click(screen.getByRole("button", { name: "保存口令" }));

    await waitFor(() => expect(setPassword).toHaveBeenCalledWith("long-enough-pass-1"));
    // 首次设置不带当前口令（只传一个参数）。
    expect(setPassword.mock.calls[0]).toEqual(["long-enough-pass-1"]);
    await waitFor(() => expect(onPasswordChanged).toHaveBeenCalledWith(true));
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("已启用登录口令"));
    expect(screen.queryByLabelText("新口令")).toBeNull();
    expect(screen.getByRole("button", { name: "管理口令（已启用）" })).toBeTruthy();
  });

  it("修改已有口令时带上当前口令；服务端拒绝时如实提示", async () => {
    const setPassword = vi
      .fn()
      .mockRejectedValueOnce(
        Object.assign(new Error("bad"), {
          status: 400,
          error: { code: "INVALID_BODY", message: "当前口令不正确", retryable: false },
        }),
      )
      .mockResolvedValueOnce({ password_enabled: true, updated_at: 200 });
    const client = shellClient({ setPassword });
    const onPasswordChanged = vi.fn();
    render(
      <SessionControls client={client} onLogout={vi.fn()} passwordEnabled onPasswordChanged={onPasswordChanged} />,
    );

    fireEvent.click(screen.getByRole("button", { name: "管理口令（已启用）" }));
    const current = screen.getByLabelText("当前口令") as HTMLInputElement;
    const next = screen.getByLabelText("新口令") as HTMLInputElement;
    const confirm = screen.getByLabelText("确认新口令") as HTMLInputElement;

    fireEvent.change(current, { target: { value: "old-password-123" } });
    fireEvent.change(next, { target: { value: "new-password-123" } });
    fireEvent.change(confirm, { target: { value: "new-password-123" } });
    fireEvent.click(screen.getByRole("button", { name: "更新口令" }));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("当前口令不正确"));
    expect(setPassword).toHaveBeenCalledWith("new-password-123", "old-password-123");

    fireEvent.click(screen.getByRole("button", { name: "更新口令" }));
    await waitFor(() => expect(onPasswordChanged).toHaveBeenCalledWith(true));
    expect(screen.queryByLabelText("当前口令")).toBeNull();
  });

  it("清除口令退回纯凭据登录，成功后清空输入并通知", async () => {
    const clearPassword = vi.fn(async () => ({ password_enabled: false }));
    const client = shellClient({ clearPassword });
    const onPasswordChanged = vi.fn();
    render(
      <SessionControls client={client} onLogout={vi.fn()} passwordEnabled onPasswordChanged={onPasswordChanged} />,
    );

    fireEvent.click(screen.getByRole("button", { name: "管理口令（已启用）" }));
    fireEvent.change(screen.getByLabelText("当前口令"), { target: { value: "old-password-123" } });
    fireEvent.click(screen.getByRole("button", { name: "清除口令（退回纯凭据登录）" }));

    await waitFor(() => expect(clearPassword).toHaveBeenCalledWith("old-password-123"));
    await waitFor(() => expect(onPasswordChanged).toHaveBeenCalledWith(false));
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("已清除登录口令"));
    expect(screen.queryByLabelText("当前口令")).toBeNull();
    expect(screen.getByRole("button", { name: "设置登录口令" })).toBeTruthy();
    expect(screen.queryByDisplayValue("old-password-123")).toBeNull();
  });

  it("清除口令时当前口令为空不提交", async () => {
    const clearPassword = vi.fn(async () => ({ password_enabled: false }));
    const client = shellClient({ clearPassword });
    render(<SessionControls client={client} onLogout={vi.fn()} passwordEnabled />);

    fireEvent.click(screen.getByRole("button", { name: "管理口令（已启用）" }));
    fireEvent.click(screen.getByRole("button", { name: "清除口令（退回纯凭据登录）" }));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("请输入当前口令"));
    expect(clearPassword).not.toHaveBeenCalled();
  });

  it("readOnly 时连已设置口令的入口也隐藏", () => {
    const client = shellClient();
    render(<SessionControls client={client} onLogout={vi.fn()} readOnly passwordEnabled />);

    expect(screen.queryByRole("button", { name: /口令/ })).toBeNull();
    expect(screen.getByRole("button", { name: "生成配对凭据" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "退出本端" })).toBeTruthy();
  });
});

describe("会话模态框（#48）", () => {
  it("配对凭据在模态框里展示，Escape 关闭即销毁内存明文", async () => {
    const client = shellClient();
    render(<SessionControls client={client} onLogout={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));

    const dialog = await waitFor(() => screen.getByRole("dialog", { name: "配对凭据已签发" }));
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    const field = within(dialog).getByLabelText("一次性配对凭据") as HTMLInputElement;
    expect(field.value).toBe("paire-credential-1");
    expect(field.readOnly).toBe(true);

    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByLabelText("一次性配对凭据")).toBeNull();
  });

  it("关闭后再签发：旧明文不留在界面上，只显示最新一串", async () => {
    const client = shellClient({
      issuePairingCredential: vi
        .fn()
        .mockResolvedValueOnce(pairing("paire-credential-1"))
        .mockResolvedValueOnce(pairing("paire-credential-2")),
    });
    render(<SessionControls client={client} onLogout={vi.fn()} />);

    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
    await waitFor(() =>
      expect((screen.getByLabelText("一次性配对凭据") as HTMLInputElement).value).toBe("paire-credential-1"),
    );
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByLabelText("一次性配对凭据")).toBeNull());

    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
    await waitFor(() =>
      expect((screen.getByLabelText("一次性配对凭据") as HTMLInputElement).value).toBe("paire-credential-2"),
    );
    expect(screen.queryByDisplayValue("paire-credential-1")).toBeNull();
  });

  it("复制凭据按钮把明文写入剪贴板并提示已复制", async () => {
    const writeText = vi.fn(async () => undefined);
    const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    try {
      const client = shellClient();
      render(<SessionControls client={client} onLogout={vi.fn()} />);
      fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
      await waitFor(() => expect(screen.getByLabelText("一次性配对凭据")).toBeTruthy());

      fireEvent.click(screen.getByRole("button", { name: "复制凭据" }));
      await waitFor(() => expect(writeText).toHaveBeenCalledWith("paire-credential-1"));
      await waitFor(() => expect(screen.getByText("已复制到剪贴板。")).toBeTruthy());
      // 凭据仍只在页面里，不进存储。
      expect(window.localStorage.length).toBe(0);
    } finally {
      if (original) Object.defineProperty(navigator, "clipboard", original);
      else delete (navigator as unknown as { clipboard?: unknown }).clipboard;
    }
  });

  it("口令表单在模态框里：有输入时 Escape 先确认放弃，关闭不提交，重新打开是空表单", () => {
    const setPassword = vi.fn();
    const client = shellClient({ setPassword });
    render(<SessionControls client={client} onLogout={vi.fn()} />);

    fireEvent.click(screen.getByRole("button", { name: "设置登录口令" }));
    const dialog = screen.getByRole("dialog", { name: "设置登录口令" });
    const newField = within(dialog).getByLabelText("新口令") as HTMLInputElement;
    expect(newField.type).toBe("password");
    fireEvent.change(newField, { target: { value: "long-enough-pass-1" } });
    fireEvent.keyDown(document, { key: "Escape" });

    // 已输入未提交：先展开「表单有未保存的改动」确认条，确认放弃才关闭（#72 P1-04）。
    expect(screen.getByRole("dialog", { name: "设置登录口令" })).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(screen.getByRole("button", { name: "放弃更改并关闭" }));

    expect(screen.queryByRole("dialog")).toBeNull();
    expect(setPassword).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "设置登录口令" }));
    expect((screen.getByLabelText("新口令") as HTMLInputElement).value).toBe("");
    expect((screen.getByLabelText("确认新口令") as HTMLInputElement).value).toBe("");
  });

  it("打开口令模态框会丢掉已签发但未保存的配对凭据", async () => {
    const client = shellClient();
    render(<SessionControls client={client} onLogout={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
    await waitFor(() => expect(screen.getByLabelText("一次性配对凭据")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "设置登录口令" }));
    expect(screen.queryByLabelText("一次性配对凭据")).toBeNull();
    expect(screen.getByRole("dialog", { name: "设置登录口令" })).toBeTruthy();
  });
});

describe("登录页与口令管理的 InfoTip（#56）", () => {
  const unauthorized = vi.fn(async () => {
    throw Object.assign(new Error("unauthenticated"), {
      status: 401,
      error: { code: "UNAUTHENTICATED", message: "缺少会话 Cookie", retryable: false },
    });
  });

  it("未登录卡片：管理员口令与一次性引导凭据旁的 ⓘ 可展开，原有 label 关联不变", async () => {
    const client = shellClient({
      session: unauthorized,
      sessionMethods: vi.fn(async () => ({ password_enabled: true, mode: "active", read_only: false })),
    });
    render(<App client={client} autoRestore />);

    const passwordInput = (await waitFor(() => screen.getByLabelText("管理员口令"))) as HTMLInputElement;
    const bootstrapInput = screen.getByLabelText("一次性引导凭据") as HTMLInputElement;
    expect(passwordInput.id).toBe("admin-password");
    expect(bootstrapInput.id).toBe("bootstrap");
    // 原有 <label htmlFor> 与输入框的关联保持精确。
    expect(document.querySelector('label[for="admin-password"]')?.textContent).toBe("管理员口令");
    expect(document.querySelector('label[for="bootstrap"]')?.textContent).toBe("一次性引导凭据");

    fireEvent.click(screen.getByRole("button", { name: "管理员口令填写说明" }));
    const passwordPopover = screen.getByRole("region", { name: "管理员口令填写说明" });
    expect(passwordPopover.textContent).toContain("本机管理员密码");
    expect(passwordPopover.textContent).toContain("HttpOnly");

    // 打开另一个帮助浮层时自动收起前一个。
    fireEvent.click(screen.getByRole("button", { name: "一次性引导凭据填写说明" }));
    expect(screen.queryByRole("region", { name: "管理员口令填写说明" })).toBeNull();
    const credentialPopover = screen.getByRole("region", { name: "一次性引导凭据填写说明" });
    expect(credentialPopover.textContent).toContain("单次兑换即作废");
    expect(credentialPopover.textContent).toContain("不会写入本地存储");
  });

  it("设置口令弹窗：新口令 / 确认新口令的 ⓘ 可展开，Escape 只关浮层不关弹窗", () => {
    const client = shellClient();
    render(<SessionControls client={client} onLogout={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "设置登录口令" }));
    const dialog = screen.getByRole("dialog", { name: "设置登录口令" });
    expect((within(dialog).getByLabelText("新口令") as HTMLInputElement).id).toBe("password-new");
    expect((within(dialog).getByLabelText("确认新口令") as HTMLInputElement).id).toBe("password-confirm");

    fireEvent.click(within(dialog).getByRole("button", { name: "新口令填写说明" }));
    const popover = screen.getByRole("region", { name: "新口令填写说明" });
    expect(popover.textContent).toContain("至少 10 个字符");
    expect(popover.textContent).toContain("不写入 localStorage");

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "新口令填写说明" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "设置登录口令" })).toBeTruthy();

    fireEvent.click(within(dialog).getByRole("button", { name: "确认新口令填写说明" }));
    expect(screen.getByRole("region", { name: "确认新口令填写说明" })).toBeTruthy();
  });

  it("管理口令弹窗：当前口令 / 新口令 / 确认新口令的 ⓘ 可展开且互斥单开", () => {
    const client = shellClient();
    render(<SessionControls client={client} onLogout={vi.fn()} passwordEnabled />);
    fireEvent.click(screen.getByRole("button", { name: "管理口令（已启用）" }));
    const dialog = screen.getByRole("dialog", { name: "管理登录口令" });
    expect((within(dialog).getByLabelText("当前口令") as HTMLInputElement).id).toBe("password-current");

    fireEvent.click(within(dialog).getByRole("button", { name: "当前口令填写说明" }));
    expect(screen.getByRole("region", { name: "当前口令填写说明" })).toBeTruthy();

    fireEvent.click(within(dialog).getByRole("button", { name: "新口令填写说明" }));
    expect(screen.queryByRole("region", { name: "当前口令填写说明" })).toBeNull();
    expect(screen.getByRole("region", { name: "新口令填写说明" })).toBeTruthy();
  });

  it("配对凭据弹窗：一次性配对凭据旁的 ⓘ 说明单次有效与退出签发端联动废止", async () => {
    const client = shellClient();
    render(<SessionControls client={client} onLogout={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "生成配对凭据" }));
    const dialog = await waitFor(() => screen.getByRole("dialog", { name: "配对凭据已签发" }));
    const field = within(dialog).getByLabelText("一次性配对凭据") as HTMLInputElement;
    expect(field.value).toBe("paire-credential-1");

    fireEvent.click(within(dialog).getByRole("button", { name: "一次性配对凭据填写说明" }));
    const popover = screen.getByRole("region", { name: "一次性配对凭据填写说明" });
    expect(popover.textContent).toContain("单次兑换即作废");
    expect(popover.textContent).toContain("超时自动失效");
    expect(popover.textContent).toContain("退出签发端会立即联动废止未使用的配对凭据");

    // 第一次 Escape 只关浮层，凭据仍在弹窗里；第二次才关弹窗。
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "一次性配对凭据填写说明" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "配对凭据已签发" })).toBeTruthy();
    expect((screen.getByLabelText("一次性配对凭据") as HTMLInputElement).value).toBe("paire-credential-1");

    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByLabelText("一次性配对凭据")).toBeNull();
  });
});

describe("紧凑顶栏会话按钮（#64）", () => {
  it("可见文字包在 .session-controls__label 并带 title，可访问名称不变，挂载不写 localStorage", () => {
    const setItem = vi.spyOn(Storage.prototype, "setItem");
    try {
      const client = shellClient();
      const { container, unmount } = render(<SessionControls client={client} onLogout={vi.fn()} />);

      const pair = screen.getByRole("button", { name: "生成配对凭据" });
      expect(pair.querySelector(".session-controls__label")?.textContent).toBe("生成配对凭据");
      expect(pair.getAttribute("title")).toBe("生成配对凭据");
      // 窄屏 display:none 会移出无障碍树，所以按钮显式带 aria-label、可见文字 aria-hidden。
      expect(pair.getAttribute("aria-label")).toBe("生成配对凭据");
      expect(pair.querySelector(".session-controls__label")?.getAttribute("aria-hidden")).toBe("true");

      const password = screen.getByRole("button", { name: "设置登录口令" });
      expect(password.querySelector(".session-controls__label")?.textContent).toBe("设置登录口令");
      expect(password.getAttribute("title")).toBe("设置登录口令");
      expect(password.getAttribute("aria-label")).toBe("设置登录口令");
      expect(password.querySelector(".session-controls__label")?.getAttribute("aria-hidden")).toBe("true");

      const logout = screen.getByRole("button", { name: "退出本端" });
      expect(logout.querySelector(".session-controls__label")?.textContent).toBe("退出本端");
      expect(logout.getAttribute("title")).toBe("退出本端");
      expect(logout.getAttribute("aria-label")).toBe("退出本端");
      expect(logout.querySelector(".session-controls__label")?.getAttribute("aria-hidden")).toBe("true");

      expect(container.querySelectorAll(".session-controls__actions .session-controls__label").length).toBe(3);
      expect(setItem).not.toHaveBeenCalled();
      expect(window.localStorage.length).toBe(0);

      unmount();
      render(<SessionControls client={client} onLogout={vi.fn()} passwordEnabled />);
      const manage = screen.getByRole("button", { name: "管理口令（已启用）" });
      expect(manage.querySelector(".session-controls__label")?.textContent).toBe("管理口令（已启用）");
      expect(manage.getAttribute("title")).toBe("管理口令（已启用）");
      expect(manage.getAttribute("aria-label")).toBe("管理口令（已启用）");
      expect(manage.querySelector(".session-controls__label")?.getAttribute("aria-hidden")).toBe("true");
      expect(window.localStorage.length).toBe(0);
    } finally {
      setItem.mockRestore();
    }
  });
});
