import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Check } from "../../api/types";
import { runIds } from "../../test/fixtures";
import { mockState } from "../../test/server";
import { renderApp } from "../../test/render";
import { PlanPanel } from "./PlanPanel";

const rotationWarning: Check = {
  name: "secrets rotated rotate-db",
  service: "billing",
  status: "warning",
  detail:
    'secret "db_password" was due for rotation on 2026-12-01. Rotate it in AWS Secrets Manager and mark it rotated in Secrets; the run is not blocked',
};

async function renderPlanWithChecks(checks: Check[]) {
  const run = mockState().runs.find((candidate) => candidate.id === runIds.planned)!;
  mockState().plans[run.id]!.checks = checks;
  renderApp(<PlanPanel run={run} />);
  await screen.findByRole("table", { name: /plan/i });
}

describe("PlanPanel secret rotation warnings", () => {
  it("shows a secret rotation warning and still says nothing failed", async () => {
    await renderPlanWithChecks([
      { name: "image-exists", service: "backend-api", status: "passed", detail: "The image for backend-api is in ECR" },
      rotationWarning,
    ]);
    const note = screen.getByText("Warnings that do not stop the run:").closest(".plan-warnings");
    expect(note).not.toBeNull();
    expect(note).toHaveTextContent("secrets rotated rotate-db");
    expect(note).toHaveTextContent("billing");
    expect(note).toHaveTextContent(rotationWarning.detail);
    expect(screen.queryByText("This run cannot start")).not.toBeInTheDocument();
  });

  it("shows no warning note without warning checks", async () => {
    await renderPlanWithChecks([
      { name: "image-exists", service: "backend-api", status: "passed", detail: "The image for backend-api is in ECR" },
    ]);
    expect(screen.queryByText(/Warnings that do not stop the run/)).not.toBeInTheDocument();
  });

  it("does not list a warning among the unverified checks", async () => {
    await renderPlanWithChecks([
      rotationWarning,
      { name: "config-source-version", service: "billing", status: "not_verified", detail: "The bucket has no versioning" },
    ]);
    const unverified = screen.getByText(/could not be verified/i);
    expect(unverified).toHaveTextContent("config-source-version");
    expect(unverified).not.toHaveTextContent("secrets rotated rotate-db");
  });
});
