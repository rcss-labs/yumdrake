import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { JobGroup, JobStep } from "../../api/types";
import { Card, Segmented } from "../../ui";
import { StepList } from "./StepList";
import { stepFacts } from "./stepFacts";
import {
  arrowPath,
  computeColumns,
  isReadOnlyStep,
  neighbours,
  pathData,
  routeWire,
  type Rect,
  type WireLayout,
} from "./stepsFlowModel";
import "./steps-flow.css";

interface Lane {
  id: string;
  label: string;
  services: number;
  steps: JobStep[];
}

interface DrawnWire {
  key: string;
  d: string;
  arrow: string;
  lit: boolean;
  whole: boolean;
}

interface Drawing {
  wires: DrawnWire[];
  rail: string[];
}

const serviceCount = (n: number) => `${n} ${n === 1 ? "service" : "services"}`;

function lanesOf(steps: JobStep[], groups: JobGroup[]): Lane[] {
  const lanes: Lane[] = groups.map((group) => ({
    id: group.id,
    label: group.label,
    services: (group.services ?? []).length,
    steps: steps.filter((step) => step.group === group.id),
  }));
  // A step of a group the job does not declare still gets a lane, so it is never hidden.
  for (const step of steps) {
    if (groups.some((group) => group.id === step.group)) continue;
    const lane = lanes.find((l) => l.id === step.group);
    if (lane) lane.steps.push(step);
    else lanes.push({ id: step.group, label: step.group, services: 0, steps: [step] });
  }
  return lanes;
}

function rectOf(element: Element, base: DOMRect): Rect {
  const r = element.getBoundingClientRect();
  return {
    l: r.left - base.left,
    r: r.right - base.left,
    t: r.top - base.top,
    b: r.bottom - base.top,
  };
}

const isStacked = () =>
  typeof window.matchMedia === "function" &&
  window.matchMedia("(max-width: 720px)").matches;

/** Measures the rendered boxes and routes every wait as a wire (see routeWire for the rules they keep). */
function drawFlow(
  canvas: HTMLElement,
  steps: JobStep[],
  columns: Map<string, number>,
  selected: string | null,
): Drawing {
  const base = canvas.getBoundingClientRect();
  if (base.width === 0) return { wires: [], rail: [] };
  const stacked = isStacked();
  const nodes = new Map<string, Rect>();
  canvas.querySelectorAll<HTMLElement>("[data-flow-node]").forEach((el) => {
    nodes.set(el.dataset.flowNode!, rectOf(el, base));
  });
  const laneEls = [...canvas.querySelectorAll<HTMLElement>("[data-flow-lane]")];
  const lanes = laneEls.map((el) => {
    const cols = [...el.querySelectorAll<HTMLElement>("[data-flow-col]")].map((c) =>
      rectOf(c, base),
    );
    return {
      id: el.dataset.flowLane!,
      rect: rectOf(el, base),
      grid: rectOf(el.querySelector("[data-flow-cols]")!, base),
      cols,
    };
  });
  const gaps = (lanes[0]?.cols ?? []).slice(1).map((col, i) => ({
    l: lanes[0]!.cols[i]!.r,
    r: col.l,
  }));
  const used = new Map<string, number>();
  const wires: DrawnWire[] = [];
  for (const step of steps) {
    const target = nodes.get(step.name);
    const targetColumn = columns.get(step.name) ?? 0;
    for (const [index, need] of (step.needs ?? []).entries()) {
      const source = nodes.get(need.step);
      const sourceColumn = columns.get(need.step);
      const sourceStep = steps.find((s) => s.name === need.step);
      if (!target || !source || sourceColumn === undefined || !sourceStep) continue;
      if (targetColumn <= sourceColumn) continue; // a wait that closes a cycle has no left-to-right wire
      const lane = lanes.find((l) => l.id === sourceStep.group);
      const targetLane = lanes.find((l) => l.id === step.group);
      if (!lane || !targetLane) continue;
      const slot = used.get(lane.id) ?? 0;
      used.set(lane.id, slot + 1);
      const layout: WireLayout = {
        mode: stacked ? "stacked" : "row",
        source,
        target,
        sourceColumn,
        targetColumn,
        sameLane: lane.id === targetLane.id,
        slot,
        gaps,
        channel: { l: lane.rect.l, r: lane.rect.r, t: lane.grid.b + 2, b: lane.rect.b - 2 },
        belowSource: lane.cols[sourceColumn]!.b + 8,
        aboveTarget: targetLane.cols[targetColumn]!.t - 5,
        gutterX: lane.rect.l + 6,
      };
      const points = routeWire(layout);
      wires.push({
        key: `${need.step}>${step.name}#${index}`,
        d: pathData(points, 6),
        arrow: arrowPath(points.at(-1)!, stacked ? "down" : "right"),
        lit: selected !== null && (need.step === selected || step.name === selected),
        whole: need.scope !== "service",
      });
    }
  }
  const start = canvas.querySelector<HTMLElement>("[data-flow-start]");
  const rail: string[] = [];
  if (start && !stacked) {
    const s = rectOf(start, base);
    for (const lane of lanes) {
      const y = (lane.rect.t + lane.rect.b) / 2;
      rail.push(`M${s.r} ${y}H${lane.rect.l - 6}`, arrowPath({ x: lane.rect.l, y }, "right"));
    }
  }
  // Lit wires last, so they are painted over the grey ones.
  wires.sort((a, b) => Number(a.lit) - Number(b.lit));
  return { wires, rail };
}

