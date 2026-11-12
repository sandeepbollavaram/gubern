import type { ReactNode } from "react";

export function PageHeader({ title, body, action }: { title: string; body: string; action?: ReactNode }) {
  return (
    <header className="mb-6 flex flex-wrap items-end justify-between gap-4">
      <div>
        <h1 className="text-[28px] font-bold leading-[34px] tracking-[-0.4px]">{title}</h1>
        <p className="mt-1 text-sm text-muted">{body}</p>
      </div>
      {action && <div className="shrink-0">{action}</div>}
    </header>
  );
}
