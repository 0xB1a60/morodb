export const plural = (n: number, word: string): string => `${n.toLocaleString()} ${word}${n === 1 ? '' : 's'}`;

export function expiresIn(value?: string): string {
  if (!value) return 'Never';
  const seconds = (new Date(value).getTime() - Date.now()) / 1000;
  if (seconds <= 0) return 'Expired';
  for (const [unit, size] of [['day', 86400], ['hour', 3600], ['minute', 60]] as const) {
    if (seconds >= size) {
      const n = Math.floor(seconds / size);
      return plural(n, unit);
    }
  }
  return 'Under 1 minute';
}

export function expiryText(value?: string): string {
  const left = expiresIn(value);
  if (!value || left === 'Expired') return value ? left : 'Never expires';
  return `Expires in ${left.toLowerCase()}`;
}

export const preview = (raw: string): string => (raw.length > 300 ? raw.slice(0, 300) : raw);

export const isPositiveInteger = (text: string): boolean => /^[1-9]\d*$/.test(text);

export const errorText = (err: unknown): string => (err instanceof Error ? err.message : String(err));
