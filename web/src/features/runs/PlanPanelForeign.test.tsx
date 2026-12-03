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

describe("PlanPanel for a run that skips steps", () => {
  const planned = () =>
    mockState().runs.find((candidate) => candidate.id === runIds.planned)!;

  it("says which steps are skipped, for which services and why", async () => {
    const run = {
      ...planned(),
      skipped_steps: [
        {
          step: "invalidate-cdn",
          services: ["web", "docs"],
          reason: '{label} == "prod", and {label} is "dev"',
        },
      ],
    };
    renderApp(<PlanPanel run={run} />);
    expect(
      await screen.findByText(
        'invalidate-cdn is skipped for web, docs: when {label} == "prod", and {label} is "dev"',
      ),
    ).toBeInTheDocument();
  });

  it("says which steps are skipped also while the run has no plan", async () => {
    const run = {
      ...planned(),
      id: 9999,
      skipped_steps: [
        { step: "invalidate-cdn", services: ["web"], reason: '{label} == "prod", and {label} is "dev"' },
      ],
    };
    renderApp(<PlanPanel run={run} />);
    expect(
      await screen.findByText(
        'invalidate-cdn is skipped for web: when {label} == "prod", and {label} is "dev"',
      ),
    ).toBeInTheDocument();
  });

  it("shows nothing about skipped steps when there are none", async () => {
    renderApp(<PlanPanel run={{ ...planned(), skipped_steps: [] }} />);
    await screen.findByText("Plan");
    expect(screen.queryByText(/is skipped for/)).not.toBeInTheDocument();
  });
});
