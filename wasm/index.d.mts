/** Identifies a node or a patch: "session.sequence". */
export type Id = string;
/** Object keys and array indices, from the root. */
export type Path = (string | number)[];
/**
 * The document as plain data. `undefined` is only possible inside of arrays.
 *
 * Numbers are doubles: integers beyond 2^53 that were written in Go arrive rounded, so store them as
 * strings if they have to be exact. Servers reject NaN and infinite numbers.
 */
export type Value = null | undefined | boolean | number | string | Uint8Array | Value[] | { [key: string]: Value };
/**
 * What can be stored. Strings are constants that are replaced as a whole, unless wrapped in Text. Objects
 * have to be plain: a Date, a Map and other instances of classes cause an error.
 */
export type Input = Value | Text | Input[] | { [key: string]: Input };

/** A string that several people can edit at the same time. */
export class Text {
  constructor(text?: string);
  readonly crdtText: string;
}

/**
 * A change to the document. Events lead from the old to the new state if they are
 * applied in order. Offsets in text count UTF-16 code units, like JavaScript.
 */
export type Event = { id: Id; path: Path } & (
  | { kind: "set"; old: Value; new: Value }
  | { kind: "text"; offset: number; deleteLength: number; text: string }
  | { kind: "bin"; offset: number; deleteLength: number; bytes: Uint8Array }
  | { kind: "arr"; offset: number; deleteLength: number; items: Value[] }
);

export type Operation =
  | { op: "setRoot"; value: Input }
  | { op: "strReplace"; id: Id; offset: number; length: number; text: string }
  | { op: "binInsert"; id: Id; offset: number; bytes: Uint8Array }
  | { op: "binDelete"; id: Id; offset: number; length: number }
  | { op: "arrInsert"; id: Id; index: number; values: Input[] }
  | { op: "arrDelete"; id: Id; index: number; length: number }
  | { op: "objSet"; id: Id; key: string; value: Input }
  | { op: "objDelete"; id: Id; key: string }
  | { op: "vecSet"; id: Id; index: number; value: Input };

export interface Patch {
  id: Id;
  /** Binary encoding, crdt.SpecBinaryPatchCodec in Go. */
  patch: Uint8Array;
}

/** An edit to be sent to the server, or null if nothing has changed. */
export type Edit = (Patch & { events: Event[] }) | null;

export interface PresenceState {
  user?: Value;
  path?: Path | null;
  /** From selectionAt. */
  selection?: Uint8Array | null;
}

export interface SessionOptions {
  /** Binary encoding, crdt.SpecBinaryModelCodec in Go. Empty document if missing. */
  snapshot?: Uint8Array | null;
  /** Revision of the snapshot. */
  rev?: number;
  /** Must be new for every session; random by default. */
  sessionId?: number | string;
  /** Milliseconds after which silent peers disappear, or Infinity. */
  presenceTtl?: number;
}

/**
 * A replica of a document that is connected to a sync.ServerSession. Edits show up
 * immediately and stay pending until the server commits or rejects them. All
 * methods throw an Error if they fail, and then have no effect.
 */
export interface ClientSession {
  readonly sessionId: string;
  /** The last revision received from the server. */
  readonly rev: number;
  /** Frees the memory. The session cannot be used afterwards. */
  destroy(): void;

  /** Applies operations as one patch, which the server accepts or rejects as a whole. */
  edit(operations: Operation[]): Edit;
  setRoot(value: Input): Edit;
  strInsert(id: Id, offset: number, text: string): Edit;
  strDelete(id: Id, offset: number, length: number): Edit;
  strReplace(id: Id, offset: number, length: number, text: string): Edit;
  objSet(id: Id, key: string, value: Input): Edit;
  objDelete(id: Id, key: string): Edit;
  arrInsert(id: Id, index: number, ...values: Input[]): Edit;
  arrDelete(id: Id, index: number, length?: number): Edit;

  /** Handles a commit from the server: a remote patch, or the acknowledgement of an own one. */
  receive(rev: number, patch: Uint8Array): Event[];
  /** Undoes a rejected patch and those that build on it. If there are any, read the values again. */
  reject(patchId: Id): Patch[];
  /** Starts over from a snapshot after commits were missed, keeping pending patches. */
  resync(snapshot: Uint8Array, rev: number): void;
  /** Patches without an answer. It is safe to send them again. */
  pending(): Patch[];
  /** The complete replica, including pending patches, as a snapshot. */
  encode(): Uint8Array;

  /** Reads a part of the document; undefined if it does not exist. */
  value(path?: Path): Value;
  /** Finds the ID for editing a part of the document. */
  node(path?: Path): { id: Id; type: "con" | "obj" | "vec" | "str" | "bin" | "arr" } | null;

  /** A position that moves along with the text. */
  anchorAt(id: Id, offset: number, bias?: "left" | "right"): Uint8Array;
  resolveAnchor(anchor: Uint8Array): { id: Id; offset: number } | null;
  selectionAt(id: Id, anchor: number, head?: number): Uint8Array;
  resolveSelection(selection: Uint8Array): { id: Id; anchor: number; head: number } | null;

  /** Returns the update to send to the others. Repeat it at least twice per presenceTtl. */
  setPresence(state?: PresenceState): Uint8Array;
  leave(): Uint8Array;
  /** Returns the session IDs of the peers that have changed. */
  receivePresence(update: Uint8Array): string[];
  /** The other active peers. */
  peers(): { sessionId: string; user: Value; path: Path | null; selection: Uint8Array | null }[];
}

export interface Crdt {
  createSession(options?: SessionOptions): ClientSession;
}

/** Loads the WebAssembly module, by default crdt.wasm next to this file. Later calls return the same one, unless it has crashed. */
export function load(source?: URL | string | Response | BufferSource | WebAssembly.Module): Promise<Crdt>;
