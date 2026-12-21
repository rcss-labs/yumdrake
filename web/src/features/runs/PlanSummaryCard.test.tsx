import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";
import type { AssistantApi } from "../assistant/context";
import { AssistantContext } from "../assistant/context";
import type { AssistantEvent, Grant } from "../../api/types";
import { adminMe, jobManagerMe, server } from "../../test/server";
import { assistantStatusFixture } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { S } from "../assistant/strings";
import { PlanSummaryCard } from "./PlanSummaryCard";

const encoder = new TextEncoder();

function frame(event: AssistantEvent): string {
  const { type, ...data } = event;
  return `event: ${type}\ndata: ${JSON.stringify(data)}\n\n`;
}

function streamOf(events: AssistantEvent[]) {
  return http.post("/api/v1/assistant/chat", () =>
    new HttpResponse(encoder.encode(events.map(frame).join("")), {
      headers: { "Content-Type": "text/event-stream" },
    }),
  );
}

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

const labelled = { label: "prod", environment: "prod-01" };

function renderCard(api: AssistantApi, props: Partial<{ label: string; environment: string }> = {}) {
  return renderApp(
    <AssistantContext.Provider value={api}>
      <PlanSummaryCard
        runId={1042}
        environment={props.environment ?? labelled.environment}
        label={props.label ?? labelled.label}
        page="run"
      />
    </AssistantContext.Provider>,
    { me: adminMe },
  );
}

describe("PlanSummaryCard", () => {
  it("draws nothing when an admin turned off plan_summary", async () => {
    renderApp(
      <AssistantContext.Provider value={assistantApi({ status: { ...assistantStatusFixture, features_off: ["plan_summary"] } })}>
        <PlanSummaryCard runId={1042} environment="prod-01" label="prod" page="run" />
        <p>ready</p>
      </AssistantContext.Provider>,
      { me: adminMe },
    );
    await screen.findByText("ready");
    expect(screen.queryByRole("button", { name: S.summarisePlan })).not.toBeInTheDocument();
  });

  it("draws nothing when the assistant is not visible", async () => {
    const requests: string[] = [];
    server.use(
      http.post("/api/v1/assistant/chat", () => {
        requests.push("chat");
        return new HttpResponse(null, { status: 500 });
      }),
    );
    renderApp(
      <AssistantContext.Provider value={assistantApi({ visible: false })}>
        <PlanSummaryCard runId={1042} environment="prod-01" label="prod" page="run" />
        <p>ready</p>
      </AssistantContext.Provider>,
      { me: adminMe },
    );
    await screen.findByText("ready");
    expect(screen.queryByText(S.planSummary)).not.toBeInTheDocument();
    expect(requests).toEqual([]);
  });

  it("draws nothing without use_assistant on the run's label", async () => {
    const grant: Grant = { action: "use_assistant", label: "staging", environment: "", folder_id: 0 };
    renderApp(
      <AssistantContext.Provider value={assistantApi()}>
        <PlanSummaryCard runId={1042} environment="prod-01" label="prod" page="run" />
        <p>ready</p>
      </AssistantContext.Provider>,
      { me: { ...jobManagerMe, grants: [grant] } },
    );
    await screen.findByText("ready");
    expect(screen.queryByText(S.planSummary)).not.toBeInTheDocument();
  });

  it("draws nothing when the run has no label to check the grant against", async () => {
    renderApp(
      <AssistantContext.Provider value={assistantApi()}>
        <PlanSummaryCard runId={1042} environment="prod-01" page="run" />
        <p>ready</p>
      </AssistantContext.Provider>,
      { me: adminMe },
    );
    await screen.findByText("ready");
    expect(screen.queryByText(S.planSummary)).not.toBeInTheDocument();
  });

  it("requests nothing until the button is pressed", async () => {
    const requests: string[] = [];
    server.use(
      http.post("/api/v1/assistant/chat", () => {
        requests.push("chat");
        return new HttpResponse(null, { status: 500 });
      }),
    );
    renderCard(assistantApi());
    expect(await screen.findByText(S.planSummary)).toBeInTheDocument();
    expect(requests).toEqual([]);
    await userEvent.click(await screen.findByRole("button", { name: S.summarisePlan }));
    await waitFor(() => expect(requests).toEqual(["chat"]));
  });

  it("shows the risk note, the text and the does-not-approve line", async () => {
    server.use(
      streamOf([
        { type: "meta", conversation_id: "c1", provider: "fake", model: "m" },
        { type: "risk", level: "medium", note: "Touches billing." },
        { type: "text", delta: "Two services change." },
        { type: "done", reason: "stop" },
      ]),
    );
    renderCard(assistantApi());
    await userEvent.click(await screen.findByRole("button", { name: S.summarisePlan }));
    expect(await screen.findByText("Two services change.")).toBeInTheDocument();
    expect(screen.getByRole("note")).toHaveTextContent("Touches billing.");
    expect(screen.getByText(S.planSummaryNote)).toBeInTheDocument();
  });

  it("shows the server's sentence on a budget refusal", async () => {
    server.use(
      http.post("/api/v1/assistant/chat", () =>
        HttpResponse.json(
          { error: { code: "budget_exhausted", message: "The month's budget is used up." } },
          { status: 429 },
        ),
      ),
    );
    renderCard(assistantApi());
    await userEvent.click(await screen.findByRole("button", { name: S.summarisePlan }));
    expect(await screen.findByRole("alert")).toHaveTextContent("The month's budget is used up.");
  });

  it("shows the fixed too-many-turns sentence, not the server's, when two answers are in progress", async () => {
    server.use(
      http.post("/api/v1/assistant/chat", () =>
        HttpResponse.json(
          { error: { code: "too_many_requests", message: "server words" } },
          { status: 429 },
        ),
      ),
    );
    renderCard(assistantApi());
    await userEvent.click(await screen.findByRole("button", { name: S.summarisePlan }));
    expect(await screen.findByRole("alert")).toHaveTextContent(S.tooManyTurns);
    expect(screen.queryByText("server words")).not.toBeInTheDocument();
  });

  it("Ask about this plan opens the panel", async () => {
    server.use(
      streamOf([
        { type: "risk", level: "low", note: "Nothing risky." },
        { type: "text", delta: "Fine." },
        { type: "done", reason: "stop" },
      ]),
    );
    const api = assistantApi();
    renderCard(api);
    await userEvent.click(await screen.findByRole("button", { name: S.summarisePlan }));
    await userEvent.click(await screen.findByRole("button", { name: S.askAboutPlan }));
    expect(api.open).toHaveBeenCalledWith({
      task: "ask",
      context: { page: "run", run_id: 1042, environment: "prod-01" },
    });
  });
});
