const { PNG } = require("pngjs");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const png = PNG.sync.read(fs.readFileSync("screen.png"));
const [width = "640", height = "480", mode = "fixture"] = process.argv.slice(2);
assert.deepEqual([png.width, png.height], [Number(width), Number(height)]);
if (mode === "fixture") {
  assert.deepEqual([...png.data.subarray(-4)], [36, 86, 120, 255]);
}
