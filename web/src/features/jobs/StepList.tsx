import type { JobStep } from "../../api/types";
import { Tag } from "../../ui";
import { stepFacts } from "./stepFacts";

/** Steps as the Definition tab lists them: name, action, group and every fact of the step. */
export function StepList({
  steps,
  groupLabel,
}: {
  steps: JobStep[];
  groupLabel: (id: string) => string;
}) {
  return (
    <ul className="job-list">
      {steps.map((step) => (
        <li key={step.name} aria-label={step.name}>
          <div className="job-step-head">
            <span className="mono job-name">{step.name}</span>
            <Tag className="mono">{step.use}</Tag>
          </div>
          <div className="job-sub">Group: {groupLabel(step.group)}</div>
          {stepFacts(step).map((text) => (
            <div key={text} className="job-sub">
              {text}
            </div>
          ))}
        </li>
      ))}
    </ul>
  );
}
