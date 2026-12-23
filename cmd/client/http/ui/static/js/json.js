// Values are kept as raw text and never go through JSON.parse + JSON.stringify,
// as that changes big numbers and reorders numeric fields.

const isSpace = (c) => c === ' ' || c === '\n' || c === '\r' || c === '\t';

function skipSpace(text, i) {
  while (isSpace(text[i])) i++;
  return i;
}

function stringEnd(text, i) {
  for (i++; i < text.length; i++) {
    if (text[i] === '\\') i++;
    else if (text[i] === '"') return i + 1;
  }
  throw new Error('Unterminated string in JSON');
}

function valueEnd(text, i) {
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
  while (i < text.length && !',]}'.includes(text[i]) && !isSpace(text[i])) i++;
  return i;
}

// elements returns the raw text of every array element
export function elements(text) {
  const result = [];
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
export function members(text) {
  const result = {};
  let i = skipSpace(text, skipSpace(text, 0) + 1);
  while (i < text.length && text[i] !== '}') {
    const nameEnd = stringEnd(text, i);
    const name = JSON.parse(text.slice(i, nameEnd));
    i = skipSpace(text, skipSpace(text, nameEnd) + 1);
    const end = valueEnd(text, i);
    result[name] = text.slice(i, end);
    i = skipSpace(text, end);
    if (text[i] === ',') i = skipSpace(text, i + 1);
  }
  return result;
}

// parseKV parses everything except the value, which stays raw
export function parseKV(text) {
  const result = {};
  for (const [name, raw] of Object.entries(members(text))) {
    result[name] = name === 'value' ? raw : JSON.parse(raw);
  }
  return result;
}

export const parseKVs = (text) => elements(text).map(parseKV);

// withRawValue returns item as a JSON object with the raw value text added, so that the value is not reformatted
export function withRawValue(item, value) {
  const json = JSON.stringify(item);
  return `${json.slice(0, -1)}${json === '{}' ? '' : ','}"value":${value}}`;
}

function reformat(text, pretty) {
  const out = [];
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

export const pretty = (text) => reformat(text, true);
export const compact = (text) => reformat(text, false);

// checkObject returns the compact text, or throws an error to show to the user
export function checkObject(text) {
  let parsed;
  try {
    parsed = JSON.parse(text);
  } catch (err) {
    throw new Error(`The value isn't valid JSON: ${err.message}`);
  }
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error('The value must be a JSON object, like {"name": "value"}.');
  }
  return compact(text);
}
