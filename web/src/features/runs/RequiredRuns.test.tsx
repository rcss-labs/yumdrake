import type { ReactElement } from "react";
import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { MemoryRouter } from "react-router-dom";
import type { RequiresMet } from "../../api/types";
import { RequiredRuns } from "./RequiredRuns";

function met(overrides: Partial<RequiresMet>): RequiresMet {
  return {
    entry: 0,
    job: "deploy-backend",
    run_id: 105,
    environment: "hetzner-02",
    finished_at: "2026-12-06T10:00:00Z",
    ...overrides,
  };
}

function renderWithRouter(ui: ReactElement) {
  return render(<MemoryRouter>{ui}</MemoryRouter>);
}

describe("RequiredRuns", () => {
  it("renders nothing when there are no requires entries", () => {
    const { container: empty } = renderWithRouter(<RequiredRuns met={[]} />);
    expect(empty).toBeEmptyDOMElement();
    const { container: missing } = renderWithRouter(<RequiredRuns met={undefined} />);
    expect(missing).toBeEmptyDOMElement();
  });

  it("puts both services of one run on one line", () => {
    renderWithRouter(
      <RequiredRuns
        met={[
          met({ entry: 0, service: "api", version: "1.4.2" }),
          met({ entry: 1, service: "worker", version: "1.4.2" }),
        ]}
      />,
    );
    const lines = screen.getAllByRole("listitem");
    expect(lines).toHaveLength(1);
    expect(lines[0]).toHaveTextContent(
      "#105 of deploy-backend in hetzner-02 (api 1.4.2, worker 1.4.2)",
    );
  });

  it("gives each run its own line and a link to that run's page", () => {
    renderWithRouter(
      <RequiredRuns
        met={[
          met({ entry: 0, run_id: 105 }),
          met({ entry: 1, run_id: 106, job: "migrate", environment: "prod" }),
        ]}
      />,
    );
    const lines = screen.getAllByRole("listitem");
    expect(lines).toHaveLength(2);
    expect(within(lines[0]!).getByRole("link", { name: "#105" })).toHaveAttribute(
      "href",
      "/runs/105",
    );
    expect(within(lines[1]!).getByRole("link", { name: "#106" })).toHaveAttribute(
      "href",
      "/runs/106",
    );
  });

  it("leaves out the parentheses when the entry has no service", () => {
    renderWithRouter(
      <RequiredRuns met={[met({ run_id: 107, job: "migrate", environment: "prod" })]} />,
    );
    const line = screen.getByRole("listitem");
    expect(line).toHaveTextContent("#107 of migrate in prod");
    expect(line.textContent).not.toContain("(");
  });
});
