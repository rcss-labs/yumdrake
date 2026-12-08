import { render, screen, within } from "@testing-library/react";
import { afterEach, vi } from "vitest";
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

  it.each<[string, () => void]>([
    [
      "marks steps that only read or check apart from the ones that change or run something",
      () => {
        renderCard();
        expect(node("fetch-build")).toHaveAttribute("data-effect", "reads");
        expect(node("check")).toHaveAttribute("data-effect", "reads");
        expect(node("roll")).toHaveAttribute("data-effect", "changes");
        expect(node("run-script")).toHaveAttribute("data-effect", "changes");
        expect(screen.getByText("Changes or runs something")).toBeInTheDocument();
        expect(screen.getByText("Only reads or checks")).toBeInTheDocument();
      },
    ],
    [
      "marks a step that has a when",
      () => {
        renderCard();
        expect(within(node("charge")).getByText("when")).toBeInTheDocument();
        expect(within(node("roll")).queryByText("when")).not.toBeInTheDocument();
      },
    ],
  ])("%s", (_name, check) => check());

  it.each<[string, () => void]>([
    [
      "opens the details of a clicked step beside the diagram",
      async () => {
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
      },
    ],
    [
      "shows the when, the environment, the secret names and the length of the code, never the code",
      async () => {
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
      },
    ],
  ])("%s", (_name, check) => check());

  it.each<[string, () => void]>([
    [
      "selects the step of a Waits for or Then chip",
      async () => {
        renderCard();
        await userEvent.click(node("roll"));
        await userEvent.click(within(panel()!).getByRole("button", { name: "fetch-build" }));
        expect(within(panel()!).getByRole("heading", { name: "fetch-build" })).toBeInTheDocument();
        expect(node("fetch-build")).toHaveAttribute("aria-pressed", "true");
        expect(node("roll")).toHaveAttribute("aria-pressed", "false");
      },
    ],
    [
      "keeps the details open for a click inside the panel, and when a chip swaps the step",
      async () => {
        renderCard();
        await userEvent.click(node("roll"));
        await userEvent.click(within(panel()!).getByRole("heading", { name: "roll" }));
        expect(panel()).toBeInTheDocument();
        await userEvent.click(within(panel()!).getByRole("button", { name: "check" }));
        expect(panel()).toBeInTheDocument();
      },
    ],
  ])("%s", (_name, check) => check());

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

describe("the keyboard and the focus", () => {
  it("returns focus to the step after Esc or the close button, and moves it to the step a chip selects", async () => {
    renderCard();
    await userEvent.click(node("roll"));
    await userEvent.keyboard("{Escape}");
    expect(node("roll")).toHaveFocus();

    await userEvent.click(node("roll"));
    await userEvent.click(screen.getByRole("button", { name: "Close step details" }));
    expect(node("roll")).toHaveFocus();

    await userEvent.click(node("roll"));
    await userEvent.click(within(panel()!).getByRole("button", { name: "check" }));
    expect(node("check")).toHaveFocus();
  });

  it("leaves Esc to a dialog that is open, and to a handler that already used it", async () => {
    render(
      <>
        <div role="dialog" aria-label="Other dialog">
          <input aria-label="inside" />
        </div>
        <input aria-label="handled" onKeyDown={(event) => event.preventDefault()} />
        <StepsCard steps={steps} groups={groups} />
      </>,
    );
    await userEvent.click(node("roll"));
    screen.getByLabelText("inside").focus();
    await userEvent.keyboard("{Escape}");
    expect(panel()).toBeInTheDocument();
    screen.getByLabelText("handled").focus();
    await userEvent.keyboard("{Escape}");
    expect(panel()).toBeInTheDocument();
  });
});

describe("a changing job", () => {
  it("forgets the selection when a re-read removes the selected step", async () => {
    const view = render(<StepsCard steps={steps} groups={groups} />);
    await userEvent.click(node("roll"));
    view.rerender(<StepsCard steps={steps.filter((s) => s.name !== "roll")} groups={groups} />);
    expect(panel()).not.toBeInTheDocument();
    view.rerender(<StepsCard steps={steps} groups={groups} />);
    expect(panel()).not.toBeInTheDocument();
    expect(node("roll")).toHaveAttribute("aria-pressed", "false");
  });

  it("counts the lanes that are drawn, a group the job does not declare included", () => {
    const stray: JobStep = { ...base, name: "stray", use: "verify", group: "ghost-group" };
    render(<StepsCard steps={[...steps, stray]} groups={groups} />);
    expect(screen.getAllByRole("region")).toHaveLength(3);
    expect(screen.getByText(/in 3 groups/)).toBeInTheDocument();
  });
});

describe("wires", () => {
  afterEach(() => vi.restoreAllMocks());

  it("draws one wire per wait without a repeated key, even when a step lists the same wait twice", () => {
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      const column = Number(this.closest("[data-flow-col]")?.getAttribute("data-flow-col") ?? 0);
      const left = this.hasAttribute("data-flow-node") || this.hasAttribute("data-flow-col") ? column * 150 : 0;
      return { left, right: left + 100, top: 0, bottom: 40, width: this.hasAttribute("data-flow-col") ? 100 : 1000, height: 40, x: left, y: 0, toJSON() {} } as DOMRect;
    });
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    const twice: JobStep[] = [
      { ...base, name: "one", use: "verify", group: "backend" },
      {
        ...base,
        name: "two",
        use: "verify",
        group: "backend",
        needs: [
          { step: "one", scope: "service", line: 1 },
          { step: "one", scope: "step", line: 2 },
        ],
      },
    ];
    const { container } = render(<StepsCard steps={twice} groups={groups} />);
    expect(container.querySelectorAll(".flow-wires g")).toHaveLength(2);
    expect(errors).not.toHaveBeenCalled();
  });
});
