import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { runIds } from "../../test/fixtures";
import { renderRun, storedRun } from "./runTestUtils";

describe("the run page required runs", () => {
  it("lists the runs that satisfied the run's requires block", async () => {
    Object.assign(storedRun(runIds.partiallySucceeded), {
      requires_met: [
        { entry: 0, job: "deploy-backend", run_id: 105, environment: "hetzner-02", service: "api", version: "1.4.2", finished_at: "2026-12-06T10:00:00Z" },
      ],
    });
    renderRun(runIds.partiallySucceeded);
    expect(await screen.findByRole("heading", { name: "Required runs" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "#105" })).toHaveAttribute("href", "/runs/105");
  });
});
