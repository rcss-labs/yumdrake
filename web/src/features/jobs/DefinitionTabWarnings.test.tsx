import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { http, HttpResponse } from "msw";
import { Route, Routes } from "react-router-dom";
import { jobManagerMe, mockState, server } from "../../test/server";
import { renderApp } from "../../test/render";
import { JobPage } from "./JobPage";

describe("the definition tab with warnings and problems together", () => {
  it("says the file has problems when one of them is an error, even with a warning too", async () => {
    const mixed = {
      ...mockState().jobs[0]!,
      problems: [
        {
          file: "deploy/yumdrake.yaml",
          line: 9,
          message: "trigger x will be refused until y has run in staging (requires)",
          warning: true,
        },
        {
          file: "deploy/yumdrake.yaml",
          line: 12,
          message: "service api has no config for staging",
          warning: false,
        },
      ],
      problems_commit: "4444444444444444444444444444444444444444",
    };
    server.use(
      http.get("/api/v1/jobs/deploy-backend", () => HttpResponse.json(mixed)),
    );
    renderApp(
      <Routes>
        <Route path="/jobs" element={<p>Jobs list</p>} />
        <Route path="/jobs/:id" element={<JobPage />} />
      </Routes>,
      { route: "/jobs/deploy-backend?tab=definition", me: jobManagerMe },
    );
    const panel = await screen.findByText(/has these problems/);
    expect(panel.closest(".job-problems")).toHaveTextContent("has these problems");
    expect(within(panel.closest(".job-problems") as HTMLElement).getByText(/no config for staging/)).toBeInTheDocument();
    expect(screen.queryByText(/runs as it is; the file has these warnings/)).not.toBeInTheDocument();
  });
});
