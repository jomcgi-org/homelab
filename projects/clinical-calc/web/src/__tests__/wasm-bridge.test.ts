// @vitest-environment node
// The bridge on the real clinical_calc.wasm that Bazel built.
import { readFileSync } from "node:fs";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { bundle } from "../bundle";
import { ClinicalCalcEngine, MAX_INPUT_BYTES } from "../wasm/bridge";
import type {
  LocalAnaestheticRequest,
  LocalAnaestheticResult,
} from "../wasm/types";

const bytes = readFileSync("src/generated/clinical_calc.wasm");
let engine: ClinicalCalcEngine;
beforeAll(async () => {
  engine = await ClinicalCalcEngine.fromBytes(bytes);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const evaluate = (request: object) =>
  engine.evaluate<LocalAnaestheticResult>("local_anaesthetic", request);
const calculate = (request: LocalAnaestheticRequest) => {
  const answer = evaluate(request);
  if (!answer.ok) throw new Error(answer.error.message);
  return answer.result;
};
const remaining = (result: LocalAnaestheticResult) =>
  result.drugs.map((drug) =>
    drug.concentrations.map((volume) => volume.remaining_ml),
  );
const lidocaine = (volume_ml: string) => ({
  drug: "lidocaine",
  concentration_percent: "1",
  volume_ml,
});

describe("ClinicalCalcEngine", () => {
  it("has the catalogue of the verification bundle", () => {
    expect(engine.catalog).toEqual(bundle.catalog);
    expect(
      engine.catalog.calculators[0]?.reference_data.formulary.map((drug) => [
        drug.name,
        drug.max_mg_per_kg,
        drug.concentrations_percent,
      ]),
    ).toEqual([
      ["Lidocaine", "3", ["1", "2"]],
      ["Lidocaine with Adrenaline", "7", ["1", "2"]],
      ["Levobupivacaine", "2", ["0.1", "0.125", "0.25", "0.5"]],
      ["Ropivacaine", "3", ["0.2"]],
    ]);
  });

  it("gives the maximum volumes for 70 kg", () => {
    const result = calculate({ weight_kg: "70" });
    expect(remaining(result)).toEqual([
      ["21.00", "10.50"],
      ["49.00", "24.50"],
      ["140.00", "112.00", "56.00", "28.00"],
      ["105.00"],
    ]);
    expect(result.percent_used).toBe("0.00");
  });

  it("rounds a volume down and the used share up", () => {
    const result = calculate({
      weight_kg: "70",
      prior_doses: [lidocaine("7")],
    });
    expect(result.used_fraction_exact).toBe("1/3");
    expect(result.percent_used).toBe("33.34");
    expect(result.percent_remaining).toBe("66.66");
    const [plain, adrenaline] = result.drugs;
    expect(plain?.concentrations[0]?.remaining_ml).toBe("14.00");
    expect(adrenaline?.concentrations[0]?.remaining_ml_exact).toBe("98/3");
    expect(adrenaline?.concentrations[0]?.remaining_ml).toBe("32.66");
  });

  it("shows zero and no negative volume from the maximum on", () => {
    for (const [volume, status] of [
      ["21", "at_limit"],
      ["21.01", "exceeded"],
      ["30", "exceeded"],
      ["500", "exceeded"],
    ] as const) {
      const result = calculate({
        weight_kg: "70",
        prior_doses: [lidocaine(volume)],
      });
      expect(result.limit_status, volume).toBe(status);
      expect(result.max_dose_reached, volume).toBe(true);
      expect(result.max_dose_exceeded, volume).toBe(status === "exceeded");
      expect(new Set(remaining(result).flat())).toEqual(new Set(["0.00"]));
    }
  });

  it("returns each refusal with its code and field", () => {
    for (const [request, code, field, message] of [
      [
        { weight_kg: "121" },
        "invalid_weight",
        "weight_kg",
        "Please enter a weight between 5 and 120 kg",
      ],
      [
        { weight_kg: "seventy" },
        "invalid_weight",
        "weight_kg",
        "Please enter a weight between 5 and 120 kg",
      ],
      [
        { weight_kg: "70", prior_doses: [lidocaine("-5")] },
        "invalid_volume",
        "prior_doses[0].volume_ml",
        "Dose 1: please enter a volume greater than 0 ml.",
      ],
      [
        { weight_kg: "70", local_anaesthetic_in_last_4_hours: true },
        "inconsistent_history",
        "local_anaesthetic_in_last_4_hours",
        "Please enter each local anaesthetic dose given in the last 4 hours",
      ],
    ] as const)
      expect(evaluate(request)).toEqual({
        ok: false,
        error: { code, field, message },
      });
    const unknown = engine.evaluate("nothing", {});
    expect(!unknown.ok && unknown.error.code).toBe("unknown_calculator");
  });

  it("sends text outside ASCII without a change", () => {
    const answer = evaluate({
      weight_kg: "70",
      prior_doses: [{ ...lidocaine("1"), drug: "lidocaïne ½" }],
    });
    expect(!answer.ok && answer.error.message).toContain("lidocaïne ½");
  });

  it("gives the answer of the bundle for every scenario", () => {
    let scenarios = 0;
    for (const { scenarios: list } of bundle.features)
      for (const scenario of list) {
        scenarios += 1;
        const answer = evaluate(scenario.try_in_calculator);
        const refusal = scenario.steps.find(({ text }) =>
          text.startsWith("the calculator refuses"),
        );
        expect(answer.ok, scenario.id).toBe(!refusal);
        if (!answer.ok)
          expect(answer.error.message, scenario.id).toBe(refusal?.expected);
      }
    expect(scenarios).toBe(bundle.summary.scenarios);
  });

  it("frees every block, also after a refusal", () => {
    evaluate({ weight_kg: "70" });
    const before = engine.memoryBytes;
    for (let round = 0; round < 3000; round += 1) {
      evaluate({ weight_kg: "70", prior_doses: [lidocaine("7")] });
      evaluate({ weight_kg: "121" });
    }
    expect(engine.memoryBytes).toBe(before);
  });

  it("refuses a request over 64 KiB before it uses linear memory", async () => {
    expect(MAX_INPUT_BYTES).toBe(bundle.api_reference.wasm_abi.max_input_bytes);
    const { instance } = await WebAssembly.instantiate(bytes, {});
    const alloc = vi.fn(instance.exports.wasm_alloc as (n: number) => number);
    vi.spyOn(WebAssembly, "instantiate").mockResolvedValueOnce({
      instance: { exports: { ...instance.exports, wasm_alloc: alloc } },
    } as never);
    const watched = await ClinicalCalcEngine.fromBytes(bytes);
    const before = watched.memoryBytes;

    // A string of JSON has two quotation marks more. "é" has two bytes.
    const text = (size: number) =>
      "é".repeat(size / 2 - 1) as unknown as object;
    const refusal = {
      ok: false,
      error: {
        code: "invalid_input",
        field: null,
        message: "The request is too long.",
      },
    };
    for (const [id, input] of [
      ["local_anaesthetic", text(MAX_INPUT_BYTES + 2)],
      ["local_anaesthetic", text(64 * MAX_INPUT_BYTES)],
      ["x".repeat(MAX_INPUT_BYTES + 1), {}],
    ] as const)
      expect(watched.evaluate(id, input)).toEqual(refusal);
    expect(alloc).not.toHaveBeenCalled();
    expect(watched.memoryBytes).toBe(before);

    // The longest request reaches the engine, which gives its own refusal.
    const longest = watched.evaluate(
      "local_anaesthetic",
      text(MAX_INPUT_BYTES),
    );
    expect(alloc).toHaveBeenCalledTimes(2);
    expect(alloc).toHaveBeenLastCalledWith(MAX_INPUT_BYTES);
    expect(longest).not.toEqual(refusal);

    // The engine itself gives the same words for a longer text.
    const abi = instance.exports as unknown as {
      memory: WebAssembly.Memory;
      wasm_alloc(size: number): number;
      wasm_evaluate_json(...blocks: number[]): bigint;
    };
    const size = MAX_INPUT_BYTES + 1;
    const packed = BigInt.asUintN(
      64,
      abi.wasm_evaluate_json(0, 0, abi.wasm_alloc(size), size),
    );
    const answer = new Uint8Array(
      abi.memory.buffer,
      Number(packed >> 32n),
      Number(packed & 0xffffffffn),
    );
    expect(JSON.parse(new TextDecoder().decode(answer))).toEqual(refusal);
  });

  it("starts with a wrong media type, and reports a failed download", async () => {
    const answer = (body: BodyInit | null, init: ResponseInit) =>
      vi.stubGlobal("fetch", async () => new Response(body, init));
    for (const type of ["application/wasm", "application/octet-stream"]) {
      answer(bytes, { headers: { "Content-Type": type } });
      const loaded = await ClinicalCalcEngine.load("clinical_calc.wasm");
      expect(loaded.catalog).toEqual(engine.catalog);
    }
    answer(null, { status: 404 });
    await expect(ClinicalCalcEngine.load("clinical_calc.wasm")).rejects.toThrow(
      "HTTP 404",
    );
  });

  it("refuses a WebAssembly file that is not the engine", async () => {
    const empty = new Uint8Array([0, 0x61, 0x73, 0x6d, 1, 0, 0, 0]);
    await expect(ClinicalCalcEngine.fromBytes(empty)).rejects.toThrow(
      "no function wasm_api_version",
    );
  });
});
