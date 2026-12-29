// The only way from the page to the calculation. This file moves text in and out
// of clinical_calc.wasm. It does no clinical arithmetic.
import type { Catalog, EngineError, Evaluation } from "./types";

/** The version of the WebAssembly interface that this code speaks. */
const API_VERSION = 1;

/** The longest text that the engine reads, in bytes: MAX_INPUT_BYTES of wasm_abi.rs. */
export const MAX_INPUT_BYTES = 64 * 1024;

/** The answer of wasm_abi.rs to a longer text. */
const TOO_LONG: EngineError = {
  code: "invalid_input",
  field: null,
  message: "The request is too long.",
};

interface Abi {
  memory: WebAssembly.Memory;
  wasm_api_version(): number;
  wasm_alloc(length: number): number;
  wasm_dealloc(pointer: number, length: number): void;
  wasm_catalog_json(): bigint;
  wasm_evaluate_json(
    idPointer: number,
    idLength: number,
    inputPointer: number,
    inputLength: number,
  ): bigint;
}

const FUNCTIONS = [
  "wasm_api_version",
  "wasm_alloc",
  "wasm_dealloc",
  "wasm_catalog_json",
  "wasm_evaluate_json",
] as const;

/** A block of linear memory: its pointer and its length in bytes. */
type Block = readonly [pointer: number, length: number];

export class ClinicalCalcEngine {
  /** Every calculator, with its warnings, tables and schemas. */
  readonly catalog: Catalog;
  readonly #abi: Abi;

  private constructor(instance: WebAssembly.Instance) {
    const { exports } = instance;
    for (const name of FUNCTIONS)
      if (typeof exports[name] !== "function")
        throw new Error(`The calculation engine has no function ${name}.`);
    this.#abi = exports as unknown as Abi;
    const version = this.#abi.wasm_api_version();
    if (version !== API_VERSION)
      throw new Error(
        `The calculation engine has interface ${version}, and this page needs ${API_VERSION}.`,
      );
    this.catalog = this.#receive(this.#abi.wasm_catalog_json()) as Catalog;
  }

  /** Starts the engine from the bytes of clinical_calc.wasm. */
  static async fromBytes(bytes: BufferSource): Promise<ClinicalCalcEngine> {
    const { instance } = await WebAssembly.instantiate(bytes, {});
    return new ClinicalCalcEngine(instance);
  }

  /** Fetches and starts the engine in a browser. */
  static async load(url: string): Promise<ClinicalCalcEngine> {
    const response = await fetch(url);
    if (!response.ok)
      throw new Error(
        `The calculation engine did not load (HTTP ${response.status}).`,
      );
    const type = response.headers.get("Content-Type") ?? "";
    // Streaming works only when the host sends the WebAssembly media type.
    if (
      typeof WebAssembly.instantiateStreaming === "function" &&
      type.startsWith("application/wasm")
    ) {
      const { instance } = await WebAssembly.instantiateStreaming(response, {});
      return new ClinicalCalcEngine(instance);
    }
    return ClinicalCalcEngine.fromBytes(await response.arrayBuffer());
  }

  /** The size of linear memory. It must not grow with the number of calls. */
  get memoryBytes(): number {
    return this.#abi.memory.buffer.byteLength;
  }

  /** Runs one calculator. A refusal is an answer, and not an exception. */
  evaluate<Result>(calculatorId: string, input: object): Evaluation<Result> {
    const encoder = new TextEncoder();
    const idBytes = encoder.encode(calculatorId);
    const inputBytes = encoder.encode(JSON.stringify(input));
    // The check comes first: linear memory that grows never gets smaller.
    if (Math.max(idBytes.length, inputBytes.length) > MAX_INPUT_BYTES)
      return { ok: false, error: { ...TOO_LONG } };
    const sent: Block[] = [];
    try {
      const id = this.#send(idBytes);
      sent.push(id);
      const request = this.#send(inputBytes);
      sent.push(request);
      return this.#receive(
        this.#abi.wasm_evaluate_json(...id, ...request),
      ) as Evaluation<Result>;
    } finally {
      for (const block of sent) this.#abi.wasm_dealloc(...block);
    }
  }

  /** Copies bytes into linear memory. The caller frees the block. */
  #send(bytes: Uint8Array): Block {
    const pointer = this.#abi.wasm_alloc(bytes.length) >>> 0;
    if (pointer === 0)
      throw new Error("The calculation engine has no memory left.");
    // A new view each time: a call can move the memory.
    new Uint8Array(this.#abi.memory.buffer, pointer, bytes.length).set(bytes);
    return [pointer, bytes.length];
  }

  /** Reads and frees the JSON behind `(pointer << 32) | length`. */
  #receive(packed: bigint): unknown {
    // JavaScript gets the u64 as a signed number.
    const value = BigInt.asUintN(64, packed);
    const pointer = Number(value >> 32n);
    const length = Number(value & 0xffffffffn);
    try {
      const bytes = new Uint8Array(this.#abi.memory.buffer, pointer, length);
      return JSON.parse(
        new TextDecoder("utf-8", { fatal: true }).decode(bytes),
      );
    } finally {
      this.#abi.wasm_dealloc(pointer, length);
    }
  }
}
