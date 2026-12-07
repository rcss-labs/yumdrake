import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { runIds } from "../../test/fixtures";
import { moveStoredRun, renderRun } from "./runTestUtils";

describe("the run page end reason", () => {
  it("links a run number in the end reason to that run", async () => {
    moveStoredRun(runIds.partiallySucceeded, "cancelled", { end_reason: "superseded by run #812" });
    renderRun(runIds.partiallySucceeded);
    const lead = await screen.findByTestId("run-lead");
    expect(lead).toHaveTextContent("Superseded by run #812");
    expect(screen.getByRole("link", { name: "run #812" })).toHaveAttribute("href", "/runs/812");
  });
});
