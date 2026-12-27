// Checks how index.mjs deals with modules that cannot be loaded. An unhandled
// rejection would end Node with an error, too.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const dir = pathToFileURL(process.argv[2] + "/");
const { load } = await import(new URL("index.mjs", dir));
const bytes = readFileSync(new URL("crdt.wasm", dir));
const clean = () => assert(!("__goJsonCrdtReady" in globalThis), "global left behind");

await assert.rejects(load(new Response("<h1>Not found</h1>", { status: 404 })), /404/);
globalThis.fetch = async () => new Response("", { status: 503 });
await assert.rejects(load("https://example.invalid/crdt.wasm"), /503/);
await assert.rejects(load(bytes.subarray(0, 100)), WebAssembly.CompileError);
clean();
const empty = new Uint8Array([0, 0x61, 0x73, 0x6d, 1, 0, 0, 0]); // valid, but not from Go
await assert.rejects(load(empty));
clean();
await assert.rejects(load(new WebAssembly.Module(empty)));
clean();

// None of this prevents another attempt.
globalThis.fetch = async () => new Response(bytes);
const crdt = await load();
clean();
assert.equal(await load(), crdt);
const session = crdt.createSession();
session.setRoot("works");
assert.equal(session.value(), "works");

// Nor does a crash.
const { run } = Go.prototype;
let crash;
Go.prototype.run = function (instance) {
  run.call(this, instance);
  return new Promise((_, reject) => (crash = reject));
};
const load2 = (await import(new URL("index.mjs?2", dir))).load;
const first = await load2();
assert.equal(await load2(), first);
crash(new Error("crashed"));
await new Promise((resolve) => setTimeout(resolve));
assert.notEqual(await load2(), first);
process.exit(0);
