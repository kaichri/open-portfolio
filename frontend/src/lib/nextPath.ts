const DEFAULT_NEXT_PATH = '/overview?scope=all';

/**
 * Restricts post-login redirects to same-origin application paths.
 * Rejects absolute URLs, protocol-relative targets, backslashes, control characters and login loops.
 */
export function sanitizeNextPath(raw: string | undefined | null): string {
  if (typeof raw !== 'string' || raw.length === 0 || raw.length > 2048) return DEFAULT_NEXT_PATH;
  if (!raw.startsWith('/') || raw.startsWith('//') || raw.startsWith('/\\')) return DEFAULT_NEXT_PATH;
  if (raw.includes('\\')) return DEFAULT_NEXT_PATH;
  if (/[\u0000-\u001f\u007f]/.test(raw)) return DEFAULT_NEXT_PATH;
  const lower = raw.toLowerCase();
  if (lower === '/login' || lower.startsWith('/login?') || lower.startsWith('/login/') || lower.startsWith('/login#')) {
    return DEFAULT_NEXT_PATH;
  }
  return raw;
}
