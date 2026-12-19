export const DISPLAY_TIMEZONE = 'UTC';
export const DISPLAY_TIMEZONE_LABEL = '时间显示：UTC（协调世界时）';

function pad(value: number): string {
  return String(value).padStart(2, '0');
}

/** All API times are RFC3339 UTC; the console renders them in UTC and labels the timezone. */
export function formatUtc(iso: string | null | undefined): string {
  if (!iso) return '—';
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '—';
  return (
    `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())} ` +
    `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}:${pad(date.getUTCSeconds())} UTC`
  );
}

export function formatUtcWithZone(iso: string | null | undefined): string {
  return `${formatUtc(iso)}（${DISPLAY_TIMEZONE}）`;
}

export function formatTimestamp(ms: number | null | undefined): string {
  if (ms === null || ms === undefined) return '—';
  return formatUtc(new Date(ms).toISOString());
}

export function formatCountdown(remainingMs: number): string {
  if (remainingMs <= 0) return '已过期';
  const totalSeconds = Math.ceil(remainingMs / 1000);
  const minutes = Math.floor(totalSeconds / 60);
  const seconds = totalSeconds % 60;
  return `${pad(minutes)}:${pad(seconds)}`;
}

export function formatBytes(value: number): string {
  if (!Number.isFinite(value) || value < 0) return '—';
  if (value < 1024) return `${value} B`;
  if (value < 1024 * 1024) return `${(value / 1024).toFixed(1)} KiB`;
  return `${(value / (1024 * 1024)).toFixed(1)} MiB`;
}

export function isSameOriginPath(target: string): boolean {
  return target.startsWith('/') && !target.startsWith('//') && !target.includes('://');
}
