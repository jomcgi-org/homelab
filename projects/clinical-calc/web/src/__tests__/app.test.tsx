// The whole page on the real clinical_calc.wasm and verification-bundle.json.
import { readFileSync } from "node:fs";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import { App, Failure } from "../App";
import { bundle, isVerified } from "../bundle";
import { navigate } from "../routes";
import { ClinicalCalcEngine } from "../wasm/bridge";

let engine: ClinicalCalcEngine;
beforeAll(async () => {
  engine = await ClinicalCalcEngine.fromBytes(
    readFileSync("src/generated/clinical_calc.wasm"),
  );
});
beforeEach(() => {
  window.history.replaceState(null, "", "/");
  window.scrollTo = vi.fn() as typeof window.scrollTo;
  Element.prototype.scrollIntoView = vi.fn();
  localStorage.clear();
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  delete document.documentElement.dataset.theme;
});

const open = () => render(<App engine={engine} />);
const go = async (href: string, title: string) => {
  await act(async () => navigate(href));
  return screen.findByRole("heading", { level: 1, name: title });
};
const type = (label: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
const press = (name: string | RegExp) =>
  fireEvent.click(screen.getByRole("button", { name }));
const choose = (name: string) => fireEvent.click(screen.getByLabelText(name));
const fillDose = (drug: string, strength: string, volume: string) => {
  type("Drug", drug);
  type("Strength (% w/v)", strength);
  type("Volume (ml)", volume);
};
/** Saves one dose, in the form that is open or in a new one. */
const addDose = (drug: string, strength: string, volume: string) => {
  if (!document.querySelector(".dose-editor"))
    fireEvent.click(
      screen.getAllByRole("button", { name: "Add previous dose" })[0]!,
    );
  fillDose(drug, strength, volume);
  press("Save previous dose");
};
const start = (weight: string, answer: "No" | "Yes" | "Unknown") => {
  open();
  type(/^Weight/, weight);
  choose(answer);
};
/** The remaining volumes of the comparison, for each drug. */
const volumes = () => {
  const found: Record<string, (string | undefined)[]> = {};
  for (const row of document.querySelectorAll<HTMLElement>(".formulation"))
    (found[row.dataset.drug!] ??= []).push(
      row.querySelector(".remaining")?.textContent?.trim(),
    );
  return found;
};
const text = () => document.body.textContent ?? "";
/** What a screen reader hears. It comes from one place only. */
const spoken = () => {
  const live = document.querySelectorAll(
    '[role="status"], [role="alert"], [aria-live]',
  );
  expect(live).toHaveLength(1);
  return live[0]?.textContent ?? "";
};
/** No volume is on the page, for the eye or for a screen reader. */
const expectNoVolume = (label?: string) => {
  expect(document.querySelectorAll(".remaining"), label).toHaveLength(0);
  expect(document.querySelectorAll(".calculation"), label).toHaveLength(0);
  expect(screen.queryByRole("meter"), label).toBeNull();
  expect(spoken(), label).not.toMatch(/\d ml|% remaining/);
};
const limit = () =>
  document.querySelector(".limit .status")?.textContent ?? null;
const row = (name: RegExp) => screen.getByRole("button", { name });
const focusId = () => document.activeElement?.id;
const doses = () =>
  [...document.querySelectorAll(".doses .dose")].map(
    (dose) => dose.querySelector("p")?.textContent,
  );
const pane = () =>
  document.querySelector<HTMLElement>(".workspace")?.dataset.pane;

const AT_70_KG = {
  lidocaine: ["21.00 ml", "10.50 ml"],
  lidocaine_with_adrenaline: ["49.00 ml", "24.50 ml"],
  levobupivacaine: ["140.00 ml", "112.00 ml", "56.00 ml", "28.00 ml"],
  ropivacaine: ["105.00 ml"],
};
const ZEROS = Array(9).fill("0.00 ml");

describe("A1: no volume before a complete case", () => {
  it("shows nothing for a blank case, and no error", () => {
    open();
    expect(screen.queryByRole("button", { name: "New case" })).toBeNull();
    expect(screen.getByLabelText(/^Weight/).getAttribute("aria-invalid")).toBe(
      "false",
    );
    for (const answer of ["No", "Yes", "Unknown"])
      expect(screen.getByLabelText(answer)).toHaveProperty("checked", false);
    expectNoVolume();
    expect(spoken()).toBe("");
  });

  it("waits for the 4-hour answer, and never takes Unknown for No", () => {
    const evaluate = vi.spyOn(engine, "evaluate");
    open();
    type(/^Weight/, "70");
    expectNoVolume("unanswered");
    expect(text()).toContain("Answer the 4-hour question");
    choose("Unknown");
    expectNoVolume("unknown");
    expect(text()).toContain("Unknown does not count as No.");
    for (const [, request] of evaluate.mock.calls)
      expect(request).not.toHaveProperty("local_anaesthetic_in_last_4_hours");
    choose("No");
    expect(evaluate.mock.calls.at(-1)?.[1]).toHaveProperty(
      "local_anaesthetic_in_last_4_hours",
      false,
    );
    expect(volumes()).toEqual(AT_70_KG);
    expect(pane()).toBe("results");
    choose("Unknown");
    expectNoVolume("unknown again");
  });

  it("removes the volumes for each invalid weight", () => {
    start("70", "No");
    for (const weight of ["120.01", "4.99", "seventy", "-70", ""]) {
      type(/^Weight/, weight);
      const box = screen.getByLabelText(/^Weight/);
      if (weight) {
        expect(box.getAttribute("aria-invalid")).toBe("true");
        const note = box.getAttribute("aria-describedby") ?? "";
        expect(document.getElementById(note)?.textContent).toBe(
          "Please enter a weight between 5 and 120 kg",
        );
      }
      expect(document.querySelector(".gaps")?.textContent).toContain(
        weight ? "Please enter a weight" : "Enter the weight",
      );
      expectNoVolume(weight);
    }
    type(/^Weight/, "70");
    expect(volumes()).toEqual(AT_70_KG);
  });
});

describe("A2: compare and inspect", () => {
  it("names the drug and the strength on every row", () => {
    start("70", "No");
    const rows = [...document.querySelectorAll(".formulation")].map(
      (item) => item.textContent,
    );
    expect(rows).toHaveLength(9);
    expect(rows.slice(0, 4)).toEqual([
      "Lidocaine 1% 21.00 ml",
      "Lidocaine 2% 10.50 ml",
      "Lidocaine with Adrenaline 1% 49.00 ml",
      "Lidocaine with Adrenaline 2% 24.50 ml",
    ]);
    expect(spoken()).toContain("No prior doses, 70 kg.");
    // A state below the limit has no colour or word that says "safe".
    expect(document.querySelectorAll(".status-good")).toHaveLength(0);
    expect(text()).not.toMatch(/\bsafe\b/i);
  });

  it("opens one result, and Back returns the focus to its row", () => {
    start("70", "No");
    for (const [name, strength, volume, other] of [
      ["Lidocaine", "1", "21.00 ml", "210.00 mg"],
      ["Lidocaine", "2", "10.50 ml", "210.00 mg"],
      ["Lidocaine with Adrenaline", "1", "49.00 ml", "490.00 mg"],
      ["Lidocaine with Adrenaline", "2", "24.50 ml", "490.00 mg"],
    ] as const) {
      const label = new RegExp(`^${name} ${strength}% `);
      fireEvent.click(row(label));
      expect(
        screen.getByRole("heading", { name: `${name} ${strength}% w/v` }),
      ).toBe(document.activeElement);
      expect(volumes()).toEqual({});
      expect(document.querySelector(".focused .remaining")?.textContent).toBe(
        volume,
      );
      expect(document.querySelector(".facts")?.textContent).toContain(other);
      expect(text()).toContain(`${strength}0 mg/ml`);
      expect(spoken()).toContain(`${name} ${strength}%: ${volume} remaining.`);
      press("Back to all formulations");
      expect(document.activeElement).toBe(row(label));
      expect(volumes()).toEqual(AT_70_KG);
    }
  });

  it("has the scope of the limits above the volumes in both views", () => {
    const [calculator] = engine.catalog.calculators;
    const factors = "No adjustment for patient factors or injection site.";
    expect(calculator?.warnings).toContain(factors);
    start("70", "No");
    const isAbove = (shared = "") => {
      const scope = document.querySelector(".answer .scope")!;
      expect(scope.textContent).toBe(
        `${calculator?.reference_data.fixed_limit_warning}${factors}${shared}`,
      );
      const first = document.querySelector(".remaining")!;
      expect(
        scope.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
    };
    isAbove(
      "They share one cumulative allowance; do not add formulations together.",
    );
    fireEvent.click(row(/^Ropivacaine/));
    isAbove();
    expect(text()).toContain("shares one cumulative allowance");
  });

  it("does not open the drug of the last dose by itself", () => {
    start("70", "Yes");
    addDose("levobupivacaine", "0.5", "7");
    expect(Object.values(volumes()).flat()).toHaveLength(9);
    expect(document.querySelector(".focused")).toBeNull();
  });

  it("shows the masses and the exact fractions in the calculation details", () => {
    start("70", "Yes");
    addDose("lidocaine", "1", "7");
    const details = document.querySelector(".calculation");
    expect(details?.textContent).toContain("Fraction used 1/3");
    expect(details?.textContent).toContain("Fraction remaining 2/3");
    const rows = [...(details?.querySelectorAll("tbody tr") ?? [])].map(
      (item) => [...item.children].map((cell) => cell.textContent),
    );
    expect(rows).toContainEqual(["Lidocaine", "3", "210.00", "140.00"]);
    expect(rows).toContainEqual(["1%", "10", "49/1", "98/3"]);
    expect(rows).toHaveLength(4 + 4 + 9);
  });
});

/** 70 kg with exactly the limit: 100 mg of 210 mg, and 110 mg of 210 mg. */
const atLimit = () => {
  start("70", "Yes");
  addDose("lidocaine", "1", "10");
  expect(volumes().lidocaine).toEqual(["11.00 ml", "5.50 ml"]);
  expect(limit()).toBeNull();
  addDose("ropivacaine", "0.2", "55");
};

describe("A3: at the limit and above it", () => {
  it("tells Limit reached from Limit exceeded, to the eye and the ear", () => {
    atLimit();
    expect(limit()).toBe("Limit reached · 100.00% used");
    expect(screen.getByRole("meter").getAttribute("aria-valuetext")).toBe(
      "Limit reached, 100.00% used, 0.00% remaining",
    );
    expect(Object.values(volumes()).flat()).toEqual(ZEROS);
    expect(spoken()).toMatch(
      /^Limit reached\. 100\.00% used\. 0\.00 ml remaining for all formulations\./,
    );
    expect(text()).not.toContain("Limit exceeded");

    type(/^Weight/, "69");
    expect(limit()).toBe("Limit exceeded · 101.45% used");
    expect(screen.getByRole("meter").getAttribute("aria-valuetext")).toBe(
      "Limit exceeded, 101.45% used, 0.00% remaining",
    );
    expect(Object.values(volumes()).flat()).toEqual(ZEROS);
    expect(spoken()).toMatch(/^Limit exceeded\. 101\.45% used\./);
    expect(text()).not.toContain("Limit reached");
    // One warning on the page, and not one in each row.
    expect(document.querySelector(".answer")?.textContent).not.toContain(
      "Limit exceeded",
    );
    // Opening a row explains the exceeded limit before the 0.00 ml figure.
    fireEvent.click(row(/^Ropivacaine 0\.2%/));
    const share = document.querySelector(".answer .share")!;
    const focused = document.querySelector(".focused .remaining")!;
    expect(share.textContent).toContain("Limit exceeded · 101.45% used");
    expect(
      share.compareDocumentPosition(focused) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(spoken()).toMatch(
      /^Limit exceeded\. 101\.45% used\. 0\.00 ml remaining for all formulations\. Ropivacaine 0\.2%: 0\.00 ml remaining\./,
    );
    press("Back to all formulations");
    expect(text()).not.toMatch(/[-−]\d+(\.\d+)? ml/);
    press("Review previous doses");
    expect(pane()).toBe("history");
    expect(focusId()).toBe("history");
    press("Back to results");
    expect(pane()).toBe("results");
    expect(focusId()).toBe("volumes");
  });

  it("has one way to the recorded doses, also without a result", () => {
    const ways = () =>
      screen
        .getAllByRole("button")
        .map((item) => item.textContent)
        .filter((name) => /^(Manage|Review previous) doses$/.test(name ?? ""));
    atLimit();
    expect(ways()).toEqual(["Review previous doses"]);
    choose("Unknown");
    expectNoVolume();
    expect(limit()).toBe("Recorded doses: Limit reached · 100.00% used");
    expect(ways()).toEqual(["Review previous doses"]);
    press(/^Edit dose 2/);
    expect(ways()).toEqual([]);
    press("Cancel");
    type(/^Weight/, "700");
    expectNoVolume();
    expect(limit()).toBeNull();
    press("Manage doses");
    expect([pane(), focusId()]).toEqual(["history", "history"]);
  });
});

describe("A4: a dose in the form", () => {
  const WARNING = "Recorded doses: Limit exceeded · 101.45% used";
  const openEdit = () =>
    fireEvent.click(
      screen.getByRole("button", { name: /^Edit dose 2, Ropivacaine 0.2%/ }),
    );

  it("keeps the recorded warning and never shows a higher volume", () => {
    atLimit();
    type(/^Weight/, "69");
    const original = doses();
    // Every volume that was on the page at any time, in the page's own order.
    const seen = new Set<string>();
    const look = (root: ParentNode) => {
      for (const item of root.querySelectorAll(".remaining"))
        seen.add(item.textContent?.trim() ?? "");
    };
    const inspect = (records: MutationRecord[]) => {
      look(document);
      for (const { addedNodes, removedNodes, target, oldValue } of records) {
        for (const node of [...addedNodes, ...removedNodes])
          if (node instanceof Element) look(node);
        if (target.parentElement?.closest(".remaining") && oldValue)
          seen.add(oldValue.trim());
      }
    };
    const watch = new MutationObserver(inspect);
    watch.observe(document.body, {
      childList: true,
      subtree: true,
      characterData: true,
      characterDataOldValue: true,
    });
    const flush = () => inspect(watch.takeRecords());
    const paused = () => {
      flush();
      expect(limit()).toBe(WARNING);
      expect(spoken()).toContain(WARNING);
      expectNoVolume();
      expect(doses()).toEqual(original);
    };

    press("Add previous dose");
    paused();
    fillDose("lidocaine", "1", "5");
    paused();
    press("Cancel");
    flush();
    expect(limit()).toBe("Limit exceeded · 101.45% used");
    expect(Object.values(volumes()).flat()).toEqual(ZEROS);
    expect(focusId()).toBe("add-dose");

    openEdit();
    paused();
    type("Volume (ml)", "");
    paused();
    type("Volume (ml)", "1");
    paused();
    press("Cancel");
    flush();
    expect(doses()).toEqual(original);
    expect(limit()).toBe("Limit exceeded · 101.45% used");
    expect(focusId()).toBe("edit-1");

    openEdit();
    paused();
    type("Volume (ml)", "20");
    paused();
    flush();
    expect([...seen]).toEqual(["0.00 ml"]);
    press("Save changes");
    watch.disconnect();
    expect(doses()).toEqual(["Lidocaine 1%, 10 ml", "Ropivacaine 0.2%, 20 ml"]);
    expect(limit()).toBeNull();
    expect(volumes().lidocaine).toEqual(["6.70 ml", "3.35 ml"]);
    expect(spoken()).toContain("2 doses recorded, 69 kg.");
  });

  it("drops the recorded warning with the weight that made it", () => {
    atLimit();
    press(/^Edit dose 1/);
    expect(limit()).toBe("Recorded doses: Limit reached · 100.00% used");
    type(/^Weight/, "69");
    expect(limit()).toBe(WARNING);
    type(/^Weight/, "700");
    expect(limit()).toBeNull();
    type(/^Weight/, "71");
    expect(limit()).toBeNull();
    expectNoVolume();
  });

  it("links a refusal to its field, and keeps the values", () => {
    start("70", "Yes");
    press("Save previous dose");
    expect(focusId()).toBe("drug");
    type("Drug", "lidocaine");
    press("Save previous dose");
    expect(focusId()).toBe("strength");
    type("Strength (% w/v)", "1");
    type("Volume (ml)", "0");
    press("Save previous dose");
    expect(focusId()).toBe("volume");
    const box = screen.getByLabelText("Volume (ml)");
    expect(box.getAttribute("aria-invalid")).toBe("true");
    expect(
      document.getElementById(box.getAttribute("aria-describedby")!)
        ?.textContent,
    ).toBe("Please enter a volume greater than 0 ml.");
    expect(box).toHaveProperty("value", "0");
    expect(doses()).toEqual([]);
    expectNoVolume();
    type("Volume (ml)", "7");
    expect(document.getElementById("dose-error")).toBeNull();
    press("Save previous dose");
    expect(volumes().lidocaine).toEqual(["14.00 ml", "7.00 ml"]);
    expect(pane()).toBe("results");
    expect(focusId()).toBe("volumes");
  });

  it("offers the strengths of the drug, and names the formulation", () => {
    start("70", "Yes");
    const strength = screen.getByLabelText<HTMLSelectElement>(/^Strength/);
    expect(strength.disabled).toBe(true);
    type("Drug", "levobupivacaine");
    expect([...strength.options].map((option) => option.value)).toEqual([
      "",
      "0.1",
      "0.125",
      "0.25",
      "0.5",
    ]);
    expect(document.querySelector(".preview")).toBeNull();
    type("Drug", "ropivacaine");
    expect(strength.value).toBe("0.2");
    expect(document.querySelector(".preview")?.textContent).toContain(
      "Ropivacaine 0.2% (2 mg/ml)",
    );
    type("Drug", "lidocaine");
    type("Strength (% w/v)", "1");
    expect(document.querySelector(".preview")?.textContent).toContain(
      "Lidocaine 1% (10 mg/ml)",
    );
  });

  it("keeps the drug for another dose, and Cancel then shows the result", () => {
    start("70", "Yes");
    fillDose("lidocaine", "1", "7");
    press("Save & add another");
    expect(doses()).toEqual(["Lidocaine 1%, 7 ml"]);
    expectNoVolume();
    expect(screen.getByLabelText("Drug")).toHaveProperty("value", "lidocaine");
    expect(screen.getByLabelText(/^Strength/)).toHaveProperty("value", "1");
    expect(screen.getByLabelText("Volume (ml)")).toHaveProperty("value", "");
    expect(focusId()).toBe("volume");
    press("Cancel");
    expect(volumes().lidocaine).toEqual(["14.00 ml", "7.00 ml"]);
    expect(pane()).toBe("results");
  });

  it("opens the first-dose editor in the place of the results", () => {
    start("70", "Yes");
    expect(pane()).toBe("history");
    press("Cancel");
    expect(pane()).toBe("results");
    expect(focusId()).toBe("question");
    // The result asks for the dose, and has the way back to the form.
    const again = within(document.querySelector<HTMLElement>(".answer")!);
    expect(text()).toContain("Record each previous dose");
    fireEvent.click(again.getByRole("button", { name: "Add previous dose" }));
    expect(pane()).toBe("history");
    expect(focusId()).toBe("drug");
    press("Cancel");
    expect(focusId()).toBe("add-dose-results");
    // Tapping Yes again while already selected also reopens the first-dose editor.
    choose("Yes");
    expect(pane()).toBe("history");
    expect(screen.getByLabelText("Drug")).toBeTruthy();
  });

  it("records a dose before the weight is known", () => {
    open();
    choose("Yes");
    addDose("lidocaine", "1", "7");
    expect(doses()).toEqual(["Lidocaine 1%, 7 ml"]);
    expectNoVolume();
    type(/^Weight/, "70");
    expect(volumes().lidocaine).toEqual(["14.00 ml", "7.00 ml"]);
  });
});

describe("A5: volumes that round down to zero", () => {
  it("says that the exact limit is not reached", () => {
    start("70", "Yes");
    addDose("lidocaine", "1", "20.999");
    expect(Object.values(volumes()).flat()).toEqual(ZEROS);
    expect(screen.getByRole("meter").getAttribute("aria-valuetext")).toBe(
      "Below limit, 100.00% used, rounded up from 20999/21000, 0.00% remaining",
    );
    const share = document.querySelector(".share")?.textContent;
    for (const words of [share, spoken()]) {
      expect(words).toContain("All remaining volumes round down to 0.00 ml");
      expect(words).toContain(
        "The exact limit has not been reached: 100.00% used, rounded up from 20999/21000.",
      );
    }
    // Opening a formulation leads with the rounding explanation before 0.00 ml.
    fireEvent.click(row(/^Lidocaine 1%/));
    const focusedShare = document.querySelector(".answer .share")!;
    const focusedVolume = document.querySelector(".focused .remaining")!;
    expect(
      focusedShare.compareDocumentPosition(focusedVolume) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(spoken()).toMatch(
      /^All remaining volumes round down to 0\.00 ml\. The exact limit has not been reached: 100\.00% used, rounded up from 20999\/21000\. Lidocaine 1%: 0\.00 ml remaining\./,
    );
    expect(limit()).toBeNull();
    expect(text()).not.toMatch(/Limit (reached|exceeded)/);
  });

  it("does not claim a rounded share that it cannot know", () => {
    start("5", "Yes");
    addDose("lidocaine", "1", "1.499");
    expect(Object.values(volumes()).flat()).toEqual(ZEROS);
    expect(spoken()).toContain("99.94% used, exact fraction 1499/1500.");
  });

  it("explains one zero row without claiming exclusivity", () => {
    start("5", "Yes");
    addDose("lidocaine", "1", "1.498");
    expect(volumes()).toEqual({
      lidocaine: ["0.00 ml", "0.00 ml"],
      lidocaine_with_adrenaline: ["0.00 ml", "0.00 ml"],
      levobupivacaine: ["0.01 ml", "0.01 ml", "0.00 ml", "0.00 ml"],
      ropivacaine: ["0.01 ml"],
    });
    expect(text()).not.toContain("All remaining volumes");
    fireEvent.click(row(/^Lidocaine 2%/));
    const notice = document.querySelector(".answer .notice")!;
    const focusedVolume = document.querySelector(".focused .remaining")!;
    expect(
      notice.compareDocumentPosition(focusedVolume) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    for (const words of [
      document.querySelector(".answer")?.textContent,
      spoken(),
    ]) {
      expect(words).toContain("Lidocaine 2% rounds down to 0.00 ml");
      expect(words).toContain("The exact limit has not been reached.");
      expect(words).not.toContain("All remaining volumes");
    }
    expect(text()).toContain(
      "Other formulations may still have a non-zero remaining volume.",
    );
    expect(text()).not.toContain("This applies to Lidocaine 2% only.");
    press("Back to all formulations");
    fireEvent.click(row(/^Levobupivacaine 0.1%/));
    expect(text()).not.toContain("rounds down to 0.00 ml");
  });

  it("labels 100.00% below the limit as rounded up", () => {
    // 1/22500 of the allowance is left, and one volume is above 0.00 ml.
    start("120", "Yes");
    addDose("lidocaine", "1", "35.9984");
    expect(volumes().levobupivacaine?.[0]).toBe("0.01 ml");
    for (const words of [
      document.querySelector(".share")?.textContent,
      spoken(),
    ]) {
      expect(words).toContain("100.00% used, rounded up from 22499/22500");
      expect(words).toContain("The exact limit has not been reached.");
      expect(words).not.toContain("All remaining volumes");
    }
    expect(limit()).toBeNull();
  });
});

describe("A6: steps that remove work", () => {
  const twoAndDraft = () => {
    start("70", "Yes");
    addDose("lidocaine", "1", "7");
    addDose("ropivacaine", "0.2", "10");
    addDose("levobupivacaine", "0.25", "");
    type("Volume (ml)", "3");
  };
  const decision = () => {
    const found = document.querySelectorAll('.decision[role="group"]');
    expect(found).toHaveLength(1);
    return found[0]?.textContent ?? "";
  };

  it("asks once before No clears the doses and the draft", () => {
    twoAndDraft();
    choose("No");
    expect(decision()).toContain(
      "This case has 2 doses recorded and an unsaved dose in the form.",
    );
    expect(focusId()).toBe("decision-keep");
    expect(screen.getByLabelText("Yes")).toHaveProperty("checked", true);
    expectNoVolume();

    press("Keep history");
    expect(document.querySelector(".decision")).toBeNull();
    expect(pane()).toBe("history");
    expect(focusId()).toBe("volume");
    expect(screen.getByLabelText("Yes")).toHaveProperty("checked", true);
    expect(doses()).toHaveLength(2);
    expect(screen.getByLabelText("Drug")).toHaveProperty(
      "value",
      "levobupivacaine",
    );
    expect(screen.getByLabelText("Volume (ml)")).toHaveProperty("value", "3");

    choose("No");
    press("Clear history and select No");
    expect(screen.getByLabelText("No")).toHaveProperty("checked", true);
    expect(doses()).toEqual([]);
    expect(screen.queryByLabelText("Drug")).toBeNull();
    expect(volumes()).toEqual(AT_70_KG);
  });

  it("asks for saved doses alone, and for a draft alone", () => {
    start("70", "Yes");
    type("Drug", "lidocaine");
    choose("No");
    expect(decision()).toContain("no recorded dose and an unsaved dose");
    press("Keep history");
    type("Strength (% w/v)", "1");
    type("Volume (ml)", "7");
    press("Save previous dose");
    choose("No");
    expect(decision()).toContain("1 dose recorded and no unsaved dose");
    press("Keep history");
    expect(volumes().lidocaine).toEqual(["14.00 ml", "7.00 ml"]);
    cleanup();

    // An empty form is no work.
    start("70", "Yes");
    choose("No");
    expect(volumes()).toEqual(AT_70_KG);
  });

  it("names the dose to remove, and the last one leaves no result", () => {
    start("70", "Yes");
    addDose("lidocaine", "1", "7");
    addDose("ropivacaine", "0.2", "10");
    press(/^Remove dose 2, Ropivacaine 0.2%, 10 ml/);
    expect(decision()).toContain("Remove Ropivacaine 0.2%, 10 ml?");
    expect(focusId()).toBe("decision-keep");
    expectNoVolume();
    press("Keep");
    expect(focusId()).toBe("remove-1");
    expect(doses()).toHaveLength(2);
    press(/^Remove dose 2/);
    press("Remove dose");
    expect(doses()).toEqual(["Lidocaine 1%, 7 ml"]);
    expect(volumes().lidocaine).toEqual(["14.00 ml", "7.00 ml"]);

    press(/^Remove dose 1/);
    expect(decision()).toContain("This is the only recorded dose.");
    expect(document.activeElement?.textContent).toBe("Keep");
    press("Remove dose");
    expect(screen.getByLabelText("Yes")).toHaveProperty("checked", true);
    expect(doses()).toEqual([]);
    expectNoVolume();
    expect(text()).toContain("Record each previous dose");

    // Removing the last dose while Unknown is selected moves focus to the question.
    addDose("lidocaine", "1", "7");
    choose("Unknown");
    press(/^Remove dose 1/);
    press("Remove dose");
    expect(doses()).toEqual([]);
    expect(focusId()).toBe("question");
    expectNoVolume();
  });

  it("clears the doses, keeps the weight and asks the question again", () => {
    twoAndDraft();
    press("Clear doses");
    expect(decision()).toContain(
      "2 doses recorded, and an unsaved dose in the form.",
    );
    press("Keep doses");
    expect(doses()).toHaveLength(2);
    press("Clear doses");
    press("Clear all doses");
    expect(screen.getByLabelText(/^Weight/)).toHaveProperty("value", "70");
    expect(screen.getByLabelText("Yes")).toHaveProperty("checked", false);
    expect(doses()).toEqual([]);
    expectNoVolume();
  });

  it("asks before a new case, and then clears everything", () => {
    twoAndDraft();
    press("New case");
    expect(decision()).toContain("This clears the weight, the 4-hour answer");
    expectNoVolume();
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(focusId()).toBe("new-case");
    expect(screen.getByLabelText("Volume (ml)")).toHaveProperty("value", "3");
    press("New case");
    press("Clear and start new case");
    expect(screen.getByLabelText(/^Weight/)).toHaveProperty("value", "");
    expect(focusId()).toBe("weight");
    expect(screen.queryByRole("button", { name: "New case" })).toBeNull();
    expectNoVolume();
  });
});

describe("A7: the rules and the test scenarios", () => {
  const SCENARIO = "Levobupivacaine never shows a negative volume";
  const tryIt = async (title: string) => {
    const item = screen
      .getByRole("heading", { level: 4, name: title })
      .closest<HTMLElement>("[data-scenario]")!;
    await act(async () => {
      fireEvent.click(
        within(item).getByRole("button", { name: "Try in calculator" }),
      );
    });
    await screen.findByLabelText(/^Weight/);
    return item.dataset.scenario;
  };
  const banner = () =>
    screen.queryByRole("complementary", { name: "Loaded scenario" })
      ?.textContent ?? null;
  /** A move in the browser history, which happy-dom does not do by itself. */
  const at = (state: unknown, href = "/") =>
    act(async () => {
      window.history.replaceState(state, "", href);
      window.dispatchEvent(new PopStateEvent("popstate"));
    });

  it("keeps the draft under the rules, and returns the focus", () => {
    start("70", "Yes");
    addDose("lidocaine", "1", "7");
    addDose("ropivacaine", "0.2", "10");
    press(/^Edit dose 1/);
    type("Volume (ml)", "8");
    press("Rules");
    expect(screen.getByRole("heading", { level: 1, name: "Rules" })).toBe(
      document.activeElement,
    );
    const rules = document.getElementById("rules")!;
    const [calculator] = engine.catalog.calculators;
    for (const words of [
      calculator!.reference_data.fixed_limit_warning,
      "No adjustment for patient factors or injection site.",
      "Levobupivacaine20.1, 0.125, 0.25, 0.5",
      "Maximum dose (mg) = weight (kg) × limit (mg/kg)",
      "round down to 2 decimal places; used percentages round up",
      "British National Formulary",
      `Rules v${calculator!.version} · Calculated locally · Feedback`,
    ])
      expect(rules.textContent).toContain(words);
    const link = (name: string) =>
      within(rules).getByRole("link", { name }).getAttribute("href");
    expect(link("Scenarios & verification")).toBe("/docs/");
    expect(link("Rust API")).toBe("/docs/api/");
    expect(link("Feedback")).toBe(`mailto:${calculator!.feedback_email}`);
    // The calculator is out of reach under the rules.
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();

    press("Back to calculator");
    expect(document.activeElement).toBe(
      screen.getByRole("button", { name: "Rules" }),
    );
    expect(screen.getByLabelText("Volume (ml)")).toHaveProperty("value", "8");
    press("Cancel");
    expect(doses()).toEqual(["Lidocaine 1%, 7 ml", "Ropivacaine 0.2%, 10 ml"]);
  });

  it("keeps a test scenario apart from the working case", async () => {
    start("64", "Yes");
    addDose("lidocaine", "1", "7");
    addDose("ropivacaine", "0.2", "");
    type("Volume (ml)", "9");
    await go("/docs/", "Scenarios & formulas");
    const id = await tryIt(SCENARIO);
    expect(window.history.state).toEqual({ mode: "example" });
    expect(window.location.href).not.toMatch(/70|levobupivacaine/i);
    expect(banner()).toContain(`Test scenario · ${SCENARIO}`);
    expect(document.querySelector(".answer .example-tag")?.textContent).toBe(
      "Test scenario · Test values, not a patient case",
    );
    expect(spoken()).toMatch(/^Test scenario\. Limit exceeded\./);
    expect(limit()).toContain("Limit exceeded · 142.86% used");
    expect(
      screen
        .getByRole("link", { name: "Back to scenario" })
        .getAttribute("href"),
    ).toBe(`/docs/#${id}`);
    type(/^Weight/, "80");
    expect(banner()).toContain(`Modified test scenario · ${SCENARIO}`);
    expect(document.querySelector(".answer .example-tag")?.textContent).toBe(
      "Modified test scenario · Test values, not a patient case",
    );
    expect(spoken()).toMatch(/^Modified test scenario\./);
    fireEvent.click(row(/^Lidocaine 1%/));
    expect(document.querySelector(".answer .example-tag")?.textContent).toBe(
      "Modified test scenario · Test values, not a patient case",
    );
    expect(spoken()).toMatch(/^Modified test scenario\./);
    press("Back to all formulations");

    await act(async () => press("Return to my case"));
    const mine = () => {
      expect(banner()).toBeNull();
      expect(screen.getByLabelText(/^Weight/)).toHaveProperty("value", "64");
      expect(doses()).toEqual(["Lidocaine 1%, 7 ml"]);
      expect(screen.getByLabelText("Volume (ml)")).toHaveProperty("value", "9");
      expectNoVolume();
    };
    mine();
    expect(window.history.state).toBeNull();
    await at({ mode: "example" });
    expect(banner()).toContain("Modified test scenario");
    expect(screen.getByLabelText(/^Weight/)).toHaveProperty("value", "80");
    await at(null);
    mine();

    await at({ mode: "example" });
    press("New case");
    expect(text()).toContain("your own case");
    await act(async () => press("Clear and start new case"));
    const blank = () => {
      expect(banner()).toBeNull();
      expect(screen.getByLabelText(/^Weight/)).toHaveProperty("value", "");
      expect(doses()).toEqual([]);
      expectNoVolume();
    };
    blank();
    expect(focusId()).toBe("weight");
    await at({ mode: "example" });
    blank();
    expect(window.history.state).toBeNull();
  });

  it("has no example after a reload, and stores no case", () => {
    window.history.replaceState({ mode: "example" }, "", "/");
    start("70", "No");
    expect(banner()).toBeNull();
    expect(window.history.state).toBeNull();
    expect(localStorage).toHaveLength(0);
    expect(sessionStorage).toHaveLength(0);
  });

  it("repairs a refused dose of a scenario", async () => {
    open();
    await go("/docs/", "Scenarios & formulas");
    await tryIt("A drug that is not in the calculator is refused");
    expect(text()).toContain("Bupivacaine is not a drug in this calculator.");
    expect(text()).toContain("Correct or remove this dose");
    expectNoVolume();
    press(/^Edit dose 1/);
    fillDose("lidocaine", "1", "7");
    press("Save changes");
    expect(volumes().lidocaine).toHaveLength(2);
    expect(banner()).toContain("Modified test scenario");
  });
});

describe("A8: one step for one action", () => {
  it("saves one dose for two submits of the same form", () => {
    start("70", "Yes");
    fillDose("lidocaine", "1", "7");
    const save = screen.getByRole("button", { name: "Save previous dose" });
    const form = save.closest("form")!;
    act(() => {
      for (let count = 0; count < 3; count++)
        form.dispatchEvent(
          new Event("submit", { bubbles: true, cancelable: true }),
        );
    });
    expect(doses()).toEqual(["Lidocaine 1%, 7 ml"]);
    fireEvent.click(save);
    expect(doses()).toHaveLength(1);
  });

  it("ignores the second click of a double click", () => {
    start("70", "No");
    fireEvent.click(row(/^Lidocaine 1%/), { detail: 2 });
    expect(document.querySelector(".focused")).toBeNull();
    fireEvent.click(row(/^Lidocaine 1%/), { detail: 1 });
    expect(document.querySelector(".focused")).not.toBeNull();
  });

  it("keeps the case and the draft through a change of theme", () => {
    start("70", "Yes");
    addDose("lidocaine", "1", "7");
    addDose("ropivacaine", "0.2", "");
    type("Volume (ml)", "9");
    press("Dark theme");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(screen.getByLabelText("Volume (ml)")).toHaveProperty("value", "9");
    expect(doses()).toEqual(["Lidocaine 1%, 7 ml"]);
    expect(Object.keys(localStorage)).toEqual(["clinical-calc-theme"]);
    cleanup();
    open();
    press("Light theme");
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(screen.getByLabelText(/^Weight/)).toHaveProperty("value", "");
  });

  it("goes to the recorded doses and back from the bar", () => {
    start("70", "Yes");
    addDose("lidocaine", "1", "7");
    const bar = document.querySelector(".doses-bar")!;
    expect(bar.querySelector("p")?.textContent).toBe(
      "70 kg · 1 dose recorded · 33.34% used · 66.66% remaining",
    );
    press("Manage doses");
    expect([pane(), focusId()]).toEqual(["history", "history"]);
    press("Back to results");
    expect([pane(), focusId()]).toEqual(["results", "volumes"]);
    press("Manage doses");
    // An open form or question has its own two answers, and no way around them.
    press(/^Edit dose 1/);
    expect(
      screen.queryByRole("button", { name: "Back to results" }),
    ).toBeNull();
    press("Cancel");
    expect([pane(), focusId()]).toEqual(["history", "edit-0"]);
    press(/^Remove dose 1/);
    expect(
      screen.queryByRole("button", { name: "Back to results" }),
    ).toBeNull();
    press("Keep");
    press("Back to results");
    expect(volumes().lidocaine).toEqual(["14.00 ml", "7.00 ml"]);
  });
});

describe("A9: a failure", () => {
  const broken = (evaluate: ClinicalCalcEngine["evaluate"]) =>
    Object.create(engine, {
      catalog: { value: engine.catalog },
      evaluate: { value: evaluate },
    }) as ClinicalCalcEngine;

  it("replaces the page when the engine fails, and shows no volume", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    render(
      <App
        engine={broken(() => {
          throw new Error("unreachable");
        })}
      />,
    );
    expect(screen.getByRole("alert").textContent).toContain("unreachable");
    expect(document.querySelectorAll(".remaining")).toHaveLength(0);
    cleanup();
    render(<Failure error={new Error("HTTP 404")} />);
    expect(screen.getByRole("alert").textContent).toContain("HTTP 404");
  });

  it("removes the case when the engine fails during a save", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    let fails = false;
    render(
      <App
        engine={broken(((id: string, input: object) => {
          if (fails) throw new Error("trap");
          return engine.evaluate(id, input);
        }) as ClinicalCalcEngine["evaluate"])}
      />,
    );
    type(/^Weight/, "70");
    choose("Yes");
    fillDose("lidocaine", "1", "7");
    fails = true;
    press("Save previous dose");
    expect(screen.getByRole("alert").textContent).toContain("trap");
    expect(document.querySelectorAll(".remaining")).toHaveLength(0);
    expect(doses()).toEqual([]);
  });
});

describe("top bar", () => {
  it("has the name, the rules and the theme on the calculator", () => {
    open();
    const [calculator] = bundle.catalog.calculators;
    const bar = document.querySelector<HTMLElement>(".masthead")!;
    expect(bar.querySelector(".brand")?.textContent).toBe(
      "Local anaesthetic calculator",
    );
    expect(
      within(bar)
        .getAllByRole("button")
        .map((button) => button.textContent),
    ).toEqual(["Rules", "Dark"]);
    expect(within(bar).queryAllByRole("link")).toEqual([]);
    expect(screen.getByRole("link", { name: "Feedback" })).toHaveProperty(
      "href",
      "mailto:annawilkinson@doctors.org.uk",
    );
    expect(document.querySelector("footer")?.textContent).toBe(
      `Rules v${calculator?.version} · Calculated locally · Feedback`,
    );
  });

  it("has the links between the views on the docs", async () => {
    open();
    await go("/docs/", "Scenarios & formulas");
    const views = within(screen.getByRole("navigation", { name: "Views" }));
    expect(views.getAllByRole("link").map((link) => link.textContent)).toEqual([
      "Calculator",
      "Scenarios & formulas",
    ]);
    expect(screen.queryByRole("button", { name: "Rules" })).toBeNull();
  });

  it("offers a choice when there is more than one calculator", () => {
    const [first] = engine.catalog.calculators;
    const calculators = [
      first!,
      { ...first!, id: "other", name: "Other calculator", short_name: "Other" },
    ];
    const two = Object.create(engine, {
      catalog: { value: { ...engine.catalog, calculators } },
      evaluate: { value: engine.evaluate.bind(engine) },
    }) as ClinicalCalcEngine;
    render(<App engine={two} />);
    expect(document.querySelector(".brand")?.textContent).toBe(
      "Clinical calculators",
    );
    press("Other");
    expect(text()).toContain("This calculator has no form on this page yet.");
    press("Local anaesthetic");
    expect(screen.getByLabelText(/^Weight/)).toBeTruthy();
  });
});

describe("addresses", () => {
  const address = () => window.location.pathname + window.location.hash;
  const at = (href: string) => {
    window.history.replaceState(null, "", href);
    return open();
  };

  it.each([
    ["/", "Local anaesthetic calculator", "Local anaesthetic calculator"],
    [
      "/docs/",
      "Scenarios & formulas",
      "Scenarios & formulas - Local anaesthetic calculator",
    ],
    [
      "/docs",
      "Scenarios & formulas",
      "Scenarios & formulas - Local anaesthetic calculator",
    ],
    [
      "/docs/api/",
      "Rust API and architecture",
      "Rust API - Local anaesthetic calculator",
    ],
    [
      "/docs/api",
      "Rust API and architecture",
      "Rust API - Local anaesthetic calculator",
    ],
  ])("opens %s", async (href, heading, title) => {
    at(href);
    await screen.findByRole("heading", { level: 1, name: heading });
    expect(document.title).toBe(title);
    expect(address()).toBe(href);
  });

  it.each([
    ["/#/", "/"],
    ["/#/verification", "/docs/"],
    ["/#/verification/how", "/docs/#how-it-works"],
    ["/#/verification/scenarios", "/docs/#bdd-specs"],
    ["/#/verification/fixes", "/docs/#bdd-specs"],
    ["/#/verification/safety", "/docs/#safety"],
    ["/#/api", "/docs/api/"],
    ["/#/api/wasm", "/docs/api/#wasm-abi"],
    ["/#/api/new", "/docs/api/#new"],
  ])("replaces the old address %s", async (old, href) => {
    const steps = window.history.length;
    at(old);
    await screen.findByRole("heading", { level: 1 });
    expect(address()).toBe(href);
    expect(window.history.length).toBe(steps);
    const id = href.split("#")[1];
    if (id) await waitFor(() => expect(document.activeElement?.id).toBe(id));
  });

  it("follows the links without a load, and keeps the form", async () => {
    open();
    type(/^Weight/, "70");
    // False when the page took the click, true when the browser must load.
    const click = async (name: string) => {
      let load = true;
      await act(async () => {
        load = fireEvent.click(screen.getByRole("link", { name }));
      });
      return load;
    };
    press("Rules");
    expect(await click("Scenarios & verification")).toBe(false);
    await screen.findByRole("heading", {
      name: "Scenarios & formulas",
      level: 1,
    });
    expect(address()).toBe("/docs/");
    expect(await click("Safety checks")).toBe(false);
    expect(address()).toBe("/docs/#safety");
    expect(document.activeElement?.id).toBe("safety");
    expect(document.activeElement).toHaveProperty("open", true);
    expect(await click("Rust API")).toBe(false);
    await screen.findByRole("heading", { name: /^Rust API/, level: 1 });
    expect(address()).toBe("/docs/api/");
    expect(await click("Calculator")).toBe(false);
    expect(address()).toBe("/");
    expect(screen.getByLabelText(/^Weight/)).toHaveProperty("value", "70");
  });

  it("leaves a click for a new tab to the browser", () => {
    open();
    press("Rules");
    const link = screen.getByRole("link", { name: "Scenarios & verification" });
    // Stops happy-dom from a load, after the page saw the click.
    const seen: boolean[] = [];
    const stop = (event: Event) => {
      seen.push(event.defaultPrevented);
      event.preventDefault();
    };
    window.addEventListener("click", stop);
    fireEvent.click(link, { ctrlKey: true });
    fireEvent.click(link, { metaKey: true });
    window.removeEventListener("click", stop);
    expect(seen).toEqual([false, false]);
    expect(address()).toBe("/");
  });
});

describe("verification", () => {
  const scenarios = () => document.querySelectorAll("[data-scenario]").length;

  it("lists every scenario and invariant, with honest words", async () => {
    open();
    await go("/docs/", "Scenarios & formulas");
    expect(document.querySelector(".summary")?.textContent?.trim()).toBe(
      "65 scenarios passed · 318 steps · 9 proofs of the Lean model · 8 safety checks · 231,245 cases",
    );
    expect(document.getElementById("safety")).toHaveProperty("open", false);
    expect(
      [...document.querySelectorAll("main h2")].map((item) => item.textContent),
    ).toEqual([
      "Scenarios",
      "Formulary & calculation",
      "Formal proofs",
      "Safety checks",
      "Sources",
    ]);
    expect(text()).toContain(bundle.invariant_method);
    expect(scenarios()).toBe(65);
    for (const invariant of bundle.invariants) {
      const row = document.querySelector(`[data-invariant="${invariant.id}"]`);
      expect(row?.textContent).toContain(invariant.plain_english_claim);
      expect(row?.textContent).toContain(invariant.mathematical_statement);
      expect(row?.textContent).toContain(
        invariant.cases_checked.toLocaleString("en-GB"),
      );
    }
  });

  it("lists every formal proof with its axioms and the limits of the proofs", async () => {
    open();
    await go("/docs/", "Scenarios & formulas");
    const part = document.getElementById("formal-proofs")!;
    expect(part).toHaveProperty("open", false);
    await go("/docs/#formal-proofs", "Scenarios & formulas");
    await waitFor(() => expect(document.activeElement).toBe(part));
    expect(part).toHaveProperty("open", true);

    const proofs = bundle.formal_proofs;
    expect(part.textContent).toContain(
      `Checked by ${proofs.prover} ${proofs.prover_version}. No proof has a gap (sorry). ` +
        `Allowed axioms: ${proofs.allowed_axioms.join(", ")}.`,
    );
    expect(part.textContent).toContain(proofs.trust_boundary);
    const rows = [...part.querySelectorAll<HTMLElement>("[data-theorem]")];
    expect(rows).toHaveLength(9);
    expect(bundle.summary.formal_theorems).toBe(9);
    for (const [index, theorem] of proofs.theorems.entries()) {
      const row = rows[index]!;
      expect(row.dataset.theorem).toBe(theorem.id);
      expect(within(row).getByRole("heading").textContent).toBe(theorem.name);
      expect(row.querySelector(".status-good")?.textContent).toBe("Passed");
      expect(row.textContent).toContain(theorem.plain_english_claim);
      expect(row.textContent).toContain(theorem.mathematical_statement);
      expect(theorem.lean_type.trim().length).toBeGreaterThan(0);
      expect(row.querySelector(".note")?.textContent).toBe(
        `Lean theorem ${theorem.symbol} · Axioms used: ${theorem.axioms.join(", ") || "none"}`,
      );
    }
  });

  it("shows no green result when the engine is not the verified one", async () => {
    open();
    await go("/docs/", "Scenarios & formulas");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(document.querySelectorAll(".status-good").length).toBeGreaterThan(0);
    cleanup();

    const catalog = structuredClone(engine.catalog);
    catalog.calculators[0]!.reference_data.formulary[0]!.max_mg_per_kg = "4.5";
    const other = Object.create(engine, {
      catalog: { value: catalog },
      evaluate: { value: engine.evaluate.bind(engine) },
    }) as ClinicalCalcEngine;
    render(<App engine={other} />);
    await screen.findByRole("heading", { level: 1 });
    expect(screen.getByRole("alert").textContent).toContain(
      "The loaded WebAssembly build does not match the verification bundle",
    );
    expect(document.querySelectorAll(".status-good")).toHaveLength(0);
    expect(document.querySelector(".summary")?.textContent).not.toContain(
      "passed",
    );
  });

  it("compares the catalogue without the order of its keys", () => {
    const { engine_version, calculators } = engine.catalog;
    expect(isVerified({ calculators, engine_version })).toBe(true);
    expect(isVerified({ calculators, engine_version: "0" })).toBe(false);
  });

  it("shows the formulary of the engine and the equations", async () => {
    open();
    await go("/docs/", "Scenarios & formulas");
    const how = document.getElementById("how-it-works")!;
    expect(
      [...how.querySelectorAll("tbody tr")].map((row) =>
        [...row.children].map((cell) => cell.textContent),
      ),
    ).toEqual([
      ["Lidocaine", "3", "1, 2"],
      ["Lidocaine with Adrenaline", "7", "1, 2"],
      ["Levobupivacaine", "2", "0.1, 0.125, 0.25, 0.5"],
      ["Ropivacaine", "3", "0.2"],
    ]);
    expect(how.textContent).toContain(
      "Weight 5–120 kg · Previous doses (all routes) within 4 hours",
    );
    expect(how.querySelectorAll(".equations li")).toHaveLength(6);
  });

  it("filters by file and by words, and opens the steps", async () => {
    open();
    await go("/docs/", "Scenarios & formulas");
    for (const [name, count] of [
      ["Single agent", 11],
      ["Cumulative", 9],
      ["Boundaries", 31],
      ["Regression", 14],
    ] as const) {
      choose(name);
      expect(scenarios(), name).toBe(count);
    }
    choose("All");
    type("Search scenarios", "negative levobupivacaine");
    expect(scenarios()).toBeGreaterThan(0);
    expect(scenarios()).toBeLessThan(65);
    type("Search scenarios", "no such words");
    expect(text()).toContain("No scenario has these words.");
    type("Search scenarios", "");
    press("Expand all");
    const all =
      document.querySelectorAll<HTMLDetailsElement>("#bdd-specs details");
    expect([...all].every((item) => item.open)).toBe(true);
  });
});

describe("reference", () => {
  it("shows the interfaces, the schemas and the example", async () => {
    open();
    await go("/docs/api/", "Rust API and architecture");
    for (const { name } of bundle.api_reference.pipeline)
      expect(screen.getByRole("rowheader", { name })).toBeTruthy();
    for (const { signature } of bundle.api_reference.wasm_abi.exports)
      expect(text()).toContain(signature);
    const trait = document.querySelector<HTMLDetailsElement>(
      '[data-item="engine::ClinicalCalculator"] details',
    );
    expect(trait?.open).toBe(true);
    expect(trait?.textContent).toContain("fn evaluate_json(&self");
    expect(text()).toContain("impl ClinicalCalculator for DoseToVolume");
    const code = () =>
      screen.getByRole("region", { name: "Local anaesthetic" }).textContent;
    expect(code()).toContain("Local anaesthetic request");
    choose("Result");
    expect(code()).toContain("Local anaesthetic result");
  });

  it("keeps each other part closed until a link opens it", async () => {
    open();
    await go("/docs/api/", "Rust API and architecture");
    const parts = () =>
      Object.fromEntries(
        [...document.querySelectorAll<HTMLDetailsElement>(".part")].map(
          (part) => [part.id, part.open],
        ),
      );
    const closed = {
      architecture: false,
      pipeline: false,
      "wasm-abi": false,
      schema: false,
      new: false,
    };
    expect(parts()).toEqual(closed);
    await act(async () => {
      fireEvent.click(screen.getByRole("link", { name: "JSON Schemas" }));
    });
    expect(parts()).toEqual({ ...closed, schema: true });
    expect(document.activeElement?.id).toBe("schema");
  });

  it("filters the items by kind, module and words", async () => {
    open();
    await go("/docs/api/", "Rust API and architecture");
    const items = () =>
      [...document.querySelectorAll<HTMLElement>("[data-item]")].map(
        (item) => item.dataset.item,
      );
    const { traits, types, functions, constants } = bundle.api_reference;
    expect(items()).toHaveLength(
      traits.length + types.length + functions.length + constants.length,
    );
    choose("Traits");
    expect(items()).toEqual([
      "engine::ClinicalCalculator",
      "gherkin::ScenarioWorld",
    ]);
    choose("Types");
    type("Module", "rational");
    expect(items()).toEqual(["rational::RationalError", "rational::Rational"]);
    type("Search the interface", "floor_hundredths");
    expect(items()).toEqual(["rational::Rational"]);
  });
});
