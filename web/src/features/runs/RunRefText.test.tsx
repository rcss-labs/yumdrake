import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { RunRefText } from "./RunRefText";

describe("RunRefText", () => {
  it("links a run number in the text to that run's page", () => {
    render(
      <MemoryRouter>
        <RunRefText text="waiting for run #812 to finish" />
      </MemoryRouter>,
    );
    expect(screen.getByRole("link", { name: "run #812" })).toHaveAttribute("href", "/runs/812");
  });
});
