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
const addDose = (drug: string, strength: string, volume: string) => {
  type("Drug", drug);
  type("Concentration (% w/v)", strength);
  type("Volume (ml)", volume);
  press("Add dose");
};
/** The remaining volumes on the page, for each drug. */
const volumes = () =>
  Object.fromEntries(
    [...document.querySelectorAll<HTMLElement>("[data-drug]")].map((card) => [
      card.dataset.drug,
      [...card.querySelectorAll(".remaining")].map((cell) =>
        cell.textContent?.trim(),
      ),
    ]),
  );
const text = () => document.body.textContent ?? "";

describe("calculator", () => {
  it("shows no volume before the weight and the 4-hour answer", () => {
    open();
    expect(text()).toContain("Enter the patient weight");
    type(/Patient weight/, "70");
    expect(text()).toContain("Answer the 4-hour question");
    expect(volumes()).toEqual({});
    choose("No");
    expect(volumes()).toEqual({
      lidocaine: ["21.00 ml", "10.50 ml"],
      lidocaine_with_adrenaline: ["49.00 ml", "24.50 ml"],
      levobupivacaine: ["140.00 ml", "112.00 ml", "56.00 ml", "28.00 ml"],
      ropivacaine: ["105.00 ml"],
    });
  });

  it("has the disclaimer, the feedback address and the fixed-limit warning", () => {
    open();
    const [calculator] = bundle.catalog.calculators;
    expect(text()).toContain(calculator?.disclaimer);
    expect(
      screen.getByRole("link", { name: "Send feedback to Anna" }),
    ).toHaveProperty("href", "mailto:annawilkinson@doctors.org.uk");
    type(/Patient weight/, "80");
    choose("No");
    const answer = screen.getByRole("region", {
      name: "Weight-based remaining volumes",
    });
    for (const words of [
      "weight-based mg/kg limits only",
      "do not enforce fixed adult single-dose product limits",
      "levobupivacaine 150 mg",
      "lidocaine with adrenaline 500 mg",
      "plain lidocaine 200 mg",
      "SmPC",
    ])
      expect(answer.textContent).toContain(words);
    expect(text()).not.toMatch(/safe (remaining )?volume/i);
  });

  it("refuses a weight outside the limits and removes the volumes", () => {
    open();
    type(/Patient weight/, "70");
    choose("No");
    for (const weight of ["121", "4.99", "seventy", "-70"]) {
      type(/Patient weight/, weight);
      const box = screen.getByLabelText(/Patient weight/);
      expect(box.getAttribute("aria-invalid")).toBe("true");
      const note = box.getAttribute("aria-describedby") ?? "";
      expect(document.getElementById(note)?.textContent).toBe(
        "Please enter a weight between 5 and 120 kg",
      );
      expect(volumes(), weight).toEqual({});
    }
  });

  it("follows the doses: refusal, share, maximum, removal and reset", () => {
    open();
    type(/Patient weight/, "70");
    choose("Yes");
    expect(text()).toContain(
      "Please enter each local anaesthetic dose given in the last 4 hours",
    );
    expect(volumes()).toEqual({});

    addDose("lidocaine", "1", "7");
    expect(screen.getByRole("meter").getAttribute("aria-valuetext")).toBe(
      "33.34% used, 66.66% remaining",
    );
    expect(text()).toContain("70 mg");
    expect(volumes()).toMatchObject({
      lidocaine: ["14.00 ml", "7.00 ml"],
      lidocaine_with_adrenaline: ["32.66 ml", "16.33 ml"],
      ropivacaine: ["70.00 ml"],
    });

    addDose("levobupivacaine", "0.5", "28");
    expect(screen.getByRole("alert").textContent).toContain(
      "MAX DOSE EXCEEDED",
    );
    expect(Object.values(volumes()).flat()).toEqual(
      Array(9).fill("0.00 ml MAX DOSE EXCEEDED"),
    );
    expect(text()).not.toMatch(/-\d+\.\d+ ml/);

    press(/^Remove dose 2, Levobupivacaine 0.5%/);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(volumes().lidocaine).toEqual(["14.00 ml", "7.00 ml"]);

    press("Clear doses");
    expect(volumes()).toEqual({});
    expect(text()).toContain("Please enter each local anaesthetic dose");
    press("Reset");
    expect(screen.getByLabelText(/Patient weight/)).toHaveProperty("value", "");
    expect(text()).toContain("Enter the patient weight");
  });

  it("tells the maximum from a larger dose, and from a share that rounds to 100%", () => {
    open();
    type(/Patient weight/, "70");
    choose("Yes");
    addDose("lidocaine", "1", "21");
    expect(screen.getByRole("alert").textContent).toContain(
      "MAXIMUM DOSE REACHED",
    );
    expect(screen.getByRole("alert").textContent).toContain(
      "Do not give further local anaesthetic",
    );
    expect(text()).not.toContain("MAX DOSE EXCEEDED");
    expect(Object.values(volumes()).flat()).toEqual(
      Array(9).fill("0.00 ml MAXIMUM DOSE REACHED"),
    );

    press("Clear doses");
    addDose("lidocaine", "1", "21.01");
    expect(screen.getByRole("alert").textContent).toContain(
      "MAX DOSE EXCEEDED",
    );
    expect(screen.getByRole("alert").textContent).toContain(
      "systemic toxicity",
    );
    expect(text()).not.toContain("MAXIMUM DOSE REACHED");

    press("Clear doses");
    addDose("lidocaine", "1", "20.999");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(document.querySelector(".budget-words")?.textContent).toContain(
      "100.00% used (rounded up: the exact share 20999/21000 is less than 100%)",
    );
    expect(text()).toContain("Below the weight-based maximum");

    press("Clear doses");
    addDose("lidocaine", "1", "7");
    expect(text()).not.toContain("rounded up:");
  });

  it("hides the volumes while a second dose is not added, until it is discarded", () => {
    open();
    type(/Patient weight/, "70");
    choose("Yes");
    addDose("lidocaine", "1", "7");
    const first = volumes();
    expect(first.lidocaine).toEqual(["14.00 ml", "7.00 ml"]);
    const paused = () => {
      expect(volumes()).toEqual({});
      expect(screen.queryByRole("meter")).toBeNull();
      expect(text()).toContain("Results are paused");
    };
    const discard = () => {
      press("Discard draft");
      expect(volumes()).toEqual(first);
      expect(text()).not.toContain("Results are paused");
      expect(screen.getByLabelText("Volume (ml)")).toHaveProperty("value", "");
      expect(document.activeElement?.id).toBe("volumes");
    };

    // A volume that is typed and not added.
    type("Volume (ml)", "10");
    paused();
    discard();

    // A volume that the engine refuses.
    addDose("levobupivacaine", "0.25", "ten");
    expect(text()).toContain("Dose 2: please enter a volume");
    paused();
    discard();
    expect(text()).not.toContain("Dose 2: please enter a volume");

    // A failed add without a volume stays open after a change.
    press("Add dose");
    paused();
    type("Drug", "ropivacaine");
    paused();
    type("Volume (ml)", "abc");
    type("Volume (ml)", "");
    paused();
    discard();

    // The answer "No" hides the form, and not the notice.
    type("Volume (ml)", "10");
    choose("No");
    paused();
    choose("Yes");
    paused();
    press("Add dose");
    expect(text()).not.toContain("Results are paused");
    expect(volumes().lidocaine).not.toEqual(first.lidocaine);
  });

  it("offers the strengths of the drug, and picks the only one", () => {
    open();
    choose("Yes");
    const strength = screen.getByLabelText<HTMLSelectElement>(/Concentration/);
    expect(strength.disabled).toBe(true);
    type("Drug", "levobupivacaine");
    expect([...strength.options].map((option) => option.value)).toEqual([
      "",
      "0.1",
      "0.125",
      "0.25",
      "0.5",
    ]);
    type("Drug", "ropivacaine");
    expect(strength.value).toBe("0.2");
  });

  it("does not add a dose that the engine refuses, and warns about a dose in the form", () => {
    open();
    type(/Patient weight/, "70");
    choose("Yes");
    addDose("lidocaine", "1", "0");
    expect(text()).toContain("please enter a volume greater than 0 ml.");
    expect(
      screen.getByLabelText("Volume (ml)").getAttribute("aria-invalid"),
    ).toBe("true");
    expect(text()).toContain("No dose is recorded.");
    type("Volume (ml)", "7");
    expect(text()).toContain("This dose does not count yet");
    press("Add dose");
    expect(text()).not.toContain("This dose does not count yet");
  });

  it("does not hide recorded doses behind the answer No", () => {
    open();
    type(/Patient weight/, "70");
    choose("Yes");
    addDose("lidocaine", "1", "7");
    choose("No");
    expect(volumes()).toEqual({});
    expect(text()).toContain("but doses are recorded");
    press("Clear doses");
    expect(volumes().lidocaine).toEqual(["21.00 ml", "10.50 ml"]);
  });

  it("changes and keeps the theme", () => {
    open();
    press("Dark theme");
    expect(document.documentElement.dataset.theme).toBe("dark");
    cleanup();
    open();
    press("Light theme");
    expect(document.documentElement.dataset.theme).toBe("light");
  });

  it("replaces the page when the engine fails, and shows no volume", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const broken = Object.create(engine, {
      catalog: { value: engine.catalog },
      evaluate: {
        value: () => {
          throw new Error("unreachable");
        },
      },
    }) as ClinicalCalcEngine;
    render(<App engine={broken} />);
    expect(screen.getByRole("alert").textContent).toContain("unreachable");
    expect(volumes()).toEqual({});
    cleanup();
    render(<Failure error={new Error("HTTP 404")} />);
    expect(screen.getByRole("alert").textContent).toContain("HTTP 404");
  });
});

