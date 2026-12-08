import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { http, HttpResponse } from "msw";
import { Route, Routes } from "react-router-dom";
import { adminMe, requests, server } from "../../test/server";
import { renderApp } from "../../test/render";
import { JobPage } from "./JobPage";
import { chooseOption } from "../../test/select";

const refusalReason =
  "deploy-backends has not succeeded in staging with this version";
const note =
  "Only versions that deploy-backends finished in staging can run here.";

function renderRunTab() {
  return renderApp(
    <Routes>
      <Route path="/jobs/:id" element={<JobPage />} />
      <Route path="/runs/:id" element={<p>Run page</p>} />
    </Routes>,
    { route: "/jobs/deploy-portal?tab=run", me: adminMe },
  );
}

const planButton = () => screen.findByRole("button", { name: "Run" });
const created = () =>
  requests.filter(
    (request) =>
      request.method === "POST" &&
      /^\/api\/v1\/jobs\/[^/]+\/runs$/.test(request.path),
  );
const pickVersion = (group: string, option: string) =>
  chooseOption(
    userEvent,
    screen.getByRole("combobox", { name: `${group} version` }),
    option,
  );

interface Entry {
  tag: string;
  requires?: { ok: boolean; reason: string };
}

const image = ({ tag, requires }: Entry) => ({
  tag,
  digest: `sha256:${tag}`,
  pushed_at: "2026-11-26T12:00:00Z",
  ...(requires === undefined ? {} : { requires }),
});

// Job deploy-portal has one group, "Portal services", with backend-api and billing. 1.9.4 is refused for backend-api only.
function serveVersions(backend: Entry[], requiresNotes?: string[], hold?: Promise<void>) {
  const billing: Entry[] = [{ tag: "1.9.4" }, { tag: "1.9.3" }];
  server.use(
    http.get("/api/v1/jobs/deploy-portal/versions", async ({ request }) => {
      // hetzner-02 answers only when the test releases the hold, so the page shows the previous environment meanwhile.
      if (hold && new URL(request.url).searchParams.get("environment") === "hetzner-02") await hold;
      return HttpResponse.json({
        groups: {
          portal: {
            common: ["1.9.4", "1.9.3"],
            services: {
              "backend-api": backend.map(image),
              billing: billing.map(image),
            },
            unavailable: {},
          },
        },
        ...(requiresNotes === undefined
          ? {}
          : { requires_notes: requiresNotes }),
      });
    }),
  );
}

const refusedBackend: Entry[] = [
  { tag: "1.9.4", requires: { ok: false, reason: refusalReason } },
  { tag: "1.9.3", requires: { ok: true, reason: "" } },
];

describe("the Run tab with requires", () => {
  it("shows the requires notes above the groups", async () => {
    serveVersions(refusedBackend, [note]);
    renderRunTab();
    await screen.findByRole("checkbox", { name: /Portal services/ });
    expect(screen.getByText(note)).toBeInTheDocument();
  });

  it("disables Run and names the refused service when its selected version is not allowed", async () => {
    serveVersions(refusedBackend, [note]);
    renderRunTab();
    await screen.findByRole("checkbox", { name: /Portal services/ });
    await pickVersion("Portal services", "1.9.4 (newest)");
    expect(await planButton()).toBeDisabled();
    expect(
      screen.getByText(`backend-api 1.9.4: ${refusalReason}`),
    ).toBeInTheDocument();
  });

  it("does not show the previous environment's notes while another environment's versions load", async () => {
    let release = () => {};
    serveVersions(refusedBackend, [note], new Promise<void>((resolve) => (release = resolve)));
    renderRunTab();
    await screen.findByRole("checkbox", { name: /Portal services/ });
    expect(screen.getByText(note)).toBeInTheDocument();
    await chooseOption(userEvent, await screen.findByRole("combobox", { name: "Environment" }), "hetzner-02");
    expect(screen.queryByText(note)).not.toBeInTheDocument();
    release();
    expect(await screen.findByText(note)).toBeInTheDocument();
  });

  it("links a run number in a refusal reason to that run", async () => {
    serveVersions(
      [
        { tag: "1.9.4", requires: { ok: false, reason: "blocked until run #812 finishes" } },
        { tag: "1.9.3", requires: { ok: true, reason: "" } },
      ],
      [note],
    );
    renderRunTab();
    await screen.findByRole("checkbox", { name: /Portal services/ });
    await pickVersion("Portal services", "1.9.4 (newest)");
    expect(await screen.findByRole("link", { name: "run #812" })).toHaveAttribute("href", "/runs/812");
  });

  it("keeps Run enabled when every selected service is allowed its version", async () => {
    serveVersions(refusedBackend, [note]);
    renderRunTab();
    await screen.findByRole("checkbox", { name: /Portal services/ });
    await pickVersion("Portal services", "1.9.3");
    await waitFor(async () => expect(await planButton()).toBeEnabled());
    expect(
      screen.queryByText(new RegExp(`backend-api 1.9.4`)),
    ).not.toBeInTheDocument();
  });

  it("refuses a service given its own version that is not allowed", async () => {
    serveVersions(refusedBackend, [note]);
    renderRunTab();
    await screen.findByRole("checkbox", { name: /Portal services/ });
    await pickVersion("Portal services", "1.9.3");
    await userEvent.click(
      screen.getByRole("button", { name: "Change version of backend-api" }),
    );
    await chooseOption(
      userEvent,
      screen.getByRole("combobox", { name: "Version for backend-api" }),
      "1.9.4",
    );
    expect(await planButton()).toBeDisabled();
    expect(
      screen.getByText(`backend-api 1.9.4: ${refusalReason}`),
    ).toBeInTheDocument();
  });

  it("leaves the form unchanged when no version carries requires fields", async () => {
    serveVersions([{ tag: "1.9.4" }, { tag: "1.9.3" }]);
    renderRunTab();
    await screen.findByRole("checkbox", { name: /Portal services/ });
    expect(screen.queryByText(note)).not.toBeInTheDocument();
    await pickVersion("Portal services", "1.9.3");
    await userEvent.click(await planButton());
    await waitFor(() => expect(created()).toHaveLength(1));
    expect(created()[0]!.body).toEqual({
      environment: "hetzner-01",
      selection: {
        portal: {
          version: "1.9.3",
          services: { "backend-api": "1.9.3", billing: "1.9.3" },
        },
      },
      start: true,
    });
  });
});

