import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { runIds } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { mockState } from "../../test/server";
import { RunFacts } from "./RunFacts";

describe("the facts of a run with inputs", () => {
  it("list each answer under its title", async () => {
    const run = {
      ...mockState().runs.find((candidate) => candidate.id === runIds.planned)!,
      inputs: [
        {
          name: "workers",
          title: "Number of workers",
          type: "integer" as const,
          value: "8",
        },
        {
          name: "clear_cdn",
          title: "Also clear the CDN",
          type: "boolean" as const,
          value: "true",
        },
      ],
    };
    renderApp(<RunFacts run={run} />);
    expect(await screen.findByText("Number of workers")).toBeInTheDocument();
    expect(screen.getByText("8")).toBeInTheDocument();
    expect(screen.getByText("Also clear the CDN")).toBeInTheDocument();
    expect(screen.getByText("true")).toBeInTheDocument();
  });
});

describe("the facts of a run started from the assistant", () => {
  it('reads "via assistant" under who started it', async () => {
    const run = {
      ...mockState().runs.find((candidate) => candidate.id === runIds.planned)!,
      via: "assistant",
    };
    renderApp(<RunFacts run={run} />);
    expect(await screen.findByText("via assistant")).toBeInTheDocument();
  });
});
