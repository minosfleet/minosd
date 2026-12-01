// The parts screens are built of (ADR 0088): a card with a tinted header,
// label-value rows, an alert band, and the ⋮ menu of a row (ui/menu.tsx). Plain markup
// over the styles in src/styles/app.css; the accessible pieces underneath
// (the dialog, the palette) stay where they are. Kept out of page.tsx so
// that they load with the screens, not with the shell.

import { useId, type ReactNode } from "react";

import { Icon, type IconName } from "../shell/icons";

/** A card: a header on a tinted ground with its title and actions, then what it holds. */
export function Card({
  title,
  icon,
  actions,
  footer,
  className = "",
  children,
}: {
  title: ReactNode;
  icon?: IconName;
  actions?: ReactNode;
  footer?: ReactNode;
  className?: string;
  children: ReactNode;
}) {
  const id = useId();
  return (
    <section className={`panel ${className}`.trim()} aria-labelledby={id}>
      <div className="ph">
        {icon && <Icon name={icon} />}
        <h2 id={id}>{title}</h2>
        {actions && <div className="r">{actions}</div>}
      </div>
      {children}
      {footer && <div className="pf">{footer}</div>}
    </section>
  );
}

/** Label-value rows, in one column or two. */
export function Details({ items, two = false }: { items: [ReactNode, ReactNode][]; two?: boolean }) {
  return (
    <dl className={two ? "dls cols" : "dls"}>
      {items.map(([k, v], i) => (
        <div key={i}>
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  );
}

const alertIcon: Record<string, IconName> = { warn: "triangle-alert", err: "circle-x", info: "info", ok: "circle-check" };

/** An alert: a coloured band with an icon, a title, a sentence or two, and its button. */
export function Alert({ tone, title, action, children }: { tone: "warn" | "err" | "info" | "ok"; title?: ReactNode; action?: ReactNode; children?: ReactNode }) {
  return (
    <div className={`alert ${tone}`}>
      <Icon name={alertIcon[tone] ?? "info"} />
      <div>
        {title && <h3>{title}</h3>}
        {children}
      </div>
      {action && <div className="acts">{action}</div>}
    </div>
  );
}

// In a module of its own, so that a list that only needs the ⋮ menu (the clusters) does not load the cards with it.
export { RowMenu, type MenuItem } from "./menu";