describe("greying the versions a requires entry refuses", () => {
  const groupOption = (name: string) =>
    within(screen.getByRole("listbox")).getByRole("option", { name });
  const openGroupVersion = async () =>
    userEvent.click(screen.getByRole("combobox", { name: "Portal services version" }));
  const changeService = async (service: string) =>
    userEvent.click(screen.getByRole("button", { name: `Change version of ${service}` }));

  it.each<[string, () => void]>([
    [
      "greys a group version a selected service refuses, keeps the order, and leaves it selectable",
      async () => {
        serveVersions(refusedBackend, [note]);
        renderRunTab();
        await screen.findByRole("checkbox", { name: /Portal services/ });
        await openGroupVersion();
        const refused = groupOption("1.9.4 (newest)");
        expect(refused).toHaveClass("run-option-refused");
        expect(refused).toHaveAttribute("title", refusalReason);
        expect(refused).not.toHaveAttribute("aria-disabled");
        expect(groupOption("1.9.3")).not.toHaveClass("run-option-refused");
        const order = within(screen.getByRole("listbox")).getAllByRole("option").map((option) => option.textContent);
        expect(order).toEqual(["Choose a version", "1.9.4 (newest)", "1.9.3"]);
      },
    ],
    [
      "greys the refused version in the override list of that service with its reason as title",
      async () => {
        serveVersions(refusedBackend, [note]);
        renderRunTab();
        await screen.findByRole("checkbox", { name: /Portal services/ });
        await changeService("backend-api");
        await userEvent.click(screen.getByRole("combobox", { name: "Version for backend-api" }));
        const refused = within(screen.getByRole("listbox")).getByRole("option", { name: "1.9.4" });
        expect(refused).toHaveClass("run-option-refused");
        expect(refused).toHaveAttribute("title", refusalReason);
        expect(refused).not.toHaveAttribute("aria-disabled");
      },
    ],
  ])("%s", (_name, check) => check());

  it.each<[string, () => void]>([
    [
      "does not grey a group version when the refused service is given its own version",
      async () => {
        serveVersions(refusedBackend, [note]);
        renderRunTab();
        await screen.findByRole("checkbox", { name: /Portal services/ });
        await changeService("backend-api");
        await chooseOption(userEvent, screen.getByRole("combobox", { name: "Version for backend-api" }), "1.9.3");
        await openGroupVersion();
        expect(groupOption("1.9.4 (newest)")).not.toHaveClass("run-option-refused");
      },
    ],
    [
      "does not grey a version in another service's override list",
      async () => {
        serveVersions(refusedBackend, [note]);
        renderRunTab();
        await screen.findByRole("checkbox", { name: /Portal services/ });
        await changeService("billing");
        await userEvent.click(screen.getByRole("combobox", { name: "Version for billing" }));
        expect(within(screen.getByRole("listbox")).getByRole("option", { name: "1.9.4" })).not.toHaveClass("run-option-refused");
      },
    ],
  ])("%s", (_name, check) => check());

});
