import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "../../App";
import { renderApp } from "../../test/render";
import {
  accessManagerMe,
  adminMe,
  devFreezerMe,
  freezeManagerMe,
  mockState,
  requests,
  viewerMe,
} from "../../test/server";
import { mockNow } from "../../test/fixtures";
import type { Freeze } from "../../api/types";

const route = "/freezes";
const createPath = "/api/v1/admin/freezes";

beforeEach(() => {
  // The mock server judges expiry against its fixed clock, so the page's clock must agree with it.
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date(mockNow));
});
afterEach(() => vi.useRealTimers());

async function openSection() {
  return openAt(route);
}

const posts = () =>
  requests.filter(
    (request) => request.method === "POST" && request.path === createPath,
  );

async function openAt(route: string, me = freezeManagerMe) {
  const view = renderApp(<App />, { route, me });
  // An empty list shows its empty state instead of the table, so wait for the form and the second section.
  await screen.findByRole("button", { name: "Freeze deployments" });
  await screen.findByRole("heading", { name: "Recently ended" });
  return view;
}

const environmentOptions = () =>
  within(screen.getByLabelText("Environment"))
    .getAllByRole("option")
    .map((option) => option.textContent);

function freezeIn(
  environment: string,
  jobs: string[],
  reason: string,
  ended = false,
): Freeze {
  return {
    id: 50 + mockState().freezes.length,
    environment,
    jobs,
    reason,
    created_by_name: "Dana Levi",
    created_at: "2026-11-26T09:00:00Z",
    expires_at: "2026-11-30T18:00:00Z",
    ended_at: ended ? "2026-11-26T10:00:00Z" : null,
    ended_by_name: ended ? "Dana Levi" : "",
  };
}