function StepNode({
  step,
  selected,
  related,
  onSelect,
}: {
  step: JobStep;
  selected: boolean;
  related: boolean;
  onSelect: (name: string) => void;
}) {
  return (
    <button
      type="button"
      data-flow-node={step.name}
      data-effect={isReadOnlyStep(step) ? "reads" : "changes"}
      aria-pressed={selected}
      aria-label={`${step.name}, ${step.use}${step.when ? ", only when a condition holds" : ""}`}
      className={`flow-node${selected ? " flow-node-sel" : ""}${related ? " flow-node-rel" : ""}${step.when ? " flow-node-when" : ""}`}
      onClick={() => onSelect(step.name)}
    >
      <span className="flow-act mono">
        <i aria-hidden="true" />
        {step.use}
        {step.when && <span className="flow-when">when</span>}
      </span>
      <span className="flow-name">{step.name}</span>
    </button>
  );
}

function StepPanel({
  step,
  lane,
  steps,
  onSelect,
  onClose,
}: {
  step: JobStep;
  lane: Lane | undefined;
  steps: JobStep[];
  onSelect: (name: string) => void;
  onClose: () => void;
}) {
  const { before, after } = neighbours(step.name, steps);
  const chips = (names: string[], none: string) =>
    names.length === 0 ? (
      none
    ) : (
      <>
        {names.map((name) => (
          <button key={name} type="button" className="flow-chip mono" onClick={() => onSelect(name)}>
            {name}
          </button>
        ))}
      </>
    );
  return (
    <aside className="flow-detail" aria-label="Step details">
      <button type="button" className="flow-close" aria-label="Close step details" onClick={onClose}>
        ×
      </button>
      <div className="flow-detail-act mono">{step.use}</div>
      <h3>{step.name}</h3>
      <dl>
        <dt>Group</dt>
        <dd>{lane ? `${lane.label}, ${serviceCount(lane.services)}` : step.group}</dd>
        <dt>Waits for</dt>
        <dd>{chips(before, "Nothing: starts with the run")}</dd>
        <dt>Then</dt>
        <dd>{chips(after, "Nothing: last step of its path")}</dd>
      </dl>
      <div className="flow-facts">
        {stepFacts(step).map((text) => (
          <div key={text} className="job-sub">
            {text}
          </div>
        ))}
      </div>
    </aside>
  );
}

function Legend() {
  return (
    <div className="flow-legend">
      <span>
        <i className="flow-dot flow-dot-filled" aria-hidden="true" />
        Changes or runs something
      </span>
      <span>
        <i className="flow-dot" aria-hidden="true" />
        Only reads or checks
      </span>
      <span>
        <svg viewBox="0 0 30 8" aria-hidden="true">
          <path d="M0 4H30" className="flow-wire" />
        </svg>
        Waits for the same service's step
      </span>
      <span>
        <svg viewBox="0 0 30 8" aria-hidden="true">
          <path d="M0 4H30" className="flow-wire flow-wire-whole" />
        </svg>
        Waits for the whole step, every service
      </span>
      <span>Steps stacked in one column can run at the same time</span>
    </div>
  );
}

