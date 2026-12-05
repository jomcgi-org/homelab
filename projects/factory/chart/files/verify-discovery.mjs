import { createPublicKey, verify } from "node:crypto";
import { readFileSync } from "node:fs";

const [keyPath, receiptPath, signaturePath] = process.argv.slice(2);
const key = createPublicKey(readFileSync(keyPath));
const signature = Buffer.from(
  readFileSync(signaturePath, "utf8").trim(),
  "base64",
);
if (
  key.asymmetricKeyType !== "ed25519" ||
  !verify(null, readFileSync(receiptPath), key, signature)
) {
  throw new Error("Invalid discovery receipt signature");
}
