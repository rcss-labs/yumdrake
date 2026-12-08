import { describe, expect, it } from "vitest";
import {
  computeColumns,
  isReadOnlyStep,
  routeWire,
  type Point,
  type Rect,
  type WireLayout,
} from "./stepsFlowModel";

const step = (name: string, ...needs: string[]) => ({
  name,
  needs: needs.map((need) => ({ step: need })),
});

describe("computeColumns", () => {
  it.each([
    ["puts a step that waits for nothing in column 0", [step("a")], { a: 0 }],
    [
      "puts each step of a chain one column after the one it waits for",
      [step("a"), step("b", "a"), step("c", "b")],
      { a: 0, b: 1, c: 2 },
    ],
    [
      "puts a join one column after the deepest step it waits for",
      [step("a"), step("b", "a"), step("c"), step("join", "c", "b")],
      { join: 2 },
    ],
    [
      "puts every step of a fan-out in the same column",
      [step("a"), step("x", "a"), step("y", "a"), step("z", "a")],
      { x: 1, y: 1, z: 1 },
    ],
  ] as [string, ReturnType<typeof step>[], Record<string, number>][])("%s", (_name, steps, expected) => {
    const columns = computeColumns(steps);
    for (const [name, column] of Object.entries(expected)) expect(columns.get(name)).toBe(column);
    if (steps.length === 1) expect([...columns]).toEqual([["a", 0]]);
  });

  it("does not depend on the order the steps are listed in", () => {
    const columns = computeColumns([step("c", "b"), step("b", "a"), step("a")]);
    expect(columns.get("c")).toBe(2);
  });

  it("ignores a wait for a step that does not exist", () => {
    expect(computeColumns([step("a", "ghost")]).get("a")).toBe(0);
  });

  it("terminates on a cycle and still places every step", () => {
    const columns = computeColumns([step("a", "b"), step("b", "a"), step("c", "c")]);
    expect([...columns.keys()].sort()).toEqual(["a", "b", "c"]);
    for (const column of columns.values()) expect(Number.isFinite(column)).toBe(true);
  });
});

describe("isReadOnlyStep", () => {
  it("is true for actions that only read or check", () => {
    expect(isReadOnlyStep({ use: "verify" })).toBe(true);
    expect(isReadOnlyStep({ use: "log-check" })).toBe(true);
    expect(isReadOnlyStep({ use: "git-checkout" })).toBe(true);
    expect(isReadOnlyStep({ use: "s3-action", do: "get" })).toBe(true);
  });

  it("is false for everything else, run-code included", () => {
    expect(isReadOnlyStep({ use: "s3-action", do: "put" })).toBe(false);
    expect(isReadOnlyStep({ use: "s3-action" })).toBe(false);
    expect(isReadOnlyStep({ use: "run-code" })).toBe(false);
    expect(isReadOnlyStep({ use: "ecs-deploy" })).toBe(false);
  });
});

// Three columns 100 wide with 40 wide gaps; two lanes, each 100 high, 24 of that an empty channel at the bottom.
const rect = (l: number, t: number, w = 100, h = 40): Rect => ({ l, r: l + w, t, b: t + h });
const gaps = [
  { l: 100, r: 140 },
  { l: 240, r: 280 },
];
const channelOf = (lane: number): Rect => ({ l: 0, r: 380, t: lane * 120 + 60, b: lane * 120 + 84 });
const mid = (r: Rect) => (r.t + r.b) / 2;
const inside = (value: number, low: number, high: number) => value >= low && value <= high;

/** Every segment of the path is horizontal or vertical. */
function segments(points: Point[]) {
  const out: [Point, Point][] = [];
  for (let i = 1; i < points.length; i++) out.push([points[i - 1]!, points[i]!]);
  return out;
}

function baseLayout(overrides: Partial<WireLayout>): WireLayout {
  return {
    mode: "row",
    source: rect(0, 10),
    target: rect(140, 10),
    sourceColumn: 0,
    targetColumn: 1,
    sameLane: true,
    slot: 0,
    gaps,
    channel: channelOf(0),
    belowSource: 0,
    aboveTarget: 0,
    gutterX: 0,
    ...overrides,
  };
}

