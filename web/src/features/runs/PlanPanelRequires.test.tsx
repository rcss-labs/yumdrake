import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { runIds } from "../../test/fixtures";
import { mockState } from "../../test/server";
import { renderApp } from "../../test/render";
import { PlanPanel } from "./PlanPanel";

describe("PlanPanel required runs", () => {
  it("lists the runs that satisfied the plan's requires block", async () => {
    const run = mockState().runs.find((candidate) => candidate.id === runIds.planned)!;
    mockState().plans[run.id]!.requires_met = [
      { entry: 0, job: "deploy-backend", run_id: 105, environment: "hetzner-02", service: "api", version: "1.4.2", finished_at: "2026-12-06T10:00:00Z" },
    ];
    renderApp(<PlanPanel run={run} />);
    expect(await screen.findByRole("heading", { name: "Required runs" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "#105" })).toHaveAttribute("href", "/runs/105");
  });
});