describe("addresses", () => {
  const address = () => window.location.pathname + window.location.hash;
  const at = (href: string) => {
    window.history.replaceState(null, "", href);
    return open();
  };

  it.each([
    [
      "/",
      "Local Anaesthetic Dosing Calculator",
      "Local Anaesthetic Calculator - lacalc",
    ],
    [
      "/docs/",
      "How this calculator is verified",
      "Verification & BDD Docs - Clinical calculators",
    ],
    [
      "/docs",
      "How this calculator is verified",
      "Verification & BDD Docs - Clinical calculators",
    ],
    [
      "/docs/api/",
      "Rust API and architecture",
      "Rust API & Architecture - Clinical calculators",
    ],
    [
      "/docs/api",
      "Rust API and architecture",
      "Rust API & Architecture - Clinical calculators",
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
    type(/Patient weight/, "70");
    // False when the page took the click, true when the browser must load.
    const click = async (name: string) => {
      let load = true;
      await act(async () => {
        load = fireEvent.click(screen.getByRole("link", { name }));
      });
      return load;
    };
    expect(await click("Docs & Verification")).toBe(false);
    await screen.findByRole("heading", { name: /is verified$/, level: 1 });
    expect(address()).toBe("/docs/");
    expect(await click("Systematic safety checks")).toBe(false);
    expect(address()).toBe("/docs/#safety");
    expect(document.activeElement?.id).toBe("safety");
    expect(await click("Rust API")).toBe(false);
    await screen.findByRole("heading", { name: /^Rust API/, level: 1 });
    expect(address()).toBe("/docs/api/");
    expect(await click("Calculator")).toBe(false);
    expect(address()).toBe("/");
    expect(screen.getByLabelText(/Patient weight/)).toHaveProperty(
      "value",
      "70",
    );
  });

  it("leaves a click for a new tab to the browser", () => {
    open();
    const link = screen.getByRole("link", { name: "Docs & Verification" });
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
    await go("/docs/", "How this calculator is verified");
    expect(text()).toContain("65 scenarios (318 steps)");
    expect(text()).toContain("8 systematic safety checks (202,711 cases)");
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

  it("shows no green result when the engine is not the verified one", async () => {
    open();
    await go("/docs/", "How this calculator is verified");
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
  });

  it("compares the catalogue without the order of its keys", () => {
    const { engine_version, calculators } = engine.catalog;
    expect(isVerified({ calculators, engine_version })).toBe(true);
    expect(isVerified({ calculators, engine_version: "0" })).toBe(false);
  });

  it("shows an example that the engine calculated", async () => {
    open();
    await go("/docs/", "How this calculator is verified");
    const how = document.getElementById("how-it-works")?.textContent;
    for (const part of [
      "210.00 mg",
      "70 mg",
      "1/3",
      "2/3",
      "98/3 ml",
      "32.66 ml",
      "33.34%",
    ])
      expect(how).toContain(part);
  });

  it("filters by file and by words, and opens the steps", async () => {
    open();
    await go("/docs/", "How this calculator is verified");
    for (const [name, count] of [
      ["Single agent", 11],
      ["Cumulative", 9],
      ["Safety boundaries", 31],
      ["Regression fixes", 14],
    ] as const) {
      choose(name);
      expect(scenarios(), name).toBe(count);
    }
    choose("All");
    type("Search the scenarios", "negative levobupivacaine");
    expect(scenarios()).toBeGreaterThan(0);
    expect(scenarios()).toBeLessThan(65);
    type("Search the scenarios", "no such words");
    expect(text()).toContain("No scenario has these words.");
    type("Search the scenarios", "");
    press("Open all steps");
    const all =
      document.querySelectorAll<HTMLDetailsElement>("#bdd-specs details");
    expect([...all].every((item) => item.open)).toBe(true);
  });

  it("loads each kind of scenario in the calculator", async () => {
    open();
    await go("/docs/", "How this calculator is verified");
    const attempt = async (title: string) => {
      const row = screen
        .getByRole("heading", { level: 4, name: title })
        .closest<HTMLElement>("[data-scenario]")!;
      await act(async () => {
        fireEvent.click(
          within(row).getByRole("button", { name: "Try in calculator" }),
        );
      });
      await screen.findByLabelText(/Patient weight/);
      return row.dataset.scenario;
    };
    const id = await attempt("Levobupivacaine never shows a negative volume");
    expect(window.location.pathname + window.location.hash).toBe("/");
    expect(screen.getByLabelText(/Patient weight/)).toHaveProperty(
      "value",
      "70",
    );
    expect(screen.getByRole("alert").textContent).toContain("142.86%");
    expect(text()).toContain("Example loaded: Levobupivacaine never shows");
    expect(
      screen
        .getByRole("link", { name: "Back to the scenario" })
        .getAttribute("href"),
    ).toBe(`/docs/#${id}`);
    type(/Patient weight/, "80");
    expect(text()).toContain("no longer those of the example");
    press("Dismiss");
    expect(text()).not.toContain("Example loaded");

    await go(`/docs/#${id}`, "How this calculator is verified");
    await waitFor(() => expect(document.activeElement?.id).toBe(id));
    await attempt("A drug that is not in the calculator is refused");
    expect(text()).toContain("Bupivacaine is not a drug in this calculator.");
    expect(text()).toContain("Correct or remove this dose");
    expect(volumes()).toEqual({});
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
