import type { ReactNode } from "react";
import { InfoPopover } from "./Controls";

export function SectionHeader({ title, help, actions }: { title: string; help: string; actions?: ReactNode }) {
  return (
    <div className="section-head-row activity-section-head">
      <div className="field-label-row">
        <h3>{title}</h3>
        <InfoPopover title={title} text={help} />
      </div>
      <div className="action-group">{actions}</div>
    </div>
  );
}