/** The job's steps as one lane per group, read left to right, with a details panel for the clicked step. */
function StepsFlow({ steps, lanes }: { steps: JobStep[]; lanes: Lane[] }) {
  const [selected, setSelected] = useState<string | null>(null);
  const [drawing, setDrawing] = useState<Drawing>({ wires: [], rail: [] });
  const canvasRef = useRef<HTMLDivElement>(null);
  const columns = useMemo(() => computeColumns(steps), [steps]);
  const columnCount = Math.max(0, ...columns.values()) + 1;
  const step = steps.find((s) => s.name === selected);
  // A re-read of the job can remove the selected step: forget it, so nothing stays listening for it.
  if (selected !== null && !step) setSelected(null);
  const focusAfter = useRef<string | null>(null);
  const related = useMemo(() => {
    if (!selected) return new Set<string>();
    const { before, after } = neighbours(selected, steps);
    return new Set([...before, ...after]);
  }, [selected, steps]);

  const toggle = (name: string) => setSelected((current) => (current === name ? null : name));
  // Closing with the keyboard or the close button, or picking a step from a chip, leaves focus on a step.
  const close = () => {
    focusAfter.current = selected;
    setSelected(null);
  };
  const pick = (name: string) => {
    focusAfter.current = name;
    setSelected(name);
  };

  useEffect(() => {
    const name = focusAfter.current;
    if (name === null) return;
    focusAfter.current = null;
    canvasRef.current
      ?.querySelectorAll<HTMLElement>("[data-flow-node]")
      .forEach((el) => {
        if (el.dataset.flowNode === name) el.focus();
      });
  });

  useEffect(() => {
    if (!selected) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      // Esc belongs to a dialog that is open, wherever focus is in it.
      const inDialog = (el: EventTarget | null) =>
        el instanceof Element && el.closest('[role="dialog"], [role="alertdialog"], dialog') !== null;
      if (inDialog(document.activeElement) || inDialog(event.target)) return;
      focusAfter.current = selected;
      setSelected(null);
    };
    // Capture phase: decide before a click handler re-renders and detaches the element that was clicked.
    const onClick = (event: MouseEvent) => {
      const target = event.target as Element | null;
      if (!target?.closest("[data-flow-node], .flow-detail")) setSelected(null);
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("click", onClick, true);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("click", onClick, true);
    };
  }, [selected]);

  useLayoutEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const redraw = () => setDrawing(drawFlow(canvas, steps, columns, selected));
    redraw();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(redraw);
    observer.observe(canvas);
    return () => observer.disconnect();
  }, [steps, columns, selected]);

  return (
    <div className={`flow-body${step ? " flow-body-open" : ""}`}>
      <div className="flow-pad">
        <div
          ref={canvasRef}
          className={`flow-canvas${step ? " flow-focus" : ""}`}
          style={{ "--cols": columnCount } as React.CSSProperties}
        >
          <div className="flow-start" data-flow-start>
            Run starts
          </div>
          <div className="flow-lanes">
            {lanes.map((lane) => (
              <section
                key={lane.id}
                className="flow-lane"
                aria-label={lane.label}
                data-flow-lane={lane.id}
              >
                <div className="flow-lane-label">
                  <strong>{lane.label}</strong>
                  <span>{serviceCount(lane.services)}</span>
                </div>
                <div className="flow-cols" data-flow-cols>
                  {Array.from({ length: columnCount }, (_, column) => (
                    <div key={column} className="flow-col" data-flow-col={column}>
                      {lane.steps
                        .filter((s) => columns.get(s.name) === column)
                        .map((s) => (
                          <StepNode
                            key={s.name}
                            step={s}
                            selected={s.name === selected}
                            related={related.has(s.name)}
                            onSelect={toggle}
                          />
                        ))}
                    </div>
                  ))}
                </div>
              </section>
            ))}
          </div>
          <svg className="flow-wires" aria-hidden="true">
            {drawing.rail.map((d, index) => (
              <path key={index} className={d.endsWith("Z") ? "flow-arrow" : "flow-wire"} d={d} />
            ))}
            {drawing.wires.map((wire) => (
              <g key={wire.key} className={wire.lit ? "flow-lit" : undefined}>
                <path
                  className={`flow-wire${wire.whole ? " flow-wire-whole" : ""}${wire.lit ? " flow-wire-on" : ""}`}
                  d={wire.d}
                />
                <path className={`flow-arrow${wire.lit ? " flow-arrow-on" : ""}`} d={wire.arrow} />
              </g>
            ))}
          </svg>
        </div>
      </div>
      {step && (
        <StepPanel
          step={step}
          lane={lanes.find((lane) => lane.id === step.group)}
          steps={steps}
          onSelect={pick}
          onClose={close}
        />
      )}
    </div>
  );
}

/** The Steps card of the Definition tab: the flow diagram, or the plain list. */
export function StepsCard({ steps, groups }: { steps: JobStep[]; groups: JobGroup[] }) {
  const [view, setView] = useState("flow");
  const groupLabel = (id: string) => groups.find((group) => group.id === id)?.label ?? id;
  const lanes = useMemo(() => lanesOf(steps, groups), [steps, groups]);
  const changing = steps.filter((step) => !isReadOnlyStep(step)).length;
  return (
    <Card flush className="flow-card">
      <div className="flow-head">
        <h2>Steps</h2>
        <span className="job-sub">
          {steps.length} {steps.length === 1 ? "step" : "steps"} in {lanes.length}{" "}
          {lanes.length === 1 ? "group" : "groups"}, {changing} change or run something
        </span>
        <Segmented
          label="View"
          className="flow-view"
          value={view}
          onChange={setView}
          options={[
            { value: "flow", label: "Flow" },
            { value: "list", label: "List" },
          ]}
        />
      </div>
      {steps.length === 0 && <p className="job-sub flow-empty">This job has no steps.</p>}
      {steps.length > 0 && view === "flow" && (
        <>
          <StepsFlow steps={steps} lanes={lanes} />
          <Legend />
        </>
      )}
      {steps.length > 0 && view === "list" && (
        <div className="flow-list">
          <StepList steps={steps} groupLabel={groupLabel} />
        </div>
      )}
    </Card>
  );
}
