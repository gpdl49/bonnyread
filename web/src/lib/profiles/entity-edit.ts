import type { Schema } from '$lib/api';

type Entity = Schema['ProfileEntity'];
type Problem = Schema['Problem'];

/**
 * One path of a local-layer edit (PRF-035, PRF-036). `original` is the
 * effective value the user started from as canonical JSON, or undefined for a
 * path the user added; `text` is what the user typed.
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

function canonical(value: unknown) {
  return JSON.stringify(value);
}

/** Starts a draft from the effective document the server returned. */
export function draftFrom(entity: Entity): DraftRow[] {
  return Object.keys(entity.effective).sort().map((path) => {
    const original = canonical(entity.effective[path]);
    return { path, original, text: original, removed: false };
  });
}

function touched(row: DraftRow) {
  return row.original === undefined || row.removed || row.text.trim() !== row.original;
}

/**
 * Rebuilds a draft on the latest entity after a stale revision: every path the
 * user changed, removed or added keeps the user's choice, every other path
 * takes the latest effective value. The user reviews the result again before
 * anything is sent, so nothing is written blind.
 */
export function rebase(rows: DraftRow[], entity: Entity): DraftRow[] {
  const mine = new Map(rows.filter(touched).map((row) => [row.path, row]));
  const next = draftFrom(entity).map((row) => {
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
 * Checks a draft before it is reviewed: every kept value must be JSON, added
 * paths must be named, unique and within the API limits. Returns the document
 * to send and the changes to confirm.
 */
export function evaluate(rows: DraftRow[]) {
  const errors: Record<string, string> = {};
  const doc: Record<string, unknown> = {};
  const changes: Change[] = [];
  const seen = new Set<string>();
  for (const row of rows) {
    if (seen.has(row.path)) {
      errors[row.path] = 'This path is listed twice.';
      continue;
    }
    seen.add(row.path);
    if (row.removed) {
      if (row.original !== undefined) changes.push({ path: row.path, kind: 'removed', before: row.original });
      continue;
    }
    let value: unknown;
    try {
      value = JSON.parse(row.text);
    } catch {
      errors[row.path] = 'Enter a JSON value, such as 30, true, "text" or null.';
      continue;
    }
    doc[row.path] = value;
    const after = canonical(value);
    if (row.original === undefined) changes.push({ path: row.path, kind: 'added', after });
    else if (after !== row.original) changes.push({ path: row.path, kind: 'changed', before: row.original, after });
  }
  if (Object.keys(doc).length > maxPaths) errors[''] = `An entity can have at most ${maxPaths} paths.`;
  return { doc, changes, errors, valid: Object.keys(errors).length === 0 };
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
  const byPath: Record<string, string[]> = {};
  const other: string[] = [];
  for (const error of problem?.errors ?? []) {
    const token = /^\/(?:doc|effective)\/(.+)$/.exec(error.pointer)?.[1];
    if (token !== undefined) (byPath[unescapeToken(token)] ??= []).push(error.message);
    else other.push(error.message);
  }
  if (!problem?.errors?.length && problem?.detail) other.push(problem.detail);
  return { byPath, other };
}
