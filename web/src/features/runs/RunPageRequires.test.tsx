import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { runIds } from "../../test/fixtures";
import { mockState } from "../../test/server";
import { renderRun, storedRun } from "./runTestUtils";

describe("the run page required runs", () => {
  it("lists the runs that satisfied the run's requires block once, in the plan", async () => {
    const requiresMet = [
      { entry: 0, job: "deploy-backend", run_id: 105, environment: "hetzner-02", service: "api", version: "1.4.2", finished_at: "2026-12-06T10:00:00Z" },
    ];
    Object.assign(storedRun(runIds.partiallySucceeded), { requires_met: requiresMet });
    mockState().plans[runIds.partiallySucceeded]!.requires_met = requiresMet;
    renderRun(runIds.partiallySucceeded);
    await screen.findByRole("table", { name: /plan/i });
    expect(screen.getAllByRole("heading", { name: "Required runs" })).toHaveLength(1);
    expect(screen.getByRole("link", { name: "#105" })).toHaveAttribute("href", "/runs/105");
  });
});
