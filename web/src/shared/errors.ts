export type ErrorKind =
  | 'unauthorized'
  | 'forbidden'
  | 'not_found'
  | 'conflict'
  | 'validation'
  | 'rate_limited'
  | 'unavailable'
  | 'timeout'
  | 'network'
  | 'canceled'
  | 'invalid_response'
  | 'unknown';

export function classifyError(error: unknown): ErrorKind {
  if (!(error instanceof Error) || !('status' in error)) return 'unknown';
  const err = error as { status?: number; code?: string };
  const status = err.status ?? 0;
  if (status === 401) return 'unauthorized';
  if (status === 403) return 'forbidden';
  if (status === 404) return 'not_found';
  if (status === 409) return 'conflict';
  if (status === 422) return 'validation';
  if (status === 429) return 'rate_limited';
  if (status === 503) return 'unavailable';
  if (err.code === 'CLIENT_TIMEOUT') return 'timeout';
  if (err.code === 'CANCELED') return 'canceled';
  if (err.code === 'INVALID_RESPONSE') return 'invalid_response';
  if (err.code === 'NETWORK_ERROR' || status === 0) return 'network';
  return 'unknown';
}

/** Distinct copy for error kinds vs empty/no-permission/disabled states. */
export function errorCopy(error: unknown): string {
  if (error instanceof Error && 'code' in error) {
    switch (error.code) {
      case 'FEATURE_DISABLED': return '当前环境未启用发现与拓扑复核';
      case 'CSRF_INVALID': return '会话验证失败，请刷新页面或重新登录后再试';
      case 'INSTANCE_ISOLATED': return '存在隔离实例，请先完成身份对账，再解除关联';
      case 'STALE_VERSION': return '观测或绑定版本已变化，请刷新并核对最新记录';
      case 'REVIEW_PENDING': return '拓扑复核正在处理，请等待完成后刷新';
      case 'IDEMPOTENCY_CONFLICT': return '请求键已用于不同内容，请核对原操作结果';
      case 'DISCOVERY_FINALIZATION_TIMEOUT': return '候选生成尚未完成，请重试查询';
    }
  }
  const kind = classifyError(error);
  switch (kind) {
    case 'unauthorized':
      return '会话已失效，请重新登录';
    case 'forbidden':
      return '无权访问该内容或执行该操作';
    case 'not_found':
      return '对象不存在或不在当前授权范围';
    case 'conflict':
      return '资源状态已变化，请重新加载最新内容后确认';
    case 'validation':
      return '提交内容不符合要求，请按提示修正';
    case 'rate_limited':
      return '请求过于频繁，请稍后重试';
    case 'unavailable':
      return '依赖服务暂不可用，请稍后重试';
    case 'timeout':
      return '请求超时，结果未知，请使用原请求键查询，不要重复提交';
    case 'network':
      return '网络连接失败，请检查网络后重试';
    case 'canceled':
      return '请求已取消';
    case 'invalid_response':
      return '服务端未返回有效的业务响应，请稍后重试';
    default:
      return '发生未预期错误，请复制问题信息联系管理员';
  }
}

export const STATE_COPY = {
  empty: {
    title: '暂无数据',
    hint: '当前筛选条件下没有记录',
  },
  forbidden: {
    title: '无权访问',
    hint: '当前账号缺少查看该内容的权限',
  },
  disabled: {
    title: '功能未启用',
    hint: '当前部署版本或功能开关未开放此入口',
  },
  partial: {
    title: '部分失败',
    hint: '部分目标未成功，请查看逐机结果',
  },
  unknown: {
    title: '状态未知',
    hint: '失联或证据不足时不推断数据库状态',
  },
} as const;

export type StateKind = keyof typeof STATE_COPY;

export function stateCopy(kind: StateKind): { title: string; hint: string } {
  return STATE_COPY[kind];
}

export function validationFieldError(error: unknown, field: string): string | undefined {
  if (!(error instanceof Error) || !('fields' in error)) return undefined;
  const fields = (error as { fields?: Record<string, string> }).fields;
  return fields?.[field];
}
