// 管理页面共用的小件：表单字段、错误提示、键值对与一次性动作的忙/错状态。
//
// 视觉沿用值班台的纸面风格：标签在上、输入在下、错误用砖色。这里不做任何
// 业务判断，也不吞掉服务端返回的错误码——界面上要能看出是哪一条被拒了。

import { useCallback, useState, type ReactNode } from "react";

/** describeError 把服务端错误信封变成一行中文，保留错误码。 */
export function describeError(err: unknown): string {
  const failure = err as { error?: { message?: string; code?: string }; message?: string };
  if (failure?.error?.message) {
    return failure.error.code ? `${failure.error.message}（${failure.error.code}）` : failure.error.message;
  }
  if (failure?.message) return failure.message;
  return String(err);
}

export function Field(props: { label: string; hint?: string; children: ReactNode }): JSX.Element {
  return (
    <label className="field">
      <span className="field__label">{props.label}</span>
      {props.children}
      {props.hint && <span className="field__hint">{props.hint}</span>}
    </label>
  );
}

export function TextInput(
  props: React.InputHTMLAttributes<HTMLInputElement> & { mono?: boolean },
): JSX.Element {
  const { mono, className, ...rest } = props;
  return <input {...rest} className={["input", mono ? "mono" : "", className ?? ""].join(" ").trim()} />;
}

export function TextArea(props: React.TextareaHTMLAttributes<HTMLTextAreaElement>): JSX.Element {
  const { className, ...rest } = props;
  return <textarea {...rest} className={["input", className ?? ""].join(" ").trim()} />;
}

export function Select(props: React.SelectHTMLAttributes<HTMLSelectElement>): JSX.Element {
  const { className, children, ...rest } = props;
  return (
    <select {...rest} className={["input", className ?? ""].join(" ").trim()}>
      {children}
    </select>
  );
}

/** Alert 显示一条失败原因；空字符串不渲染，避免占位。 */
export function Alert(props: { message?: string | null }): JSX.Element | null {
  if (!props.message) return null;
  return (
    <p role="alert" className="alert">
      {props.message}
    </p>
  );
}

/** Facts 是只读的键值对：字段缺失时显示「—」，不替服务端猜值。 */
export function Facts(props: { rows: [string, ReactNode][] }): JSX.Element {
  return (
    <dl className="facts">
      {props.rows.map(([key, value]) => (
        <div key={key} style={{ display: "contents" }}>
          <dt>{key}</dt>
          <dd>{value === undefined || value === null || value === "" ? "—" : value}</dd>
        </div>
      ))}
    </dl>
  );
}

export type Action = {
  busy: boolean;
  error: string | null;
  /** run 执行一次写操作；成功返回 true，失败把原因留在 error 里。 */
  run: (fn: () => Promise<void>) => Promise<boolean>;
  clear: () => void;
};

/** useAction 管一次写操作的忙与错，避免每个按钮各写一遍 try/catch。 */
export function useAction(): Action {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const run = useCallback(async (fn: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
      return true;
    } catch (err) {
      setError(describeError(err));
      return false;
    } finally {
      setBusy(false);
    }
  }, []);
  const clear = useCallback(() => setError(null), []);
  return { busy, error, run, clear };
}

/** formatTime 显示本地时间到秒；没有时间戳时显示「—」。 */
export function formatTime(ms?: number | null): string {
  if (typeof ms !== "number" || !Number.isFinite(ms) || ms <= 0) return "—";
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}
