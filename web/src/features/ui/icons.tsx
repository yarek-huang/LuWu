// 内联线性图标：1.5px 统一描边、24×24 视口、零外链（同源 CSP 下安全）。
//
// 默认 aria-hidden="true"、focusable="false"（纯装饰，旁边总有文字）。
// 传 label 时改成 role="img" + aria-label，供无文字按钮单独使用。

import type { ReactNode, SVGProps } from "react";

export type IconProps = Omit<SVGProps<SVGSVGElement>, "children" | "width" | "height" | "viewBox"> & {
  /** 像素边长，默认 16。 */
  size?: number;
  /** 可访问名称；传入时图标成为 img，否则对读屏隐藏。 */
  label?: string;
};

function IconBase(props: IconProps & { children: ReactNode }): JSX.Element {
  const { size = 16, label, children, className, ...rest } = props;
  const a11y = label ? { role: "img", "aria-label": label } : { "aria-hidden": true as const };
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.5}
      strokeLinecap="round"
      strokeLinejoin="round"
      focusable="false"
      className={["icon", className ?? ""].join(" ").trim()}
      {...a11y}
      {...rest}
    >
      {children}
    </svg>
  );
}

export function IconInfo(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <circle cx="12" cy="12" r="8.5" />
      <path d="M12 11v5M12 8h.01" />
    </IconBase>
  );
}

export function IconInbox(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M3.5 13.5 6 5.5h12l2.5 8" />
      <path d="M3.5 13.5v4A1 1 0 0 0 4.5 18.5h15a1 1 0 0 0 1-1v-4h-4.5l-1.5 2.5h-5L8 13.5Z" />
    </IconBase>
  );
}

export function IconFolder(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M3.5 7.5a1.5 1.5 0 0 1 1.5-1.5h4l2 2.5h8a1.5 1.5 0 0 1 1.5 1.5v7.5A1.5 1.5 0 0 1 19 19H5a1.5 1.5 0 0 1-1.5-1.5Z" />
    </IconBase>
  );
}

export function IconServer(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="3.5" y="4" width="17" height="6" rx="1.5" />
      <rect x="3.5" y="14" width="17" height="6" rx="1.5" />
      <path d="M7 7h.01M7 17h.01M11 7h6M11 17h6" />
    </IconBase>
  );
}

export function IconCheckSquare(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="4" y="4" width="16" height="16" rx="2" />
      <path d="m8.5 12.2 2.4 2.4 4.6-4.8" />
    </IconBase>
  );
}

export function IconTerminal(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="3" y="4.5" width="18" height="15" rx="2" />
      <path d="m7 9.5 3 2.5-3 2.5M12.5 15H17" />
    </IconBase>
  );
}

export function IconKey(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <circle cx="8" cy="15.5" r="3.5" />
      <path d="m10.6 13 8.4-8.4M16 7.6l2.4 2.4M13.4 10.2l2.4 2.4" />
    </IconBase>
  );
}

export function IconLock(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="5" y="10.5" width="14" height="9.5" rx="1.8" />
      <path d="M8 10.5V8a4 4 0 0 1 8 0v2.5M12 14.5v2" />
    </IconBase>
  );
}

export function IconSignOut(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M10 4.5H6.5A1.5 1.5 0 0 0 5 6v12a1.5 1.5 0 0 0 1.5 1.5H10" />
      <path d="M14 8.5 17.5 12 14 15.5M17.5 12H10" />
    </IconBase>
  );
}

export function IconSun(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <circle cx="12" cy="12" r="3.8" />
      <path d="M12 3.5v2M12 18.5v2M3.5 12h2M18.5 12h2M6 6l1.4 1.4M16.6 16.6 18 18M18 6l-1.4 1.4M7.4 16.6 6 18" />
    </IconBase>
  );
}

export function IconMoon(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M19 14.5A7.5 7.5 0 0 1 9.5 5a7.5 7.5 0 1 0 9.5 9.5Z" />
    </IconBase>
  );
}

export function IconDesktop(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="3" y="4.5" width="18" height="11.5" rx="1.8" />
      <path d="M9 19.5h6M12 16v3.5" />
    </IconBase>
  );
}

export function IconPlus(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M12 5v14M5 12h14" />
    </IconBase>
  );
}