describe("routeWire in the row layout", () => {
  it("joins adjacent columns of a lane out of the middle of the right edge into the middle of the left edge, turning in the middle of the gap", () => {
    const source = rect(0, 10);
    const target = rect(140, 30);
    const points = routeWire(baseLayout({ source, target }));
    expect(points[0]).toEqual({ x: source.r, y: mid(source) });
    expect(points.at(-1)).toEqual({ x: target.l, y: mid(target) });
    for (const point of points.slice(1, -1)) expect(point.x).toBe(120);
    for (const [a, b] of segments(points)) expect(a.x === b.x || a.y === b.y).toBe(true);
  });

  it("moves a wire to another lane's next column aside from the middle of the gap, but keeps it in the gap", () => {
    const source = rect(0, 10);
    const target = rect(140, 130);
    const points = routeWire(
      baseLayout({ source, target, sameLane: false, slot: 0 }),
    );
    expect(points[0]).toEqual({ x: source.r, y: mid(source) });
    expect(points.at(-1)).toEqual({ x: target.l, y: mid(target) });
    const turn = points[1]!.x;
    expect(turn).not.toBe(120);
    expect(inside(turn, gaps[0]!.l, gaps[0]!.r)).toBe(true);
    for (const [a, b] of segments(points)) expect(a.x === b.x || a.y === b.y).toBe(true);
  });

  it("sends a wire that skips a column down into the lane's channel, along it, and up the gap left of the target", () => {
    const source = rect(0, 10);
    const target = rect(280, 20);
    const points = routeWire(
      baseLayout({ source, target, targetColumn: 2, slot: 1 }),
    );
    expect(points[0]).toEqual({ x: source.r, y: mid(source) });
    expect(points.at(-1)).toEqual({ x: target.l, y: mid(target) });
    const channel = channelOf(0);
    for (const [a, b] of segments(points)) {
      expect(a.x === b.x || a.y === b.y).toBe(true);
      if (a.y === b.y && a.x !== b.x) {
        // A horizontal run is either the exit and entry at a box's middle height, or inside the channel.
        const atMiddle = a.y === mid(source) || a.y === mid(target);
        expect(atMiddle || inside(a.y, channel.t, channel.b)).toBe(true);
        if (a.y === mid(source)) expect(inside(Math.min(a.x, b.x), source.r, gaps[0]!.r)).toBe(true);
        if (a.y === mid(target)) expect(inside(Math.max(a.x, b.x), gaps[1]!.l, target.l)).toBe(true);
      } else {
        // A vertical run is inside a column gap.
        expect(gaps.some((g) => inside(a.x, g.l, g.r))).toBe(true);
      }
    }
    // It leaves through the gap right of the source and arrives through the gap left of the target.
    expect(inside(points[1]!.x, gaps[0]!.l, gaps[0]!.r)).toBe(true);
    expect(inside(points.at(-2)!.x, gaps[1]!.l, gaps[1]!.r)).toBe(true);
  });

  it("routes a wait for a step of another lane through the source lane's channel and a gap, never over a box", () => {
    const source = rect(0, 10);
    const target = rect(280, 130); // column 2, in the lane below
    const points = routeWire(
      baseLayout({ source, target, sameLane: false, targetColumn: 2, gaps, slot: 2 }),
    );
    expect(points[0]).toEqual({ x: source.r, y: mid(source) });
    expect(points.at(-1)).toEqual({ x: target.l, y: mid(target) });
    const channel = channelOf(0);
    for (const [a, b] of segments(points)) {
      expect(a.x === b.x || a.y === b.y).toBe(true);
      if (a.x === b.x) {
        expect(gaps.some((g) => inside(a.x, g.l, g.r))).toBe(true);
      } else if (a.y === mid(source)) {
        expect(inside(Math.min(a.x, b.x), source.r, gaps[0]!.r)).toBe(true);
        expect(inside(Math.max(a.x, b.x), source.r, gaps[0]!.r)).toBe(true);
      } else if (a.y === mid(target)) {
        // The entry run stays between the gap left of the target and the target's own left edge.
        expect(inside(Math.min(a.x, b.x), gaps[1]!.l, target.l)).toBe(true);
        expect(inside(Math.max(a.x, b.x), gaps[1]!.l, target.l)).toBe(true);
      } else {
        expect(inside(a.y, channel.t, channel.b)).toBe(true);
      }
    }
  });

  it("spreads wires of one lane over different channel heights and gap positions, all inside the channel and the gap", () => {
    const heights = new Set<number>();
    for (let slot = 0; slot < 8; slot++) {
      const points = routeWire(
        baseLayout({ target: rect(280, 10), targetColumn: 2, slot }),
      );
      const run = segments(points).find(([a, b]) => a.y === b.y && a.y > 50)!;
      heights.add(run[0].y);
      expect(inside(run[0].y, channelOf(0).t, channelOf(0).b)).toBe(true);
      expect(inside(points[1]!.x, gaps[0]!.l, gaps[0]!.r)).toBe(true);
    }
    expect(heights.size).toBeGreaterThan(1);
  });
});

describe("routeWire in the stacked layout", () => {
  const source = rect(30, 10, 200, 40);
  const stacked = (overrides: Partial<WireLayout>) =>
    baseLayout({
      mode: "stacked",
      source,
      belowSource: 58,
      aboveTarget: 95,
      gutterX: 8,
      ...overrides,
    });

  it("goes straight down the gap between two rows of a lane", () => {
    const target = rect(30, 100, 200, 40);
    const points = routeWire(stacked({ target }));
    expect(points[0]).toEqual({ x: 130, y: source.b });
    expect(points.at(-1)).toEqual({ x: 130, y: target.t });
    for (const point of points.slice(1, -1)) expect(point.y).toBe((source.b + target.t) / 2);
  });

  it("uses the lane's left gutter for a wire that skips a row or leaves the lane, entering the target from above", () => {
    const target = rect(30, 300, 200, 40);
    const points = routeWire(stacked({ target, targetColumn: 2, sameLane: false, aboveTarget: 295 }));
    expect(points[0]).toEqual({ x: 130, y: source.b });
    expect(points.at(-1)).toEqual({ x: 130, y: target.t });
    expect(points.some((p) => p.x === 8)).toBe(true);
    for (const [a, b] of segments(points)) {
      expect(a.x === b.x || a.y === b.y).toBe(true);
      // A vertical run is in the gutter or touches only the short stub at a box's edge.
      if (a.x === b.x && a.x !== 130) expect(a.x).toBe(8);
    }
  });
});
