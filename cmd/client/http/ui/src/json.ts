import { errorText } from './format.ts';
import type { KeyRef } from './keys.ts';

// Values are kept as raw text and never go through JSON.parse + JSON.stringify,
// as that changes big numbers and reorders numeric fields.

export interface Trace {
  label: string;
  pass: boolean;
  props: string[];
  children?: Trace[];
}

// KV is what the API returns for a key. The value is raw, and empty for a key that was deleted
export interface KV extends KeyRef {
  value: string;
  version: number;
  expires_at?: string;
  is_deleted?: boolean;
  trace?: Trace;
}

// Change is a changed field. The value is raw, and undefined for a field that is removed
export interface Change {
  names: string[];
  value?: string;
}

const isSpace = (c: string | undefined): boolean => c === ' ' || c === '\n' || c === '\r' || c === '\t';

function skipSpace(text: string, i: number): number {
  while (isSpace(text[i])) i++;
  return i;
}

function stringEnd(text: string, i: number): number {
  for (i++; i < text.length; i++) {
    if (text[i] === '\\') i++;
    else if (text[i] === '"') return i + 1;
  }
  throw new Error('Unterminated string in JSON');
}

function valueEnd(text: string, i: number): number {
  if (text[i] === '"') return stringEnd(text, i);
  if (text[i] === '{' || text[i] === '[') {
    let depth = 0;
    while (i < text.length) {
      const c = text[i];
      if (c === '"') {
        i = stringEnd(text, i);
        continue;
      }
      i++;
      if (c === '{' || c === '[') depth++;
      else if ((c === '}' || c === ']') && --depth === 0) return i;
    }
    throw new Error('Unterminated JSON');
  }
  while (i < text.length && !',]}'.includes(text.charAt(i)) && !isSpace(text[i])) i++;
  return i;
}

// elements returns the raw text of every array element
export function elements(text: string): string[] {
  const result: string[] = [];
  let i = skipSpace(text, skipSpace(text, 0) + 1);
  while (i < text.length && text[i] !== ']') {
    const end = valueEnd(text, i);
    result.push(text.slice(i, end));
    i = skipSpace(text, end);
    if (text[i] === ',') i = skipSpace(text, i + 1);
  }
  return result;
}

// members returns the raw text of every object member, by name
export function members(text: string): Record<string, string> {
  // without a prototype, "__proto__" is a name like any other
  const result = Object.create(null) as Record<string, string>;
  let i = skipSpace(text, skipSpace(text, 0) + 1);
  while (i < text.length && text[i] !== '}') {
    const nameEnd = stringEnd(text, i);
    const name = JSON.parse(text.slice(i, nameEnd)) as string;
    i = skipSpace(text, skipSpace(text, nameEnd) + 1);
    const end = valueEnd(text, i);
    result[name] = text.slice(i, end);
    i = skipSpace(text, end);
    if (text[i] === ',') i = skipSpace(text, i + 1);
  }
  return result;
}

// parseKV parses everything except the value, which stays raw
export function parseKV(text: string): KV {
  const result: Record<string, unknown> = { value: '' };
  for (const [name, raw] of Object.entries(members(text))) {
    result[name] = name === 'value' ? raw : JSON.parse(raw);
  }
  return result as unknown as KV;
}

export const parseKVs = (text: string): KV[] => elements(text).map(parseKV);

// withRawValue returns item as a JSON object with the raw value text added, so that the value is not reformatted
export function withRawValue(item: object, value: string): string {
  const json = JSON.stringify(item);
  return `${json.slice(0, -1)}${json === '{}' ? '' : ','}"value":${value}}`;
}

function reformat(text: string, pretty: boolean): string {
  const out: string[] = [];
  let depth = 0;
  const newLine = () => { if (pretty) out.push('\n', '  '.repeat(depth)); };
  for (let i = skipSpace(text, 0); i < text.length; i = skipSpace(text, i)) {
    const c = text[i];
    if (c === '{' || c === '[') {
      const next = skipSpace(text, i + 1);
      if (text[next] === '}' || text[next] === ']') {
        out.push(c, text[next]);
        i = next + 1;
        continue;
      }
      out.push(c);
      depth++;
      newLine();
      i++;
    } else if (c === '}' || c === ']') {
      depth--;
      newLine();
      out.push(c);
      i++;
    } else if (c === ',') {
      out.push(c);
      newLine();
      i++;
    } else if (c === ':') {
      out.push(pretty ? ': ' : ':');
      i++;
    } else {
      const end = Math.max(valueEnd(text, i), text[i] === '"' ? 0 : i + 1);
      // a name is followed by ':', which valueEnd does not stop at for strings
      out.push(text.slice(i, end));
      i = end;
    }
  }
  return out.join('');
}

export const pretty = (text: string): string => reformat(text, true);
export const compact = (text: string): string => reformat(text, false);

// checkObject returns the compact text, or throws an error to show to the user
export function checkObject(text: string): string {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (err) {
    throw new Error(`The value isn't valid JSON: ${errorText(err)}`);
  }
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error('The value must be a JSON object, like {"name": "value"}.');
  }
  return compact(text);
}

const isObject = (raw: string): boolean => raw.startsWith('{');
// an object such as {"morodb_internal": true, "type": "vector", ...} stands for a value, and is not one with fields
function isMarker(raw: string): boolean {
  if (!isObject(raw)) return false;
  const { morodb_internal: internal } = members(raw);
  return internal === 'true';
}

// patchPath returns the path of a field for a patch
export function patchPath(names: string[]): string {
  return names.map((name) => {
    // only a quote can be escaped in a path, and not a backslash before it
    if (/\\("|$)/.test(name)) throw new Error(`The field ${JSON.stringify(name)} can't be changed on its own because of its name. Replace the document instead.`);
    return `"${name.replaceAll('"', '\\"')}"`;
  }).join('.');
}

// changes returns what turns one compact object into another. An array is compared as a whole. The order of the fields is not compared
export function changes(before: string, after: string, parents: string[] = []): Change[] {
  const old = members(before);
  const next = members(after);
  const result: Change[] = [];
  for (const name of new Set(Object.keys(old)).difference(new Set(Object.keys(next)))) {
    result.push({ names: [...parents, name] });
  }
  for (const [name, value] of Object.entries(next)) {
    const names = [...parents, name];
    const previous = old[name];
    if (previous === value) continue;
    if (previous !== undefined && isObject(previous) && isObject(value) && !isMarker(value)) result.push(...changes(previous, value, names));
    else result.push({ names, value });
  }
  return result;
}

// plainNumbers returns the names of every field that is an array of only numbers, as a vector is when it has no marker
export function plainNumbers(raw: string, names: string[] = []): string[][] {
  if (isObject(raw)) {
    if (isMarker(raw)) return [];
    return Object.entries(members(raw)).flatMap(([name, value]) => plainNumbers(value, [...names, name]));
  }
  if (!raw.startsWith('[')) return [];
  const items = elements(raw);
  return items.length && items.every((item) => /^[-\d]/.test(item)) ? [names] : [];
}
