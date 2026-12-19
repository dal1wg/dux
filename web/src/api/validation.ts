export function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

export function isNonemptyString(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0;
}

export function isUuid(value: unknown): value is string {
  return typeof value === 'string' && /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i.test(value);
}

export function isSession(data: Record<string, unknown>): boolean {
  const { user, actions, scopes, csrf_token: csrfToken, expires_at: expiresAt } = data;
  return isRecord(user) && isUuid(user.id) && isNonemptyString(user.username) &&
    (user.role === 'admin' || user.role === 'dba' || user.role === 'readonly') &&
    typeof user.must_change_password === 'boolean' &&
    Array.isArray(actions) && actions.every(isNonemptyString) &&
    Array.isArray(scopes) && scopes.every((scope) => isRecord(scope) &&
      isNonemptyString(scope.action) && typeof scope.project_id === 'string' &&
      typeof scope.idc_id === 'string' && typeof scope.target_id === 'string' &&
      (scope.expires_at === null || typeof scope.expires_at === 'string')) &&
    isNonemptyString(csrfToken) && isNonemptyString(expiresAt) && Number.isFinite(Date.parse(expiresAt));
}
