// Names the rule of the storyboard schema that an object breaks (HOME-2714).
// `validate` decides whether an object fits, as in the reader. The walk below
// only finds the place in the schema, for a log line. The result holds names
// and positions of the schema, and nothing of the object.
import experiments from "../../factory-storyboard/schema/v1/experiments.schema.json" with { type: "json" };
import contract from "../../factory-storyboard/schema/v1/snapshot.schema.json" with { type: "json" };
import { validate } from "../../factory-storyboard/schema/validate.ts";

// The same set of definitions as in `validate`.
const definitions = { ...contract.definitions, ...experiments.definitions };

function walk(schema, value, at) {
  if (schema.$ref) {
    const name = schema.$ref.replace(/^#\/definitions\//, "");
    return walk(definitions[name], value, `#/definitions/${name}`);
  }
  if (schema.oneOf)
    return schema.oneOf.filter((branch) => !walk(branch, value, at)).length ===
      1
      ? null
      : `${at}/oneOf`;
  if ("const" in schema && value !== schema.const) return `${at}/const`;
  if (schema.enum && !schema.enum.includes(value)) return `${at}/enum`;
  switch (schema.type) {
    case "object": {
      if (value === null || typeof value !== "object" || Array.isArray(value))
        return `${at}/type`;
      if (schema.required?.some((key) => !Object.hasOwn(value, key)))
        return `${at}/required`;
      const { properties = {}, propertyNames, additionalProperties } = schema;
      const patterns = Object.entries(schema.patternProperties ?? {});
      for (const [key, item] of Object.entries(value)) {
        const named = Object.hasOwn(properties, key);
        // A key that a pattern names is no additional property.
        const fits = patterns.filter(([pattern]) =>
          new RegExp(pattern, "u").test(key),
        );
        const known = named || fits.length > 0;
        const rule =
          (propertyNames && walk(propertyNames, key, `${at}/propertyNames`)) ||
          fits
            .map(([, part]) => walk(part, item, `${at}/patternProperties`))
            .find(Boolean) ||
          (named && walk(properties[key], item, `${at}/properties/${key}`)) ||
          (!known &&
            additionalProperties === false &&
            `${at}/additionalProperties`) ||
          (!known &&
            typeof additionalProperties === "object" &&
            walk(additionalProperties, item, `${at}/additionalProperties`));
        if (rule) return rule;
      }
      return null;
    }
    case "array": {
      if (!Array.isArray(value)) return `${at}/type`;
      const texts = new Set(value.map((item) => JSON.stringify(item)));
      if (schema.uniqueItems && texts.size !== value.length)
        return `${at}/uniqueItems`;
      for (const item of schema.items ? value : []) {
        const rule = walk(schema.items, item, `${at}/items`);
        if (rule) return rule;
      }
      return null;
    }
    case "string":
      if (typeof value !== "string") return `${at}/type`;
      return schema.pattern && !new RegExp(schema.pattern, "u").test(value)
        ? `${at}/pattern`
        : null;
    case "integer":
    case "number":
      if (
        !Number.isFinite(value) ||
        (schema.type === "integer" && !Number.isSafeInteger(value))
      )
        return `${at}/type`;
      if (value < schema.minimum) return `${at}/minimum`;
      return value > schema.maximum ? `${at}/maximum` : null;
    default:
      return null;
  }
}

const utf8 = new TextDecoder("utf-8", { fatal: true });

/** The path of the first rule that the JSON text `body` of a `kind` breaks, or
 * null when it fits. */
export function brokenRule(kind, body) {
  const whole = `#/definitions/${kind}`;
  try {
    const text = typeof body === "string" ? body : utf8.decode(body);
    const value = JSON.parse(text);
    if (validate(kind, value)) return null;
    return walk(definitions[kind], value, whole) ?? whole;
  } catch {
    // Text that is not valid UTF-8 or JSON, or that is nested too deep to check.
    return whole;
  }
}
