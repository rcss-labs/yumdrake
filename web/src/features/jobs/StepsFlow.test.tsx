import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { JobGroup, JobStep } from "../../api/types";
import { StepsCard } from "./StepsFlow";

const groups: JobGroup[] = [
  { id: "backend", label: "Backend", services: ["api", "worker"], needs_version: true, line: 1 },
  { id: "billing", label: "Billing", services: ["billing"], needs_version: true, line: 2 },
];

const base = { max_parallel: 0, timeout: 0, needs: [], line: 1 };
const steps: JobStep[] = [
  { ...base, name: "fetch-build", use: "s3-action", do: "get", group: "backend", from: "s3://builds/{version}.zip" },
  {
    ...base,
    name: "roll",
    use: "ecs-deploy",
    group: "backend",
    timeout: 30 * 60 * 1e9,
    needs: [{ step: "fetch-build", scope: "service", line: 4 }],
  },
  {
    ...base,
    name: "check",
    use: "verify",
    group: "backend",
    needs: [{ step: "roll", scope: "service", line: 5 }],
  },
  {
    ...base,
    name: "charge",
    use: "ecs-deploy",
    group: "billing",
    when: '{label} == "prod"',
    needs: [{ step: "roll", scope: "step", line: 6 }],
  },
  {
    ...base,
    name: "run-script",
    use: "run-code",
    group: "backend",
    image: "node:20",
    env: { MODE: "fast" },
    secrets: { TOKEN: "ci_token" },
    code: "echo one\necho two",
  },
];

const renderCard = () => render(<StepsCard steps={steps} groups={groups} />);
const node = (name: string) => screen.getByRole("button", { name: new RegExp(`^${name},`) });
const panel = () => screen.queryByRole("complementary", { name: "Step details" });

