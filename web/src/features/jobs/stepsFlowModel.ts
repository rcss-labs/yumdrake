export interface Point {
  x: number;
  y: number;
}

/** Distances in pixels from one origin: left, right, top, bottom. */
export interface Rect {
  l: number;
  r: number;
  t: number;
  b: number;
}

/** What a wire needs to know about the diagram, measured from the rendered boxes. */
export interface WireLayout {
  mode: "row" | "stacked";
  source: Rect;
  target: Rect;
  sourceColumn: number;
  targetColumn: number;
  sameLane: boolean;
  /** Which wire this is among those leaving the same lane: spreads them so they do not run on top of each other. */
  slot: number;
  /** Row layout: the empty space between column c and column c+1, the same in every lane. */
  gaps: { l: number; r: number }[];
  /** Row layout: the empty band at the bottom of the source's lane, below every step. */
  channel: Rect;
  /** Stacked layout: a height in the space under the source's row, and one above the target's row. */
  belowSource: number;
  aboveTarget: number;
  /** Stacked layout: the x of a vertical track in the lane's left padding. */
  gutterX: number;
}

const read = new Set(["verify", "log-check", "git-checkout"]);

/** Steps that only read or check; every other action, run-code included, may change something. */
export function isReadOnlyStep(step: { use: string; do?: string }): boolean {
  return read.has(step.use) || (step.use === "s3-action" && step.do === "get");
}

/**
 * The column of every step: 0 when it waits for nothing, otherwise one more than the deepest step it waits for.
 * A wait for an unknown step, and a wait that closes a cycle, is ignored, so the walk always ends.
 */
export function computeColumns(
  steps: { name: string; needs?: { step: string }[] }[],
): Map<string, number> {
  const byName = new Map(steps.map((step) => [step.name, step]));
  const columns = new Map<string, number>();
  const walking = new Set<string>();
  const columnOf = (name: string): number => {
    const known = columns.get(name);
    if (known !== undefined) return known;
    walking.add(name);
    let column = 0;
    for (const need of byName.get(name)?.needs ?? []) {
      if (!byName.has(need.step) || walking.has(need.step)) continue;
      column = Math.max(column, columnOf(need.step) + 1);
    }
    walking.delete(name);
    columns.set(name, column);
    return column;
  };
  for (const step of steps) columnOf(step.name);
  return columns;
}

const centre = (a: number, b: number) => (a + b) / 2;
const middle = (rect: Rect) => centre(rect.t, rect.b);
const across = (rect: Rect) => centre(rect.l, rect.r);

// Wires that share a lane are spread over a few tracks, kept well inside the 44px gap and the lane's channel.
const gapOffsets = [-9, -5, 5, 9];
const CHANNEL_MARGIN = 4;
const CHANNEL_STEP = 4;
const GUTTER_STEP = 5;

/**
 * The corners of one wire, from the source's edge to the target's edge. Every run is horizontal or vertical.
 * Row layout: vertical runs only in the gaps between columns, horizontal runs only at a box's middle height
 * (inside the gap next to it) or in the lane's empty bottom channel, so a wire never crosses a box or a title.
 * Stacked layout: the same, turned down: through the space between rows, or through the lane's left padding.
 */
export function routeWire(layout: WireLayout): Point[] {
  const { source: a, target: b } = layout;
  if (layout.mode === "stacked") {
    const x1 = across(a);
    const x2 = across(b);
    if (layout.sameLane && layout.targetColumn === layout.sourceColumn + 1) {
      const turn = centre(a.b, b.t);
      return [
        { x: x1, y: a.b },
        { x: x1, y: turn },
        { x: x2, y: turn },
        { x: x2, y: b.t },
      ];
    }
    const gutter = layout.gutterX + (layout.slot % 3) * GUTTER_STEP;
    return [
      { x: x1, y: a.b },
      { x: x1, y: layout.belowSource },
      { x: gutter, y: layout.belowSource },
      { x: gutter, y: layout.aboveTarget },
      { x: x2, y: layout.aboveTarget },
      { x: x2, y: b.t },
    ];
  }

  const ay = middle(a);
  const by = middle(b);
  const leaving = layout.gaps[layout.sourceColumn]!;
  if (layout.targetColumn === layout.sourceColumn + 1) {
    // Within a lane the turn is in the middle of the gap; a wire to another lane is moved aside so it does
    // not run on top of the wires between the steps of the lane it passes.
    const turn =
      centre(leaving.l, leaving.r) +
      (layout.sameLane ? 0 : gapOffsets[layout.slot % gapOffsets.length]!);
    return [
      { x: a.r, y: ay },
      { x: turn, y: ay },
      { x: turn, y: by },
      { x: b.l, y: by },
    ];
  }
  const arriving = layout.gaps[layout.targetColumn - 1]!;
  const offset = gapOffsets[layout.slot % gapOffsets.length]!;
  const out = centre(leaving.l, leaving.r) + offset;
  const into = centre(arriving.l, arriving.r) + offset;
  const track = Math.min(
    layout.channel.b,
    layout.channel.t + CHANNEL_MARGIN + (layout.slot % 4) * CHANNEL_STEP,
  );
  return [
    { x: a.r, y: ay },
    { x: out, y: ay },
    { x: out, y: track },
    { x: into, y: track },
    { x: into, y: by },
    { x: b.l, y: by },
  ];
}

/** SVG path data through the points, the last run cut short by `trim` pixels to leave room for an arrowhead. */
export function pathData(points: Point[], trim = 0): string {
  const out = points.map((p) => ({ ...p }));
  const last = out.at(-1);
  const before = out.at(-2);
  if (last && before && trim > 0) {
    const length = Math.abs(last.x - before.x) + Math.abs(last.y - before.y);
    const cut = Math.min(trim, length / 2);
    last.x -= Math.sign(last.x - before.x) * cut;
    last.y -= Math.sign(last.y - before.y) * cut;
  }
  return out.map((p, i) => `${i === 0 ? "M" : "L"}${round(p.x)} ${round(p.y)}`).join("");
}

const round = (value: number) => Math.round(value * 10) / 10;

/** An arrowhead whose tip is at `tip`, pointing right or down. */
export function arrowPath(tip: Point, direction: "right" | "down"): string {
  const { x, y } = tip;
  return direction === "right"
    ? `M${x - 7} ${y - 4.5}L${x} ${y}L${x - 7} ${y + 4.5}Z`
    : `M${x - 4.5} ${y - 7}L${x} ${y}L${x + 4.5} ${y - 7}Z`;
}

/** The steps a step waits for and the steps that wait for it. */
export function neighbours(
  name: string,
  steps: { name: string; needs?: { step: string }[] }[],
): { before: string[]; after: string[] } {
  const known = new Set(steps.map((step) => step.name));
  const own = steps.find((step) => step.name === name);
  return {
    before: [...new Set((own?.needs ?? []).map((need) => need.step))].filter((step) =>
      known.has(step),
    ),
    after: steps
      .filter((step) => step.needs?.some((need) => need.step === name))
      .map((step) => step.name),
  };
}
