// Lets the Go test call the JavaScript API: one JSON request per line on stdin, one
// response per line on stdout. Bytes and Text have a JSON representation of
// their own.
import { readFileSync } from "node:fs";
import { createInterface } from "node:readline";
import { pathToFileURL } from "node:url";

const dir = pathToFileURL(process.argv[2] + "/");
const { load, Text } = await import(new URL("index.mjs", dir));
const crdt = await load(readFileSync(new URL("crdt.wasm", dir)));
const sessions = new Map();

const decode = (_, v) => {
  if (typeof v?.$bytes === "string") return new Uint8Array(Buffer.from(v.$bytes, "base64"));
  if (typeof v?.$text === "string") return new Text(v.$text);
  if (typeof v?.$js === "string") return (0, eval)(v.$js); // for what JSON cannot represent
  if (v?.$cycle) {
    const cycle = {};
    return (cycle.self = cycle);
  }
  return v;
};
const encode = (_, v) => (v instanceof Uint8Array ? { $bytes: Buffer.from(v).toString("base64") } : v);

for await (const line of createInterface({ input: process.stdin })) {
  const { session, method, args } = JSON.parse(line, decode);
  let response;
  try {
    if (method === "create") sessions.set(session, crdt.createSession(args[0]));
    else response = { result: sessions.get(session)[method](...args) };
  } catch (error) {
    response = { error: String(error) };
  }
  console.log(JSON.stringify(response ?? {}, encode));
}
process.exit(0); // the Go program would run forever