describe("the Steps card in Flow view", () => {
  it("draws a lane for each group, in the job's order, with its service count, and a button for every step", () => {
    renderCard();
    const lanes = screen.getAllByRole("region").map((lane) => lane.getAttribute("aria-label"));
    expect(lanes).toEqual(["Backend", "Billing"]);
    const backend = screen.getByRole("region", { name: "Backend" });
    expect(within(backend).getByText("2 services")).toBeInTheDocument();
    expect(within(backend).getAllByRole("button")).toHaveLength(4);
    const billing = screen.getByRole("region", { name: "Billing" });
    expect(within(billing).getByText("1 service")).toBeInTheDocument();
    expect(within(billing).getByRole("button", { name: /charge/ })).toBeInTheDocument();
  });

  it("shows nothing selected and no details panel at first", () => {
    renderCard();
    expect(panel()).not.toBeInTheDocument();
    expect(node("roll")).toHaveAttribute("aria-pressed", "false");
  });

  it("marks steps that only read or check apart from the ones that change or run something", () => {
    renderCard();
    expect(node("fetch-build")).toHaveAttribute("data-effect", "reads");
    expect(node("check")).toHaveAttribute("data-effect", "reads");
    expect(node("roll")).toHaveAttribute("data-effect", "changes");
    expect(node("run-script")).toHaveAttribute("data-effect", "changes");
    expect(screen.getByText("Changes or runs something")).toBeInTheDocument();
    expect(screen.getByText("Only reads or checks")).toBeInTheDocument();
  });

  it("marks a step that has a when", () => {
    renderCard();
    expect(within(node("charge")).getByText("when")).toBeInTheDocument();
    expect(within(node("roll")).queryByText("when")).not.toBeInTheDocument();
  });

  it("opens the details of a clicked step beside the diagram", async () => {
    renderCard();
    await userEvent.click(node("roll"));
    const details = panel()!;
    expect(details).toBeInTheDocument();
    expect(node("roll")).toHaveAttribute("aria-pressed", "true");
    expect(within(details).getByRole("heading", { name: "roll" })).toBeInTheDocument();
    expect(within(details).getByText("ecs-deploy")).toBeInTheDocument();
    expect(within(details).getByText("Backend, 2 services")).toBeInTheDocument();
    expect(within(details).getByText("Timeout 30 minutes")).toBeInTheDocument();
    expect(within(details).getByText("After fetch-build, per service")).toBeInTheDocument();
    expect(within(details).getByRole("button", { name: "fetch-build" })).toBeInTheDocument();
    expect(within(details).getByRole("button", { name: "check" })).toBeInTheDocument();
    expect(within(details).getByRole("button", { name: "charge" })).toBeInTheDocument();
  });

  it("shows the when, the environment, the secret names and the length of the code, never the code", async () => {
    renderCard();
    await userEvent.click(node("charge"));
    expect(within(panel()!).getByText('When {label} == "prod"')).toBeInTheDocument();
    expect(within(panel()!).getByText("After roll, the whole step")).toBeInTheDocument();
    await userEvent.click(node("run-script"));
    const details = panel()!;
    expect(within(details).getByText("Image: node:20")).toBeInTheDocument();
    expect(within(details).getByText("Env: MODE=fast")).toBeInTheDocument();
    expect(within(details).getByText("Secret: TOKEN ← ci_token")).toBeInTheDocument();
    expect(within(details).getByText("code: 2 lines")).toBeInTheDocument();
    expect(within(details).getByText("Nothing: starts with the run")).toBeInTheDocument();
    expect(details).not.toHaveTextContent("echo one");
  });

  it("selects the step of a Waits for or Then chip", async () => {
    renderCard();
    await userEvent.click(node("roll"));
    await userEvent.click(within(panel()!).getByRole("button", { name: "fetch-build" }));
    expect(within(panel()!).getByRole("heading", { name: "fetch-build" })).toBeInTheDocument();
    expect(node("fetch-build")).toHaveAttribute("aria-pressed", "true");
    expect(node("roll")).toHaveAttribute("aria-pressed", "false");
  });

  it("closes the details with Esc, with the close button, on a click elsewhere and on a second click of the step", async () => {
    render(
      <>
        <p>elsewhere</p>
        <StepsCard steps={steps} groups={groups} />
      </>,
    );
    await userEvent.click(node("roll"));
    await userEvent.keyboard("{Escape}");
    expect(panel()).not.toBeInTheDocument();

    await userEvent.click(node("roll"));
    await userEvent.click(screen.getByRole("button", { name: "Close step details" }));
    expect(panel()).not.toBeInTheDocument();

    await userEvent.click(node("roll"));
    await userEvent.click(screen.getByText("elsewhere"));
    expect(panel()).not.toBeInTheDocument();

    await userEvent.click(node("roll"));
    await userEvent.click(node("roll"));
    expect(panel()).not.toBeInTheDocument();
  });

  it("keeps the details open for a click inside the panel, and when a chip swaps the step", async () => {
    renderCard();
    await userEvent.click(node("roll"));
    await userEvent.click(within(panel()!).getByRole("heading", { name: "roll" }));
    expect(panel()).toBeInTheDocument();
    await userEvent.click(within(panel()!).getByRole("button", { name: "check" }));
    expect(panel()).toBeInTheDocument();
  });

  it("explains the wires in a legend", () => {
    renderCard();
    expect(screen.getByText("Waits for the same service's step")).toBeInTheDocument();
    expect(screen.getByText("Waits for the whole step, every service")).toBeInTheDocument();
  });
});

describe("the Steps card in List view", () => {
  it("lists the steps with their facts, as the tab always has, and drops the diagram", async () => {
    renderCard();
    await userEvent.click(screen.getByRole("button", { name: "List" }));
    expect(screen.getByRole("button", { name: "List" })).toHaveAttribute("aria-pressed", "true");
    const roll = screen.getByRole("listitem", { name: "roll" });
    expect(within(roll).getByText("ecs-deploy")).toBeInTheDocument();
    expect(within(roll).getByText("Group: Backend")).toBeInTheDocument();
    expect(within(roll).getByText("After fetch-build, per service")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Backend" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Flow" }));
    expect(screen.queryByRole("listitem", { name: "roll" })).not.toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Backend" })).toBeInTheDocument();
  });

  it("closes an open step when switching to the list", async () => {
    renderCard();
    await userEvent.click(node("roll"));
    await userEvent.click(screen.getByRole("button", { name: "List" }));
    await userEvent.click(screen.getByRole("button", { name: "Flow" }));
    expect(panel()).not.toBeInTheDocument();
  });
});