describe("the freezes page", () => {
  it("lists freezes with environment, account, jobs, reason, who and until when", async () => {
    await openSection();
    const active = screen.getByRole("row", {
      name: /Quarter-end change freeze/,
    });
    expect(within(active).getByText("prod-01")).toBeInTheDocument();
    expect(
      within(active).getByText("333333333333 · demo-prod"),
    ).toBeInTheDocument();
    expect(within(active).getByText("All jobs")).toBeInTheDocument();
    expect(within(active).getByText("Dana Levi")).toBeInTheDocument();
    expect(
      within(active).getByRole("button", { name: /^Lift/ }),
    ).toBeInTheDocument();
    const ended = screen.getByRole("row", { name: /Database migration/ });
    expect(within(ended).getByText("preprod-01")).toBeInTheDocument();
    expect(
      within(ended).getByText("222222222222 · Not connected"),
    ).toBeInTheDocument();
    expect(within(ended).getByText("Billing service only")).toBeInTheDocument();
    expect(
      within(ended).queryByRole("button", { name: /^Lift/ }),
    ).not.toBeInTheDocument();
  });

  it("puts the account filter in the page header, beside the title", async () => {
    await openSection();
    const header = screen
      .getByRole("heading", { level: 1, name: "Freezes" })
      .closest("header");
    expect(header).not.toBeNull();
    expect(
      within(header as HTMLElement).getByLabelText("Account"),
    ).toBeInTheDocument();
  });

  it("titles the active list with its count", async () => {
    await openSection();
    expect(
      screen.getByRole("heading", { level: 2, name: "Active · 1" }),
    ).toBeInTheDocument();
  });

  it("puts the form in a side panel that follows the active list and precedes the ended list", async () => {
    await openSection();
    const panel = screen.getByRole("complementary", {
      name: "Freeze deployments",
    });
    expect(within(panel).getByLabelText("Reason")).toBeInTheDocument();
    expect(
      within(panel).getByRole("button", { name: "Freeze deployments" }),
    ).toBeInTheDocument();
    const active = screen.getByRole("table", { name: "Active freezes" });
    const ended = screen.getByRole("table", { name: "Ended freezes" });
    expect(
      active.compareDocumentPosition(panel) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(
      panel.compareDocumentPosition(ended) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });

  it("gives a viewer no side panel and no form", async () => {
    renderApp(<App />, { route, me: viewerMe });
    await screen.findByRole("table", { name: "Active freezes" });
    expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
    expect(screen.queryByRole("form")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Reason")).not.toBeInTheDocument();
  });

  it("gives a person who only manages access no panel and no Lift button", async () => {
    renderApp(<App />, { route, me: accessManagerMe });
    await screen.findByRole("table", { name: "Active freezes" });
    expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /^Lift/ }),
    ).not.toBeInTheDocument();
  });

  it("limits the environment choices to where the person may freeze", async () => {
    await openAt(route, devFreezerMe);
    expect(environmentOptions()).toEqual([
      "Choose an environment",
      "hetzner-01",
      "hetzner-02",
      "hetzner-03",
    ]);
  });

  it("shows Lift only on freezes the person may lift", async () => {
    mockState().freezes.push(freezeIn("hetzner-01", [], "Dev hold"));
    await openAt(route, devFreezerMe);
    expect(
      within(screen.getByRole("row", { name: /Dev hold/ })).getByRole(
        "button",
        { name: /^Lift/ },
      ),
    ).toBeInTheDocument();
    expect(
      within(screen.getByRole("row", { name: /Quarter-end change freeze/ })).queryByRole(
        "button",
        { name: /^Lift/ },
      ),
    ).not.toBeInTheDocument();
  });

  it("shows the form to a person who may freeze but not lift, with no Lift button", async () => {
    const freezeOnly = {
      ...freezeManagerMe,
      grants: freezeManagerMe.grants.filter((grant) => grant.action === "freeze"),
    };
    await openAt(route, freezeOnly);
    expect(
      screen.queryByRole("button", { name: /^Lift/ }),
    ).not.toBeInTheDocument();
  });

  it("shows the account beside the environment instead of in a column of its own", async () => {
    await openSection();
    expect(
      screen.queryByRole("columnheader", { name: "Account" }),
    ).not.toBeInTheDocument();
  });

  it("falls back to the job id when the job is not known", async () => {
    mockState().freezes.push(
      freezeIn("hetzner-01", ["deploy-backend", "gone-job"], "Odd one"),
    );
    await openSection();
    const row = screen.getByRole("row", { name: /Odd one/ });
    expect(
      within(row).getByText("Backend and microservices, gone-job"),
    ).toBeInTheDocument();
  });

  it("narrows both lists and the environment choices to the chosen account, and keeps it in the address", async () => {
    const view = await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Account"),
      "333333333333",
    );
    expect(new URLSearchParams(view.location().search).get("account")).toBe(
      "333333333333",
    );
    expect(
      screen.getByRole("row", { name: /Quarter-end change freeze/ }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("row", { name: /Database migration/ }),
    ).not.toBeInTheDocument();
    expect(screen.getByText("No ended freezes")).toBeInTheDocument();
    expect(environmentOptions()).toEqual(["Choose an environment", "prod-01"]);
    await userEvent.selectOptions(screen.getByLabelText("Account"), "");
    expect(new URLSearchParams(view.location().search).has("account")).toBe(
      false,
    );
    expect(
      screen.getByRole("row", { name: /Database migration/ }),
    ).toBeInTheDocument();
  });

  it("offers the accounts by id and name", async () => {
    await openSection();
    const options = within(screen.getByLabelText("Account"))
      .getAllByRole("option")
      .map((option) => option.textContent);
    expect(options).toEqual([
      "All accounts",
      "111111111111 · demo-dev",
      "222222222222 · Not connected",
      "333333333333 · demo-prod",
    ]);
  });

  it("starts on the account in the address", async () => {
    await openAt("/freezes?account=222222222222");
    expect(screen.getByLabelText("Account")).toHaveValue("222222222222");
    expect(
      screen.getByRole("row", { name: /Database migration/ }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("row", { name: /Quarter-end/ }),
    ).not.toBeInTheDocument();
  });

  it("shows empty states, not a blank screen, for an account without freezes", async () => {
    await openAt("/freezes?account=111111111111");
    expect(screen.getByText("No active freezes")).toBeInTheDocument();
    expect(screen.getByText("No ended freezes")).toBeInTheDocument();
    expect(environmentOptions()).toEqual([
      "Choose an environment",
      "hetzner-01",
      "hetzner-02",
      "hetzner-03",
    ]);
  });

  it("says deployments are open in this account when an account is chosen, and everywhere otherwise", async () => {
    mockState().freezes = [];
    await openAt("/freezes?account=111111111111");
    expect(
      screen.getByText("Deployments are open in this account."),
    ).toBeInTheDocument();
    expect(
      screen.queryByText("Deployments are open everywhere."),
    ).not.toBeInTheDocument();
    await userEvent.selectOptions(screen.getByLabelText("Account"), "");
    expect(
      screen.getByText("Deployments are open everywhere."),
    ).toBeInTheDocument();
    expect(
      screen.queryByText("Deployments are open in this account."),
    ).not.toBeInTheDocument();
  });

  it("shows a freeze whose environment left the inventory under Unknown, only for all accounts", async () => {
    mockState().freezes.push(freezeIn("retired-env", [], "Old freeze", true));
    await openSection();
    expect(
      within(screen.getByRole("row", { name: /Old freeze/ })).getByText(
        "Unknown",
      ),
    ).toBeInTheDocument();
    await userEvent.selectOptions(
      screen.getByLabelText("Account"),
      "333333333333",
    );
    expect(
      screen.queryByRole("row", { name: /Old freeze/ }),
    ).not.toBeInTheDocument();
  });

  it("groups the environment choices by account", async () => {
    await openSection();
    const groups = within(screen.getByLabelText("Environment"))
      .getAllByRole("group")
      .map((group) => group.getAttribute("label"));
    expect(groups).toEqual([
      "111111111111 · demo-dev",
      "222222222222 · Not connected",
      "333333333333 · demo-prod",
    ]);
  });

  it("needs an environment before it posts anything", async () => {
    await openSection();
    await userEvent.type(screen.getByLabelText("Reason"), "Holiday");
    await userEvent.click(
      screen.getByRole("button", { name: "Freeze deployments" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Choose an environment",
    );
    expect(posts()).toHaveLength(0);
  });

  it("needs a reason before it posts anything", async () => {
    await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "hetzner-01",
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Freeze deployments" }),
    );
    expect(
      await screen.findByText("Give a reason so others know why"),
    ).toBeInTheDocument();
    expect(posts()).toHaveLength(0);
  });

  it("refuses a custom length of more than 30 days", async () => {
    await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "hetzner-01",
    );
    await userEvent.type(screen.getByLabelText("Reason"), "Holiday");
    await userEvent.selectOptions(screen.getByLabelText("Length"), "custom");
    await userEvent.type(screen.getByLabelText("Days"), "31");
    await userEvent.click(
      screen.getByRole("button", { name: "Freeze deployments" }),
    );
    expect(
      await screen.findByText("A freeze lasts between 1 and 30 days"),
    ).toBeInTheDocument();
    expect(posts()).toHaveLength(0);
  });

  it("freezes all jobs of an environment for a preset length and clears the form", async () => {
    await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "hetzner-01",
    );
    expect(screen.getByRole("button", { name: "All jobs" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await userEvent.type(screen.getByLabelText("Reason"), "Disk swap");
    await userEvent.selectOptions(screen.getByLabelText("Length"), "4h");
    await userEvent.click(
      screen.getByRole("button", { name: "Freeze deployments" }),
    );
    expect(
      await screen.findByRole("row", { name: /Disk swap/ }),
    ).toBeInTheDocument();
    expect(posts()[0]?.body).toEqual({
      environment: "hetzner-01",
      jobs: [],
      reason: "Disk swap",
      expires_at: "2026-11-27T16:00:00.000Z",
    });
    expect(screen.getByLabelText("Reason")).toHaveValue("");
  });

  it("freezes specific jobs for a custom number of days", async () => {
    await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "hetzner-01",
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Specific jobs" }),
    );
    await userEvent.click(
      await screen.findByRole("checkbox", { name: /Billing service only/ }),
    );
    await userEvent.click(
      screen.getByRole("checkbox", { name: /Portal services/ }),
    );
    await userEvent.type(screen.getByLabelText("Reason"), "Holiday");
    await userEvent.selectOptions(screen.getByLabelText("Length"), "custom");
    await userEvent.type(screen.getByLabelText("Days"), "30");
    await userEvent.click(
      screen.getByRole("button", { name: "Freeze deployments" }),
    );
    await waitFor(() => expect(posts()).toHaveLength(1));
    expect(posts()[0]?.body).toEqual({
      environment: "hetzner-01",
      jobs: ["deploy-billing", "deploy-portal"],
      reason: "Holiday",
      expires_at: "2026-12-27T11:59:00.000Z",
    });
  });

  it("lists only jobs that have an id, by title with the id", async () => {
    await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "hetzner-01",
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Specific jobs" }),
    );
    expect(
      await screen.findByRole("checkbox", {
        name: /Backend and microservices/,
      }),
    ).toBeInTheDocument();
    expect(
      screen
        .getAllByRole("checkbox")
        .every((box) => (box as HTMLInputElement).value !== ""),
    ).toBe(true);
    expect(screen.getByText("deploy-backend")).toBeInTheDocument();
  });

  it("asks for an environment before it lists any job", async () => {
    await openSection();
    await userEvent.click(
      screen.getByRole("button", { name: "Specific jobs" }),
    );
    expect(
      await screen.findByText("Choose an environment first"),
    ).toBeInTheDocument();
    expect(screen.queryAllByRole("checkbox")).toHaveLength(0);
  });

  it("lists only the jobs whose labels allow the chosen environment", async () => {
    await openSection();
    await userEvent.click(
      screen.getByRole("button", { name: "Specific jobs" }),
    );
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "prod-01",
    );
    expect(
      await screen.findByRole("checkbox", {
        name: /Backend and microservices/,
      }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("checkbox", { name: /Billing service only/ }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("checkbox", { name: /Portal services/ }),
    ).not.toBeInTheDocument();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "hetzner-01",
    );
    expect(
      await screen.findByRole("checkbox", { name: /Portal services/ }),
    ).toBeInTheDocument();
  });

  it("says no job can run in the environment, and blocks Specific jobs, when none is allowed there", async () => {
    mockState().jobs.forEach((job) => {
      if (job.definition) job.definition.labels = ["dev"];
    });
    await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "prod-01",
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Specific jobs" }),
    );
    expect(
      await screen.findByText("No job can run in prod-01."),
    ).toBeInTheDocument();
    expect(screen.queryAllByRole("checkbox")).toHaveLength(0);
    await userEvent.type(screen.getByLabelText("Reason"), "Holiday");
    await userEvent.click(
      screen.getByRole("button", { name: "Freeze deployments" }),
    );
    expect(
      await screen.findByText("Choose at least one job"),
    ).toBeInTheDocument();
    expect(posts()).toHaveLength(0);
  });

  it("drops checked jobs that the newly chosen environment does not allow", async () => {
    await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "hetzner-01",
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Specific jobs" }),
    );
    await userEvent.click(
      await screen.findByRole("checkbox", { name: /Billing service only/ }),
    );
    await userEvent.click(
      screen.getByRole("checkbox", { name: /Portal services/ }),
    );
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "prod-01",
    );
    expect(
      screen.getByRole("checkbox", { name: /Billing service only/ }),
    ).toBeChecked();
    await userEvent.type(screen.getByLabelText("Reason"), "Holiday");
    await userEvent.click(
      screen.getByRole("button", { name: "Freeze deployments" }),
    );
    await waitFor(() => expect(posts()).toHaveLength(1));
    expect(posts()[0]?.body).toMatchObject({
      environment: "prod-01",
      jobs: ["deploy-billing"],
    });
  });

  it("needs at least one job when specific jobs are chosen", async () => {
    await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "hetzner-01",
    );
    await userEvent.click(
      screen.getByRole("button", { name: "Specific jobs" }),
    );
    await userEvent.type(screen.getByLabelText("Reason"), "Holiday");
    await userEvent.click(
      screen.getByRole("button", { name: "Freeze deployments" }),
    );
    expect(
      await screen.findByText("Choose at least one job"),
    ).toBeInTheDocument();
    expect(posts()).toHaveLength(0);
  });

  it("shows the server message when it refuses the freeze", async () => {
    await openSection();
    await userEvent.selectOptions(
      screen.getByLabelText("Environment"),
      "hetzner-01",
    );
    await userEvent.type(screen.getByLabelText("Reason"), "Holiday");
    mockState().inventory.environments =
      mockState().inventory.environments.filter(
        (candidate) => candidate.name !== "hetzner-01",
      );
    await userEvent.click(
      screen.getByRole("button", { name: "Freeze deployments" }),
    );
    expect(
      await screen.findByText(
        /environment "hetzner-01" is not in the inventory/,
      ),
    ).toBeInTheDocument();
  });

  it("asks before lifting a freeze, then moves it to the ended list", async () => {
    await openSection();
    await userEvent.click(
      within(
        screen.getByRole("row", { name: /Quarter-end change freeze/ }),
      ).getByRole("button", { name: /^Lift/ }),
    );
    const dialog = await screen.findByRole("dialog");
    expect(requests.some((request) => request.method === "DELETE")).toBe(false);
    await userEvent.click(
      within(dialog).getByRole("button", { name: "Lift freeze" }),
    );
    await waitFor(() =>
      expect(
        requests.some(
          (request) =>
            request.method === "DELETE" &&
            request.path === "/api/v1/admin/freezes/1",
        ),
      ).toBe(true),
    );
    await waitFor(() =>
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
    );
    expect(
      mockState().freezes.find((freeze) => freeze.id === 1)?.ended_at,
    ).not.toBeNull();
    const ended = within(
      await screen.findByRole("table", { name: "Ended freezes" }),
    );
    expect(
      await ended.findByText("Quarter-end change freeze"),
    ).toBeInTheDocument();
  });

  it("shows a viewer the active and ended freezes without the form or a Lift button", async () => {
    renderApp(<App />, { route, me: viewerMe });
    await screen.findByRole("table", { name: "Active freezes" });
    expect(
      screen.getByRole("heading", { level: 1, name: "Freezes" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("row", { name: /Quarter-end change freeze/ }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("row", { name: /Database migration/ }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Freeze deployments" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /^Lift/ }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("columnheader", { name: "Lift" }),
    ).not.toBeInTheDocument();
  });

  it("gives an administrator the form and the Lift buttons", async () => {
    renderApp(<App />, { route, me: adminMe });
    await screen.findByRole("table", { name: "Active freezes" });
    expect(
      screen.getByRole("button", { name: "Freeze deployments" }),
    ).toBeInTheDocument();
    expect(
      screen.getAllByRole("button", { name: /^Lift/ }).length,
    ).toBeGreaterThan(0);
  });

  it("sends the old admin address to the new page", async () => {
    renderApp(<App />, { route: "/admin/freezes", me: accessManagerMe });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Freezes" }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("tablist", { name: "Admin sections" }),
    ).not.toBeInTheDocument();
  });
});
