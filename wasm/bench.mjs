// Prints the size and speed of a build: node wasm/bench.mjs [directory]
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
import { brotliCompressSync, constants, gzipSync } from "node:zlib";

const dir = process.argv[2] ? pathToFileURL(process.argv[2] + "/") : new URL("dist/", import.meta.url);
const bytes = readFileSync(new URL("crdt.wasm", dir));
const kb = (b) => `${(b.length / 1000).toFixed(0)} KB`;
const brotli = brotliCompressSync(bytes, { params: { [constants.BROTLI_PARAM_SIZE_HINT]: bytes.length } });
console.log(`size: ${kb(bytes)}, gzip ${kb(gzipSync(bytes, { level: 9 }))}, brotli ${kb(brotli)}`);

const { load, Text } = await import(new URL("index.mjs", dir));
let start = performance.now();
const crdt = await load(bytes);
console.log(`start: ${(performance.now() - start).toFixed(0)} ms from bytes to the first call`);

function measure(name, count, fn) {
  const times = [];
  for (let i = 0; i < count; i++) {
    const start = performance.now();
    fn(i);
    times.push(performance.now() - start);
  }
  times.sort((a, b) => a - b);
  const at = (q) => times[Math.floor(q * (count - 1))].toFixed(3);
  console.log(`${name}: median ${at(0.5)} ms, p95 ${at(0.95)} ms, p99 ${at(0.99)} ms, max ${at(1)} ms`);
}

// 50 KB of text in one field, next to 200 others.
const fields = Object.fromEntries(Array.from({ length: 200 }, (_, i) => [`field${i}`, { done: false, order: i }]));
const session = crdt.createSession();
let rev = 0;
const acknowledge = (edit) => session.receive(++rev, edit.patch);
acknowledge(session.setRoot({ ...fields, text: new Text("lorem ipsum ".repeat(4200)) }));
const { id } = session.node(["text"]);
let size = session.value(["text"]).length;

// An edit includes the events for the UI and the encoded patch.
const sent = [];
measure("keystroke, typing at one place", 3000, (i) => sent.push(session.strInsert(id, 25000 + i, "a")));
measure("acknowledgement by the server", 3000, (i) => acknowledge(sent[i]));
size += 3000;
for (let i = 0; i < 3000; i++) acknowledge(session.strInsert(id, Math.floor(Math.random() * size++), "b"));
measure("keystroke, after 3000 edits at random places", 3000, (i) => sent.push(session.strInsert(id, 25000 + i, "a")));

const snapshot = session.encode();
measure(`open a snapshot of ${kb(snapshot)}`, 20, () => crdt.createSession({ snapshot, rev }).destroy());
process.exit(0);
