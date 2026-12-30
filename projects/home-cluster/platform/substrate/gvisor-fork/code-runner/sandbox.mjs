import { getQuickJS } from "quickjs-emscripten";

export async function execute(code, providers, stop) {
  const vm = (await getQuickJS()).newContext();
  vm.runtime.setMemoryLimit(48 * 1024 * 1024);
  const pending = new Set();
  let calls = 0;
  let output = "";
  let outputBytes = 0;
  function limit(message) {
    stop(message);
    throw new Error(message);
  }
  function bind(object, name, fn) {
    const handle = vm.newFunction(name, fn);
    vm.setProp(object, name, handle);
    handle.dispose();
  }
  // Format inside QuickJS before vm.dump loses objects with nested BigInts.
  const format = vm.unwrapResult(
    vm.evalCode(`(() => {
      const stringify = JSON.stringify;
      const toString = String;
      const ErrorCtor = Error;
      const errorToString = Function.prototype.call.bind(ErrorCtor.prototype.toString);
      function formatError(error) {
        try {
          return errorToString(error);
        } catch {
          return "[Unprintable]";
        }
      }
      return (value) => {
        if (typeof value === "string") return value;
        if (typeof value === "bigint" || value === undefined) return toString(value);
        try {
          if (value instanceof ErrorCtor) return formatError(value);
          return stringify(value, (_, item) => {
            if (item instanceof ErrorCtor) return formatError(item);
            return typeof item === "bigint" ? toString(item) : item;
          }) ?? toString(value);
        } catch {
          try {
            return toString(value);
          } catch {
            return "[Unprintable]";
          }
        }
      };
    })()`),
  );
  function print(...args) {
    const line =
      args
        .map((arg) =>
          vm
            .unwrapResult(vm.callFunction(format, vm.undefined, arg))
            .consume((text) => vm.getString(text)),
        )
        .join(" ") + "\n";
    outputBytes += Buffer.byteLength(line);
    if (outputBytes > 65536) {
      limit("64 KiB output limit exceeded");
    }
    output += line;
  }
  const consoleObject = vm.newObject();
  for (const name of ["log", "info", "warn", "error", "debug"]) {
    bind(consoleObject, name, print);
  }
  vm.setProp(vm.global, "console", consoleObject);
  consoleObject.dispose();
  bind(vm.global, "print", print);
  for (const { name, fns } of providers) {
    const namespace = vm.newObject();
    for (const [key, fn] of Object.entries(fns)) {
      const call = (...args) => {
        if (++calls > 100) {
          limit("100 tool call limit exceeded");
        }
        const values = args.map((arg) => vm.dump(arg));
        const deferred = vm.newPromise();
        const job = Promise.resolve()
          .then(() => fn(...values))
          .then((value) => {
            const result = vm.unwrapResult(
              vm.evalCode("(" + JSON.stringify(value ?? null) + ")"),
            );
            deferred.resolve(result);
            result.dispose();
          })
          .catch((error) => {
            const result = vm.newError(error.message);
            deferred.reject(result);
            result.dispose();
          })
          .finally(() => pending.delete(job));
        pending.add(job);
        return deferred.handle;
      };
      bind(namespace, key, call);
    }
    vm.setProp(vm.global, name, namespace);
    namespace.dispose();
  }
  const script = "(" + code + ")()";
  const result = vm.unwrapResult(vm.evalCode(script));
  while (true) {
    vm.unwrapResult(vm.runtime.executePendingJobs());
    const state = vm.getPromiseState(result);
    if (state.type === "rejected")
      throw new Error(vm.dump(state.error)?.message ?? "script rejected");
    if (state.type === "fulfilled") return { result: output };
    if (!pending.size) await new Promise(() => {});
    await Promise.race(pending);
  }
}
