// keys are written as keyspace/key, or as ["keyspace", "key"] when that is ambiguous
export function formatKey({ keyspace, key }) {
  if (/[/\s[]/.test(keyspace) || /^\s|\s$|[\n\r]/.test(key)) return JSON.stringify([keyspace, key]);
  return `${keyspace}/${key}`;
}

export function parseKeys(text) {
  const seen = new Map();
  for (const line of text.split('\n').map((l) => l.trim()).filter(Boolean)) {
    let keyspace;
    let key;
    if (line.startsWith('[')) {
      try {
        [keyspace, key] = JSON.parse(line);
      } catch { /* reported below */ }
    } else {
      const slash = line.indexOf('/');
      if (slash > 0) [keyspace, key] = [line.slice(0, slash), line.slice(slash + 1)];
    }
    if (typeof keyspace !== 'string' || typeof key !== 'string' || !keyspace || !key) {
      throw new Error(`"${line}" isn't a key. Write it as keyspace/key.`);
    }
    seen.set(JSON.stringify([keyspace, key]), { keyspace, key });
  }
  if (seen.size === 0) throw new Error('Enter at least one key, as keyspace/key.');
  return [...seen.values()];
}

export const sameKey = (a, b) => a.keyspace === b.keyspace && a.key === b.key;
