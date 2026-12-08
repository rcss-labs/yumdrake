import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it } from "vitest";
import { http, HttpResponse } from "msw";
import { Route, Routes } from "react-router-dom";
import { adminMe, mockState, requests, server } from "../../test/server";
import { renderApp } from "../../test/render";
import { chooseOption } from "../../test/select";
import type { JobInput } from "../../api/types";
import { JobPage } from "./JobPage";

const inputs: JobInput[] = [
  {
    name: "workers",
    type: "integer",
    title: "Number of workers",
    default: "4",
    min: 0,
    max: 20,
  },
  {
    name: "clear_cdn",
    type: "boolean",
    title: "Also clear the CDN",
    default: "false",
  },
  {
    name: "reason",
    type: "text",
    title: "Why",
    required: true,
    max_length: 200,
  },
  {
    name: "tier",
    type: "choice",
    title: "Size",
    options: ["small", "large"],
    default: "small",
  },
];

function renderRunTab() {
  return renderApp(
    <Routes>
      <Route path="/jobs/:id" element={<JobPage />} />
      <Route path="/runs/:id" element={<p>Run page</p>} />
      <Route path="/schedules/new" element={<p>New schedule</p>} />
    </Routes>,
    { route: "/jobs/deploy-backend?tab=run", me: adminMe },
  );
}

const created = () =>
  requests.filter(
    (request) =>
      request.method === "POST" &&
      /^\/api\/v1\/jobs\/[^/]+\/runs$/.test(request.path),
  );
const runButton = () => screen.findByRole("button", { name: "Run" });
// No version is chosen for the person: every test picks one before it plans.
const pickVersion = async () =>
  chooseOption(
    userEvent,
    await screen.findByRole("combobox", { name: "Backend services version" }),
    "1.9.4",
  );

describe("the Run tab of a job with inputs", () => {
  beforeEach(() => {
    mockState().jobs.find((job) => job.id === 1)!.definition!.inputs = inputs;
  });

  it.each<[string, () => void]>([
    [
      "draws the inputs before the first group, under the job's own heading when it gives one",
      async () => {
        mockState().jobs.find((job) => job.id === 1)!.definition!.inputs_title =
          "Frontend custom branch version only";
        renderRunTab();
        const heading = await screen.findByRole("heading", {
          name: "Frontend custom branch version only",
        });
        expect(
          screen.queryByRole("heading", { name: "Inputs" }),
        ).not.toBeInTheDocument();
        const environment = screen.getByRole("heading", { name: "Environment" });
        const firstGroup = await screen.findByRole("checkbox", {
          name: /Backend services/,
        });
        // Environment, then the questions, then the groups.
        expect(
          environment.compareDocumentPosition(heading) &
            Node.DOCUMENT_POSITION_FOLLOWING,
        ).toBeTruthy();
        expect(
          heading.compareDocumentPosition(firstGroup) &
            Node.DOCUMENT_POSITION_FOLLOWING,
        ).toBeTruthy();
      },
    ],
    [
      "shows the inputs with the defaults, under the heading Inputs when the job names none",
      async () => {
        renderRunTab();
        expect(
          await screen.findByRole("heading", { name: "Inputs" }),
        ).toBeInTheDocument();
        expect(
          screen.getByRole("spinbutton", { name: "Number of workers" }),
        ).toHaveValue(4);
        expect(screen.getByRole("textbox", { name: "Why" })).toHaveValue("");
        expect(screen.getByText(/not secret/i)).toBeInTheDocument();
      },
    ],
  ])("%s", (_name, check) => check());

  it("cannot run until a required input is answered, and says which", async () => {
    renderRunTab();
    expect(await runButton()).toBeDisabled();
    await pickVersion();
    expect(screen.getByText("Answer Why before running.")).toBeInTheDocument();
    await userEvent.type(
      screen.getByRole("textbox", { name: "Why" }),
      "peak load",
    );
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Run" })).toBeEnabled(),
    );
  });

  it("sends the answers typed: a number, a boolean and text", async () => {
    renderRunTab();
    await runButton();
    await pickVersion();
    await userEvent.clear(
      screen.getByRole("spinbutton", { name: "Number of workers" }),
    );
    await userEvent.type(
      screen.getByRole("spinbutton", { name: "Number of workers" }),
      "8",
    );
    await userEvent.click(
      screen.getByRole("checkbox", { name: "Also clear the CDN" }),
    );
    await userEvent.type(
      screen.getByRole("textbox", { name: "Why" }),
      "peak load",
    );
    await chooseOption(
      userEvent,
      screen.getByRole("combobox", { name: "Size" }),
      "large",
    );
    await userEvent.click(screen.getByRole("button", { name: "Run" }));
    await waitFor(() => expect(created()).toHaveLength(1));
    expect(created()[0]!.body).toMatchObject({
      inputs: {
        workers: 8,
        clear_cdn: true,
        reason: "peak load",
        tier: "large",
      },
      start: true,
    });
  });

  it("shows each problem of the server at its control and keeps the answers", async () => {
    server.use(
      http.post("/api/v1/jobs/:id/runs", () =>
        HttpResponse.json(
          {
            error: {
              code: "invalid",
              message: "the inputs cannot be used",
              problems: [
                {
                  file: "",
                  line: 0,
                  message: 'input "workers" is 21, must be between 0 and 20',
                },
                {
                  file: "jobs/a.yaml",
                  line: 3,
                  message:
                    'service "billing" has no block for environment "hetzner-01"',
                },
              ],
            },
          },
          { status: 422 },
        ),
      ),
    );
    renderRunTab();
    await runButton();
    await pickVersion();
    await userEvent.clear(
      screen.getByRole("spinbutton", { name: "Number of workers" }),
    );
    await userEvent.type(
      screen.getByRole("spinbutton", { name: "Number of workers" }),
      "21",
    );
    await userEvent.type(
      screen.getByRole("textbox", { name: "Why" }),
      "peak load",
    );
    await userEvent.click(screen.getByRole("button", { name: "Run" }));
    expect(
      await screen.findByText("is 21, must be between 0 and 20"),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("spinbutton", { name: "Number of workers" }),
    ).toHaveAccessibleDescription(/is 21, must be between 0 and 20/);
    expect(
      screen.getByText(/has no block for environment/),
    ).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Why" })).toHaveValue(
      "peak load",
    );
  });

  it("hands the answers to a new schedule", async () => {
    const view = renderRunTab();
    await runButton();
    await pickVersion();
    await userEvent.type(
      screen.getByRole("textbox", { name: "Why" }),
      "nightly",
    );
    await userEvent.click(screen.getByRole("button", { name: "Schedule…" }));
    expect(await screen.findByText("New schedule")).toBeInTheDocument();
    expect(view.location().pathname).toBe("/schedules/new");
  });
});

describe("the Run tab of a job without inputs", () => {
  it("draws no inputs and sends none", async () => {
    renderRunTab();
    await pickVersion();
    await userEvent.click(await runButton());
    await waitFor(() => expect(created()).toHaveLength(1));
    expect(
      screen.queryByRole("heading", { name: "Inputs" }),
    ).not.toBeInTheDocument();
    expect(created()[0]!.body).not.toHaveProperty("inputs");
  });
});
