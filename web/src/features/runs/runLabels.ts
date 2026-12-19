import type { Run, StepRun, TargetResult } from '@/api/schema';

export const RUN_STATE_TEXT: Record<Run['state'], string> = {
  queued: '排队中',
  running: '运行中',
  succeeded: '成功',
  partial: '部分失败',
  failed: '失败',
  needs_review: '结果未知，需核验',
  paused: '已暂停',
  canceled: '已取消',
};

export const RUN_STATE_BADGE: Record<Run['state'], string> = {
  queued: 'badge',
  running: 'badge-info',
  succeeded: 'badge-ok',
  partial: 'badge-warn',
  failed: 'badge-danger',
  needs_review: 'badge-warn',
  paused: 'badge-warn',
  canceled: 'badge',
};

export const STEP_STATE_TEXT: Record<StepRun['state'], string> = {
  pending: '等待中',
  ready: '就绪',
  running: '运行中',
  succeeded: '成功',
  failed: '失败',
  skipped: '已跳过',
  unknown: '结果未知',
};

export const STEP_STATE_BADGE: Record<StepRun['state'], string> = {
  pending: 'badge',
  ready: 'badge-info',
  running: 'badge-info',
  succeeded: 'badge-ok',
  failed: 'badge-danger',
  skipped: 'badge',
  unknown: 'badge-warn',
};

export const TARGET_STATE_TEXT: Record<TargetResult['state'], string> = {
  queued: '排队中',
  dispatched: '已派发',
  accepted: '已接收',
  running: '执行中',
  succeeded: '成功',
  failed: '失败',
  unknown: '结果未知',
};

export const TARGET_STATE_BADGE: Record<TargetResult['state'], string> = {
  queued: 'badge',
  dispatched: 'badge-info',
  accepted: 'badge-info',
  running: 'badge-info',
  succeeded: 'badge-ok',
  failed: 'badge-danger',
  unknown: 'badge-warn',
};

export const TARGET_TYPE_TEXT: Record<TargetResult['target_type'], string> = {
  host: '主机',
  instance: '实例',
  cluster: '集群',
  discovery_run: '发现运行',
  candidate: '候选',
  system: '系统',
};

export const ERROR_CATEGORY_TEXT: Record<string, string> = {
  CONNECT_FAILED: '连接失败',
  AUTH_FAILED: '认证失败',
  ACL_INSUFFICIENT: 'ACL 权限不足',
  VERSION_UNSUPPORTED: '版本不支持',
  ADDRESS_AMBIGUOUS: '地址歧义',
  DISK_FULL: 'Agent 本地磁盘已满',
  WRITE_UNKNOWN: '写入结果未知',
  UNKNOWN: '结果未知',
  connect_failed: '连接失败',
  auth_failed: '认证失败',
  acl_insufficient: 'ACL 权限不足',
  version_unsupported: '版本不支持',
  address_ambiguous: '地址歧义',
  disk_full: 'Agent 本地磁盘已满',
  write_unknown: '写入结果未知',
  other: '其他错误',
};

export function errorCategoryText(code: string | null | undefined): string {
  if (!code) return '—';
  return ERROR_CATEGORY_TEXT[code] ?? code;
}

export function stepTitle(stepKey: string): string {
  const labels: Record<string, string> = {
    discover: '只读发现',
    recheck: '拓扑复核',
  };
  return labels[stepKey] ?? stepKey;
}

export function targetTypeText(type: TargetResult['target_type']): string {
  return TARGET_TYPE_TEXT[type] ?? type;
}
