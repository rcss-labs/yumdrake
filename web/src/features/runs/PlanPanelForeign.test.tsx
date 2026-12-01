import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { runIds } from "../../test/fixtures";
import { mockState } from "../../test/server";
import { renderApp } from "../../test/render";
import { PlanPanel } from "./PlanPanel";

describe("PlanPanel for a run that changes another AWS account", () => {
  it("names the account, the environments it follows and why approval is needed", async () => {
    const run = {
      ...mockState().runs.find((candidate) => candidate.id === runIds.planned)!,
      foreign_changes: [
        {
          account: "222222222222",
          steps: ["wipe"],
          environments: [
            { name: "prod-1", label: "prod" },
            { name: "prod-2", label: "prod" },
          ],
          approval_environments: ["prod-1", "prod-2"],
          approval_reason:
            "needs approval because it changes account 222222222222 (prod-1, prod-2)",
        },
      ],
    };
    renderApp(<PlanPanel run={run} />);
    const note = await screen.findByText(/This run also changes AWS account 222222222222/);
    expect(note).toHaveTextContent("(wipe)");
    expect(note).toHaveTextContent("environments: prod-1, prod-2");
    expect(note).toHaveTextContent(
      "It needs approval because it changes account 222222222222 (prod-1, prod-2).",
    );
  });
});
