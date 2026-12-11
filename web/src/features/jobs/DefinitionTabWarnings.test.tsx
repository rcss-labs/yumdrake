import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { http, HttpResponse } from "msw";
import { Route, Routes } from "react-router-dom";
import { adminMe, jobManagerMe, mockState, server } from "../../test/server";
import { renderApp } from "../../test/render";
import { AssistantContext, type AssistantApi } from "../assistant/context";
import { S } from "../assistant/strings";
import { JobPage } from "./JobPage";

function assistantApi(overrides: Partial<AssistantApi> = {}): AssistantApi {
  return {
    status: undefined,
    visible: true,
    open: vi.fn(),
    setPage: vi.fn(),
    focus: null,
    setFocus: vi.fn(),
    ...overrides,
  };
}

function renderDefinitionWithAssistant(assistant: AssistantApi) {
  return renderApp(
    <AssistantContext.Provider value={assistant}>
      <Routes>
        <Route path="/jobs/:id" element={<JobPage />} />
      </Routes>
    </AssistantContext.Provider>,
    { route: "/jobs/deploy-backend?tab=definition", me: adminMe },
  );
}

describe("the sync error on the definition tab", () => {
  it("Explain sync error appears only on a job with a sync error", async () => {
    server.use(
      http.get("/api/v1/jobs/deploy-backend", () =>
        HttpResponse.json({ ...mockState().jobs[0]!, sync_error: "GitHub refused the read" }),
      ),
    );
    const { unmount } = renderDefinitionWithAssistant(assistantApi());
    expect(await screen.findByRole("button", { name: S.explainSync })).toBeInTheDocument();
    unmount();

    server.resetHandlers();
    renderDefinitionWithAssistant(assistantApi());
    expect(await screen.findByRole("button", { name: "Run this job" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: S.explainSync })).not.toBeInTheDocument();
  });

  it("Explain sync error opens explain_sync for this job", async () => {
    server.use(
      http.get("/api/v1/jobs/deploy-backend", () =>
        HttpResponse.json({ ...mockState().jobs[0]!, sync_error: "GitHub refused the read" }),
      ),
    );
    const assistant = assistantApi();
    renderDefinitionWithAssistant(assistant);
    await userEvent.click(await screen.findByRole("button", { name: S.explainSync }));
    expect(assistant.open).toHaveBeenCalledWith({
      task: "explain_sync",
      context: { page: "job", job_id: 1 },
    });
  });
});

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
