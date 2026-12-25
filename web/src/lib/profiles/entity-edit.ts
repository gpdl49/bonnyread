import type { Schema } from '$lib/api';

type Problem = Schema['Problem'];

/*
 * Local-layer edits (PRF-035, PRF-036) handle every value as JSON text, never
 * as a parsed JavaScript value. `JSON.parse` rounds integers beyond 2^53 and
 * turns 1e400 into Infinity, which `JSON.stringify` writes as null; the server
 * decodes with json.Number and keeps such values exactly. So the editor reads
 * the entity response with a lossless parser, sends untouched paths back with
 * the exact text the server returned and edited paths with the exact text the
 * user typed, and builds the request body as a string. Path keys are arbitrary
 * strings (including `__proto__`), so everything keyed by path is a Map.
 */

/** A parsed JSON value that keeps its minified source text: number digits and key order are exactly as received. */
export type RawNode = { raw: string; members?: Map<string, RawNode>; items?: RawNode[] };

const numberPattern = /-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?/y;
const stringPattern = /"(?:[^"\\\u0000-\u001f]|\\["\\/bfnrt]|\\u[0-9a-fA-F]{4})*"/y;

/** A JSON text that has the same key twice in one object; the server would keep only the last one. */
export class DuplicateKeyError extends SyntaxError {
  constructor(readonly key: string) {
    super(`The key ${JSON.stringify(key)} appears more than once in one object.`);
  }
}

/**
 * Parses one JSON text (RFC 8259) without converting numbers. Throws
 * SyntaxError when the text is not JSON, and DuplicateKeyError when an object
 * repeats a key after decoding escapes ("a" and "\u0061" are the same key).
 */
export function parseRaw(text: string): RawNode {
  let at = 0;
  const fail = (): never => {
    throw new SyntaxError(`Invalid JSON at position ${at}.`);
  };
  const space = () => {
    while (at < text.length && ' \t\n\r'.includes(text.charAt(at))) at++;
  };
  const token = (pattern: RegExp) => {
    pattern.lastIndex = at;
    const match = pattern.exec(text);
    if (!match) fail();
    at = pattern.lastIndex;
    return match![0];
  };
  const value = (): RawNode => {
    space();
    const first = text.charAt(at);
    if (first === '{') {
      at++;
      const members = new Map<string, RawNode>();
      const parts: string[] = [];
      space();
      if (text.charAt(at) === '}') {
        at++;
        return { raw: '{}', members };
      }
      for (;;) {
        space();
        if (text.charAt(at) !== '"') fail();
        const key = token(stringPattern);
        space();
        if (text.charAt(at) !== ':') fail();
        at++;
        const name = JSON.parse(key) as string;
        if (members.has(name)) throw new DuplicateKeyError(name);
        const member = value();
        members.set(name, member);
        parts.push(`${key}:${member.raw}`);
        space();
        if (text.charAt(at) === ',') { at++; continue; }
        if (text.charAt(at) === '}') { at++; break; }
        fail();
      }
      return { raw: `{${parts.join(',')}}`, members };
    }
    if (first === '[') {
      at++;
      const items: RawNode[] = [];
      space();
      if (text.charAt(at) === ']') {
        at++;
        return { raw: '[]', items };
      }
      for (;;) {
        items.push(value());
        space();
        if (text.charAt(at) === ',') { at++; continue; }
        if (text.charAt(at) === ']') { at++; break; }
        fail();
      }
      return { raw: `[${items.map((item) => item.raw).join(',')}]`, items };
    }
    if (first === '"') return { raw: token(stringPattern) };
    for (const literal of ['true', 'false', 'null']) {
      if (text.startsWith(literal, at)) {
        at += literal.length;
        return { raw: literal };
      }
    }
    return { raw: token(numberPattern) };
  };
  const root = value();
  space();
  if (at !== text.length) fail();
  return root;
}

/** Exact JSON text of one entity's values, by path, as the server sent them. */
export type EntityRaw = {
  /** Every present path of `effective`. */
  effective: Map<string, string>;
  /** Provenance by path: the upstream value, and the draft patch when there is one. */
  paths: Map<string, { upstream?: string; effective?: string; draft?: { value?: string; state: string }; local?: PatchRaw }>;
};

function rawString(node: RawNode | undefined) {
  return node ? (JSON.parse(node.raw) as string) : undefined;
}

/** Reads the exact values of a `ProfileEntity` node (an entity response, or `entity` of a write response). */
export function entityRaw(node: RawNode | undefined): EntityRaw {
  const effective = new Map<string, string>();
  for (const [path, value] of node?.members?.get('effective')?.members ?? []) effective.set(path, value.raw);
  const paths: EntityRaw['paths'] = new Map();
  for (const item of node?.members?.get('paths')?.items ?? []) {
    const path = rawString(item.members?.get('path'));
    if (path === undefined) continue;
    const draft = item.members?.get('draft');
    const local = item.members?.get('local');
    paths.set(path, {
      upstream: item.members?.get('upstream')?.raw,
      effective: item.members?.get('effective')?.raw,
      draft: draft ? { value: draft.members?.get('value')?.raw, state: rawString(draft.members?.get('state')) ?? '' } : undefined,
      local: local ? patchRaw(local) : undefined
    });
  }
  return { effective, paths };
}

/** Exact `base`, `value` and `pendingUpstream` of one patch or conflict; undefined is absent. */
export type PatchRaw = { base?: string; value?: string; pendingUpstream?: string };

function patchRaw(node: RawNode): PatchRaw {
  return { base: node.members?.get('base')?.raw, value: node.members?.get('value')?.raw, pendingUpstream: node.members?.get('pendingUpstream')?.raw };
}

/** Reads the exact values of a `ProfileConflictPage`, by patch id. */
export function conflictsRaw(node: RawNode | undefined) {
  const out = new Map<number, PatchRaw>();
  for (const item of node?.members?.get('items')?.items ?? []) {
    const id = item.members?.get('patchId')?.raw;
    if (id !== undefined) out.set(Number(id), patchRaw(item));
  }
  return out;
}

/** Renders exact JSON text for review; undefined is a value the API left out (absent). */
export function shownRaw(raw: string | undefined) {
  return raw ?? 'absent';
}

/**
 * One path of a local-layer edit. `original` is the exact effective value the
 * user started from, or undefined for a path the user added; `text` is what
 * the user typed.
 */
export type DraftRow = {
  path: string;
  original?: string;
  text: string;
  removed: boolean;
};

export type Change = { path: string; kind: 'changed' | 'removed' | 'added'; before?: string; after?: string };

/** Paths and values of a request body are capped by the API (ProfileEntityInput, ProfileEntityResetInput). */
export const maxPaths = 4096;
export const maxPathLength = 512;

/** Starts a draft from the exact effective document. */
export function draftFrom(effective: Map<string, string>): DraftRow[] {
  return [...effective.keys()].sort().map((path) => {
    const original = effective.get(path)!;
    return { path, original, text: original, removed: false };
  });
}

/** The exact text a row would send, or the problem that stops it. */
function typed(row: DraftRow): { raw: string } | { problem: string } {
  if (row.original !== undefined && row.text === row.original) return { raw: row.original };
  try {
    return { raw: parseRaw(row.text).raw };
  } catch (error) {
    if (error instanceof DuplicateKeyError) {
      return { problem: `${error.message} Keep one: the server would silently use only the last.` };
    }
    return { problem: 'Enter a JSON value, such as 30, true, "text" or null.' };
  }
}

function touched(row: DraftRow) {
  if (row.original === undefined || row.removed) return true;
  const result = typed(row);
  return !('raw' in result) || result.raw !== row.original;
}

/**
 * Rebuilds a draft on the latest entity after a stale revision: every path the
 * user changed, removed or added keeps the user's choice, every other path
 * takes the latest effective value. The user reviews the result again before
 * anything is sent, so nothing is written blind.
 */
export function rebase(rows: DraftRow[], effective: Map<string, string>): DraftRow[] {
  const mine = new Map(rows.filter(touched).map((row) => [row.path, row]));
  const next = draftFrom(effective).map((row) => {
    const own = mine.get(row.path);
    mine.delete(row.path);
    return own ? { ...row, text: own.text, removed: own.removed } : row;
  });
  // A path the user edited that the latest document no longer has becomes an added path.
  for (const own of mine.values()) {
    if (!own.removed) next.push({ path: own.path, text: own.text, removed: false });
  }
  return next;
}

/**
 * Checks a draft before it is reviewed: every kept value must be JSON, paths
 * must be unique and within the API limits. Returns the exact request body and
 * the changes to confirm. Untouched paths carry the server's text unchanged.
 */
export function evaluate(rows: DraftRow[]) {
  const errors = new Map<string, string>();
  const general: string[] = [];
  const members: string[] = [];
  const changes: Change[] = [];
  const seen = new Set<string>();
  for (const row of rows) {
    if (seen.has(row.path)) {
      errors.set(row.path, 'This path is listed twice.');
      continue;
    }
    seen.add(row.path);
    if (row.removed) {
      if (row.original !== undefined) changes.push({ path: row.path, kind: 'removed', before: row.original });
      continue;
    }
    const result = typed(row);
    if (!('raw' in result)) {
      errors.set(row.path, result.problem);
      continue;
    }
    const after = result.raw;
    members.push(`${JSON.stringify(row.path)}:${after}`);
    if (row.original === undefined) changes.push({ path: row.path, kind: 'added', after });
    else if (after !== row.original) changes.push({ path: row.path, kind: 'changed', before: row.original, after });
  }
  if (members.length > maxPaths) general.push(`An entity can have at most ${maxPaths} paths.`);
  return { body: `{"doc":{${members.join(',')}}}`, changes, errors, general, valid: errors.size === 0 && general.length === 0 };
}

/** Checks the name of a path the user wants to add. Returns an error message, or empty when it can be added. */
export function newPathProblem(rows: DraftRow[], path: string) {
  if (!path.trim()) return 'Enter a path.';
  if (path !== path.trim()) return 'A path cannot start or end with spaces.';
  if (path.length > maxPathLength) return `A path can be at most ${maxPathLength} characters.`;
  if (rows.some((row) => row.path === path)) return 'This path is already listed; edit its value instead.';
  return '';
}

/** Undoes one JSON pointer token (RFC 6901). */
function unescapeToken(token: string) {
  return token.replaceAll('~1', '/').replaceAll('~0', '~');
}

/**
 * Splits the per-path errors of a 422 `invalid_profile_entity` by entity path.
 * Edits point into `/doc/`, reset and resolution into `/effective/`; anything
 * else, and a problem without errors, is returned as a general message.
 */
export function problemsByPath(problem: Problem | undefined) {
  const byPath = new Map<string, string[]>();
  const other: string[] = [];
  for (const error of problem?.errors ?? []) {
    const token = /^\/(?:doc|effective)\/(.+)$/.exec(error.pointer)?.[1];
    if (token === undefined) {
      other.push(error.message);
      continue;
    }
    const path = unescapeToken(token);
    byPath.set(path, [...(byPath.get(path) ?? []), error.message]);
  }
  if (!problem?.errors?.length && problem?.detail) other.push(problem.detail);
  return { byPath, other };
}
