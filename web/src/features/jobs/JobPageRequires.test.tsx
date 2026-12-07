import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Route, Routes } from "react-router-dom";
import { jobManagerMe, mockState } from "../../test/server";
import { renderApp } from "../../test/render";
import { JobPage } from "./JobPage";

function renderJob(route: string) {
  return renderApp(
    <Routes>
      <Route path="/jobs" element={<p>Jobs list</p>} />
      <Route path="/jobs/:id" element={<JobPage />} />
    </Routes>,
    { route, me: jobManagerMe },
  );
}

describe("the job page requires rule", () => {
  it("shows each requires entry in words under the labels", async () => {
    mockState().jobs[0]!.definition!.requires = [
      {
        job: "deploy-backend",
        environment: "staging",
        when_labels: ["prod"],
        same_version: true,
        within: 7 * 24 * 3600 * 1e9,
        within_text: "7d",
      },
    ];
    renderJob("/jobs/deploy-backend");
    expect(
      await screen.findByText(
        "In prod: needs deploy-backend succeeded in staging with the same version, within 7d.",
      ),
    ).toBeInTheDocument();
  });

  it("shows no requires sentence for a job without requires", async () => {
    renderJob("/jobs/deploy-backend");
    expect(
      await screen.findByRole("heading", { level: 1, name: "Backend and microservices" }),
    ).toBeInTheDocument();
    expect(screen.queryByText(/^In .*: needs /)).not.toBeInTheDocument();
  });
});
