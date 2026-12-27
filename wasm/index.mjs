// JavaScript API of the WebAssembly build. See index.d.mts for documentation.
// wasm_exec.js comes from the Go installation that compiled crdt.wasm.
import "./wasm_exec.js";

/** Marks a string that several people can edit at the same time. */
export class Text {
  constructor(text = "") {
    this.crdtText = String(text);
  }
}

let ready;

/** Loads the module once. */
export function load(source = new URL("./crdt.wasm", import.meta.url)) {
  ready ??= instantiate(source).catch((error) => {
    ready = undefined;
    throw error;
  });
  return ready;
}

async function instantiate(source) {
  const go = new globalThis.Go();
  if (source instanceof URL || typeof source === "string") source = await fetch(source);
  if (source instanceof Response) {
    if (!source.ok) throw new Error(`cannot load ${source.url || "crdt.wasm"}: HTTP status ${source.status}`);
    source = await source.arrayBuffer();
  }
  let instance = await WebAssembly.instantiate(source, go.importObject);
  if (!(instance instanceof WebAssembly.Instance)) ({ instance } = instance); // source was not a Module
  let api, stopped;
  globalThis.__goJsonCrdtReady = (functions) => (api = functions);
  try {
    stopped = go.run(instance); // returns to us when the Go side starts to wait for calls
  } finally {
    delete globalThis.__goJsonCrdtReady;
  }
  if (!api) {
    await Promise.race([stopped, undefined]); // throws if it has failed already, but does not wait
    throw new Error("not a build of go-json-crdt");
  }
  // Only happens after a crash, for instance without memory. Sessions are lost then,
  // but load can start again.
  const reset = () => (ready = undefined);
  stopped.then(reset, reset);
  return {
    createSession: (options) => new ClientSession(api, options),
  };
}

function check(result) {
  if (result instanceof Error) throw result;
  return result;
}

function randomSessionId() {
  const [high, low] = crypto.getRandomValues(new Uint32Array(2));
  return 0x10000 + (high % 2 ** 20) * 2 ** 32 + low;
}

class ClientSession {
  #api;
  #handle;

  constructor(api, { snapshot = null, rev = 0, sessionId = randomSessionId(), presenceTtl = 30_000 } = {}) {
    this.#api = api;
    this.sessionId = String(sessionId);
    this.#handle = check(api.create(this.sessionId, snapshot, rev, presenceTtl));
  }

  #call(name, ...args) {
    return check(this.#api[name](this.#handle, ...args));
  }

  destroy() {
    this.#call("destroy");
  }

  edit(operations) {
    return this.#call("edit", operations);
  }
  setRoot(value) {
    return this.edit([{ op: "setRoot", value }]);
  }
  strInsert(id, offset, text) {
    return this.strReplace(id, offset, 0, text);
  }
  strDelete(id, offset, length) {
    return this.strReplace(id, offset, length, "");
  }
  strReplace(id, offset, length, text) {
    return this.edit([{ op: "strReplace", id, offset, length, text }]);
  }
  objSet(id, key, value) {
    return this.edit([{ op: "objSet", id, key, value }]);
  }
  objDelete(id, key) {
    return this.edit([{ op: "objDelete", id, key }]);
  }
  arrInsert(id, index, ...values) {
    return this.edit([{ op: "arrInsert", id, index, values }]);
  }
  arrDelete(id, index, length = 1) {
    return this.edit([{ op: "arrDelete", id, index, length }]);
  }

  receive(rev, patch) {
    return this.#call("receive", rev, patch);
  }
  reject(patchId) {
    return this.#call("reject", patchId);
  }
  resync(snapshot, rev) {
    this.#call("resync", snapshot, rev);
  }
  pending() {
    return this.#call("pending");
  }
  get rev() {
    return this.#call("rev");
  }
  encode() {
    return this.#call("encode");
  }

  value(path = []) {
    return this.#call("value", path);
  }
  node(path = []) {
    return this.#call("node", path);
  }

  anchorAt(id, offset, bias = "left") {
    return this.#call("anchorAt", id, offset, bias);
  }
  resolveAnchor(anchor) {
    return this.#call("resolveAnchor", anchor);
  }
  selectionAt(id, anchor, head = anchor) {
    return this.#call("selectionAt", id, anchor, head);
  }
  resolveSelection(selection) {
    return this.#call("resolveSelection", selection);
  }

  setPresence(state = {}) {
    return this.#call("setPresence", state);
  }
  leave() {
    return this.#call("leave");
  }
  receivePresence(update) {
    return this.#call("receivePresence", update);
  }
  peers() {
    return this.#call("peers");
  }
}