export function IconX(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="m6 6 12 12M18 6 6 18" />
    </IconBase>
  );
}

export function IconArrowsOut(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M14 4.5h5.5V10M10 19.5H4.5V14M19.5 4.5 14 10M4.5 19.5 10 14" />
    </IconBase>
  );
}

export function IconArrowsIn(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M19.5 4.5 14 10M4.5 19.5 10 14M14 4.5h5.5V10M10 19.5H4.5V14" />
    </IconBase>
  );
}

export function IconShieldWarning(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M12 3.5 5 6v5.5c0 4 2.8 7.3 7 9 4.2-1.7 7-5 7-9V6Z" />
      <path d="M12 8.5v4M12 16h.01" />
    </IconBase>
  );
}

export function IconCheck(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="m5 12.5 4.5 4.5L19 7.5" />
    </IconBase>
  );
}

export function IconArrowRight(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M4.5 12h15M13.5 6l6 6-6 6" />
    </IconBase>
  );
}

export function IconRefresh(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M19.5 12a7.5 7.5 0 0 1-13.2 4.9M4.5 12a7.5 7.5 0 0 1 13.2-4.9" />
      <path d="M18 3.5v4h-4M6 20.5v-4h4" />
    </IconBase>
  );
}

export function IconCopy(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="8.5" y="8.5" width="11" height="11" rx="1.8" />
      <path d="M15.5 8.5V6A1.5 1.5 0 0 0 14 4.5H6A1.5 1.5 0 0 0 4.5 6v8A1.5 1.5 0 0 0 6 15.5h2.5" />
    </IconBase>
  );
}

export function IconAlertTriangle(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M12 4.5 20.5 19h-17Z" />
      <path d="M12 10v4M12 16.5h.01" />
    </IconBase>
  );
}

export function IconEye(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M3 12s3.2-6 9-6 9 6 9 6-3.2 6-9 6-9-6-9-6Z" />
      <circle cx="12" cy="12" r="2.8" />
    </IconBase>
  );
}

export function IconChevronRight(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="m9.5 6 6 6-6 6" />
    </IconBase>
  );
}

export function IconListChecks(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M9.5 6.5H20M9.5 12H20M9.5 17.5H20" />
      <path d="m3.5 6.2 1.4 1.4 2.4-2.4M3.5 11.7l1.4 1.4 2.4-2.4M3.5 17.2l1.4 1.4 2.4-2.4" />
    </IconBase>
  );
}

export function IconCircleDot(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <circle cx="12" cy="12" r="8" />
      <circle cx="12" cy="12" r="2.2" fill="currentColor" stroke="none" />
    </IconBase>
  );
}

export function IconSearch(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <circle cx="11" cy="11" r="6" />
      <path d="m15.5 15.5 4 4" />
    </IconBase>
  );
}

export function IconSidebar(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="3.5" y="4.5" width="17" height="15" rx="2" />
      <path d="M9.5 4.5v15" />
    </IconBase>
  );
}

export function IconArrowLeft(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="M19.5 12h-15M10.5 6l-6 6 6 6" />
    </IconBase>
  );
}

export function IconBot(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="4.5" y="8" width="15" height="10.5" rx="2.5" />
      <path d="M12 4.5V8M9.5 13h.01M14.5 13h.01M9.5 15.8h5" />
    </IconBase>
  );
}

export function IconGitBranch(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <circle cx="6.5" cy="5.5" r="2" />
      <circle cx="6.5" cy="18.5" r="2" />
      <circle cx="17.5" cy="8" r="2" />
      <path d="M6.5 7.5v9M17.5 10c0 4.5-4.5 6.5-9 6.5" />
    </IconBase>
  );
}

export function IconDockBottom(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="3.5" y="4.5" width="17" height="15" rx="2" />
      <path d="M3.5 14.5h17" />
    </IconBase>
  );
}

export function IconDockRight(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <rect x="3.5" y="4.5" width="17" height="15" rx="2" />
      <path d="M14.5 4.5v15" />
    </IconBase>
  );
}

export function IconMinimize(props: IconProps): JSX.Element {
  return (
    <IconBase {...props}>
      <path d="m6 9.5 6 6 6-6" />
    </IconBase>
  );
}
