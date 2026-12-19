import type { Certificate, Connection, Host } from '@/api/schema';

export const HOST_STATUS_TEXT: Record<Host['status'], string> = {
  pending_approval: '待审核',
  approved: '已批准',
  disabled: '已禁用',
};

export const HOST_STATUS_BADGE: Record<Host['status'], string> = {
  pending_approval: 'badge-warn',
  approved: 'badge-ok',
  disabled: 'badge',
};

export const HOST_STATUS_HINT: Record<Host['status'], string> = {
  pending_approval: '等待管理员审核批准',
  approved: '已批准；连接与证书状态单独展示',
  disabled: '已禁用：立即终止会话并拒绝重连',
};

export const HOST_MODE_TEXT: Record<Host['mode'], string> = {
  shared: '共享',
  exclusive: '独占',
  forbidden: '禁止分配',
};

export const CONNECTION_STATUS_TEXT: Record<Connection['status'], string> = {
  online: '在线',
  unknown: '未知 / 失联',
  disabled: '已禁用',
  never_connected: '从未连接',
};

export const CONNECTION_STATUS_BADGE: Record<Connection['status'], string> = {
  online: 'badge-ok',
  unknown: 'badge-danger',
  disabled: 'badge',
  never_connected: 'badge',
};

export const CERT_PURPOSE_TEXT: Record<Certificate['purpose'], string> = {
  register: '注册证书',
  runtime: '运行证书',
};

export type CertificateState = 'active' | 'revoked' | 'expired';

export const CERT_STATUS_TEXT: Record<CertificateState, string> = {
  active: '有效',
  revoked: '已撤销',
  expired: '已过期',
};

export function certificateState(cert: Certificate, now = Date.now()): CertificateState {
  if (cert.revoked_at) return 'revoked';
  const notAfter = Date.parse(cert.not_after);
  if (!Number.isNaN(notAfter) && notAfter <= now) return 'expired';
  return 'active';
}

export function isHostInScope(host: Host, scopeIdcIds: string[]): boolean {
  if (scopeIdcIds.length === 0) return true;
  return scopeIdcIds.includes(host.idc_id);
}

/** Discovery selection is limited to approved hosts with an online or previously connected agent. */
export function isHostSelectable(host: Host, scopeIdcIds: string[]): boolean {
  if (!isHostInScope(host, scopeIdcIds)) return false;
  if (host.status !== 'approved') return false;
  return host.connection.status === 'online' || host.connection.status === 'unknown';
}

/**
 * Compares the active runtime certificate(s) with the fingerprint reported by the live
 * connection. A non-empty connection fingerprint that matches no active runtime certificate
 * indicates certificate mismatch while the host approval status stays unchanged.
 */
export function runtimeCertificateMismatch(host: Host, certificates: Certificate[] | undefined): string | null {
  const connectionFingerprint = host.connection.certificate_fingerprint?.trim().toLowerCase() ?? '';
  if (!connectionFingerprint) return null;
  const activeRuntime = (certificates ?? []).filter(
    (cert) => cert.purpose === 'runtime' && certificateState(cert) === 'active',
  );
  if (activeRuntime.length === 0) return null;
  const match = activeRuntime.some((cert) => cert.fingerprint.toLowerCase() === connectionFingerprint);
  return match ? null : '连接证书指纹与已登记运行证书指纹不一致';
}
