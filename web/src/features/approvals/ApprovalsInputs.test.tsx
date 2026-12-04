import { screen, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import { App } from "../../App";
import { renderApp } from "../../test/render";
import { adminMe, server } from "../../test/server";

describe("the approvals page for a run with inputs", () => {
  it("lists the answers the run was planned with", async () => {
    server.use(
      http.get("/api/v1/approvals", () =>
        HttpResponse.json({
          approvals: [
            {
              run_id: 103,
              job_id: "deploy-backend",
              environment: "prod-01",
              requested_by_name: "Yael Barak",
              requested_at: "2026-11-27T10:00:00Z",
              expires_at: "2026-11-27T11:00:00Z",
              versions: [],
              can_approve: true,
              reason: "",
              inputs: [
                {
                  name: "workers",
                  title: "Number of workers",
                  type: "integer",
                  value: "8",
                },
                { name: "reason", title: "Why", type: "text", value: "" },
              ],
            },
          ],
        }),
      ),
    );
    renderApp(<App />, { route: "/approvals", me: adminMe });
    const card = await screen.findByRole("article", {
      name: /Yael Barak wants to run/,
    });
    expect(
      within(card).getByText(/Number of workers: 8; Why: empty/),
    ).toBeInTheDocument();
  });
});
