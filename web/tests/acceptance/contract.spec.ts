import { describe, expect, it } from 'vitest';
import { spawnSync } from 'node:child_process';
import { existsSync, mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { buildUrl, normalizeApiPath } from '@/api/client';
import {
  CONTRACT_CAPABILITIES,
  CONTRACT_COVERAGE,
  CONTRACT_ROLE_ACTIONS,
  SYSTEM_STATUS_PATH,
} from '@/api/schema';

const webRoot = process.cwd();
const generator = path.resolve(webRoot, 'scripts', 'generate-api.mjs');
const realContract = path.resolve(webRoot, '..', '..', 'claude-backend', 'contracts', 'openapi.yaml');
const realExamples = path.resolve(webRoot, '..', '..', 'claude-backend', 'contracts', 'examples');
const mockExamples = path.resolve(webRoot, 'mocks', 'examples');
const defaultContract = path.resolve(webRoot, '..', 'contracts', 'openapi.yaml');

function runGenerator(args: string[]) {
  return spawnSync(process.execPath, [generator, ...args], {
    cwd: webRoot,
    encoding: 'utf8',
    timeout: 60_000,
  });
}

describe('OpenAPI 生成器与客户端合同适配', () => {
  it('客户端路径规范化避免 /api/v1 双前缀，并保留查询参数', () => {
    expect(normalizeApiPath('/api/v1/system/status')).toBe('/api/v1/system/status');
    expect(normalizeApiPath('/system/status')).toBe('/api/v1/system/status');
    expect(normalizeApiPath('system/status')).toBe('/api/v1/system/status');
    expect(normalizeApiPath('/api/v1/api/v1/system/status')).toBe('/api/v1/system/status');
    expect(normalizeApiPath('/api/v1')).toBe('/api/v1');
    expect(buildUrl('/api/v1/system/status')).toMatch(/\/api\/v1\/system\/status$/);
    expect(buildUrl('/api/v1/system/status')).not.toContain('/api/v1/api/v1');
    expect(buildUrl('/hosts', { status: 'approved', limit: 50 })).toContain('?status=approved&limit=50');
    expect(SYSTEM_STATUS_PATH === '/api/v1/system/status' || SYSTEM_STATUS_PATH === '/system/status').toBe(true);
    expect(buildUrl(SYSTEM_STATUS_PATH)).not.toContain('/api/v1/api/v1');
    expect(CONTRACT_CAPABILITIES).toContain('discovery');
    expect(CONTRACT_ROLE_ACTIONS.admin).toContain('host.approve');
    expect(CONTRACT_ROLE_ACTIONS.admin).toContain('host.cert.manage');
    expect(CONTRACT_ROLE_ACTIONS.admin).toContain('roles.manage');
    expect(CONTRACT_ROLE_ACTIONS.admin).toContain('cluster.detach');
    expect(CONTRACT_ROLE_ACTIONS.admin).toContain('instance.reconcile');
    expect(CONTRACT_ROLE_ACTIONS.dba).toContain('discovery.submit');
    expect(CONTRACT_ROLE_ACTIONS.dba).toContain('candidate.confirm');
    expect(CONTRACT_ROLE_ACTIONS.dba).toContain('cluster.detach');
    expect(CONTRACT_ROLE_ACTIONS.dba).toContain('instance.reconcile');
    expect(CONTRACT_ROLE_ACTIONS.dba).not.toContain('host.approve');
    expect(CONTRACT_ROLE_ACTIONS.readonly).toContain('host.read');
    expect(CONTRACT_ROLE_ACTIONS.readonly).toContain('candidate.read');
    expect(CONTRACT_ROLE_ACTIONS.readonly).toContain('cluster.read');
    expect(CONTRACT_ROLE_ACTIONS.readonly).toContain('instance.read');
    expect(CONTRACT_ROLE_ACTIONS.readonly).toContain('run.read');
    expect(CONTRACT_ROLE_ACTIONS.readonly).not.toContain('discovery.submit');
    expect(CONTRACT_ROLE_ACTIONS.readonly).not.toContain('cluster.detach');
    expect(CONTRACT_ROLE_ACTIONS.readonly).not.toContain('instance.reconcile');
    expect(CONTRACT_COVERAGE.appTypes.real.length + CONTRACT_COVERAGE.appTypes.mockOnly.length).toBeGreaterThan(40);
    expect(CONTRACT_COVERAGE.real.paths).toContain('/api/v1/discoveries');
    expect(CONTRACT_COVERAGE.real.paths).toContain('/api/v1/candidates/{id}/confirm');
    expect(CONTRACT_COVERAGE.real.paths).toContain('/api/v1/clusters/{id}');
    expect(CONTRACT_COVERAGE.real.paths).toContain('/api/v1/proxy-groups/{id}/detach');
    expect(CONTRACT_COVERAGE.real.paths).toContain('/api/v1/instances/{id}/reconcile');
    expect(CONTRACT_COVERAGE.real.paths.length).toBe(27);
  });

  it('显式合同路径无效（不存在/目录/缺少参数）时失败且不写入任何输出', () => {
    const tmp = mkdtempSync(path.join(os.tmpdir(), 'api-gen-invalid-'));
    const outDir = path.join(tmp, 'out');
    try {
      for (const args of [
        ['--contract', path.join(tmp, 'missing.yaml'), '--out-dir', outDir],
        ['--contract', path.join(webRoot, 'mocks'), '--out-dir', outDir],
        ['--contract', '--out-dir', outDir],
        ['--unknown-flag'],
      ]) {
        const result = runGenerator(args);
        expect(result.status).not.toBe(0);
        expect(result.stderr).toContain('[api:generate] ERROR');
        expect(existsSync(outDir)).toBe(false);
      }
    } finally {
      rmSync(tmp, { recursive: true, force: true });
    }
  }, 60_000);

  it('显式合法真实合同覆盖全部 FE-01..07 DTO，无 Mock-only 应用类型', () => {
    if (!existsSync(realContract)) return;
    const tmp = mkdtempSync(path.join(os.tmpdir(), 'api-gen-real-'));
    try {
      const result = runGenerator(['--contract', realContract, '--out-dir', tmp]);
      expect(result.status, result.stderr).toBe(0);
      const realSchema = readFileSync(path.join(tmp, 'real-schema.ts'), 'utf8');
      const mockSchema = readFileSync(path.join(tmp, 'mock-schema.ts'), 'utf8');
      const schema = readFileSync(path.join(tmp, 'schema.ts'), 'utf8');
      expect(realSchema).toContain('REAL CONTRACT');
      expect(realSchema).toContain('SystemStatusEnvelope');
      expect(realSchema).toContain('PasswordChangeRequest');
      expect(realSchema).toContain('RunDetailEnvelope');
      expect(realSchema).toContain('ReconcileRequest');
      expect(realSchema).toContain('deadline_at?: string | null;');
      expect(realSchema).toContain('discovery_finalized_at: string | null;');
      expect(realSchema).toContain('process_start_time?: string;');
      expect(realSchema).toContain('observed_process_start_time?: string;');
      expect(realSchema).toMatch(/SessionView: \{[\s\S]*?features: \{[\s\S]*?discovery: boolean;/);
      expect(realSchema).toMatch(/RecheckRequest: \{\s*version: number;/);
      for (const name of [
        'DiscoverySubmitRequest',
        'CandidateMember',
        'CandidateProxy',
        'CandidateConflict',
        'ConfirmRequest',
        'RecheckRequest',
        'ClusterDetail',
        'ClusterShard',
        'ClusterInstance',
        'ProxyGroup',
        'ClusterDifference',
        'DetachRequest',
        'ReconcileEnvelope',
      ]) {
        expect(realSchema).toContain(name);
      }
      expect(realSchema).not.toContain('CandidateUnrecognized');
      expect(mockSchema).toContain('TEMPORARY MOCK CONTRACT');
      expect(schema).toContain('export type { paths as RealContractPaths } from');
      expect(schema).toContain('export const SYSTEM_STATUS_PATH = "/api/v1/system/status" as const;');
      expect(schema).toContain('"source": "../../claude-backend/contracts/openapi.yaml"');
      const mockOnlyLine = schema
        .split('\n')
        .find((line) => line.startsWith('// Mock-only app DTOs (待联调):'))!;
      const realCoveredLine = schema
        .split('\n')
        .find((line) => line.startsWith('// Real-covered app DTOs:'))!;
      expect(mockOnlyLine).toContain('(none)');
      for (const name of [
        'SystemStatus',
        'SessionView',
        'RoleView',
        'Host',
        'RunDetail',
        'HostList',
        'DiscoverySubmitRequest',
        'Candidate',
        'CandidateMember',
        'ConfirmRequest',
        'RecheckRequest',
        'ClusterDetail',
        'ClusterSummary',
        'DetachRequest',
        'ReconcileRequest',
        'CandidateList',
        'ClusterDetachResponse',
        'ProxyGroupDetachResponse',
        'ReconcileResponse',
      ]) {
        expect(realCoveredLine).toContain(name);
      }
      const mockExportBlock = schema.match(
        /export type \{\n([\s\S]*?)\n\} from '\.\/mock-schema';/,
      )?.[1];
      expect(mockExportBlock).toBeUndefined();
      const realExportBlock = schema.match(
        /export type \{\n([\s\S]*?)\n\} from '\.\/real-schema';/,
      )?.[1];
      expect(realExportBlock).toContain('SessionView');
      expect(realExportBlock).toContain('Candidate');
      expect(realExportBlock).toContain('ClusterDetail');
      expect(realExportBlock).toContain('ReconcileRequest');
      expect(realExportBlock).toContain('ProxyGroupDetachResponse');
      expect(schema).toContain('"mockOnly": []');
      expect(schema).toContain('"pinnedDespiteRealSchema": []');
      for (const pathName of [
        '"/api/v1/sessions"',
        '"/api/v1/me/password"',
        '"/api/v1/sessions/current"',
        '"/api/v1/roles/{id}"',
        '"/api/v1/hosts"',
        '"/api/v1/hosts/{id}/approve"',
        '"/api/v1/discoveries"',
        '"/api/v1/candidates/{id}/recheck"',
        '"/api/v1/candidates/{id}/confirm"',
        '"/api/v1/clusters/{id}/detach"',
        '"/api/v1/proxy-groups/{id}/detach"',
        '"/api/v1/instances/{id}/reconcile"',
      ]) {
        expect(schema).toContain(pathName);
      }
    } finally {
      rmSync(tmp, { recursive: true, force: true });
    }
  }, 60_000);

  it('默认合同选择：合并后 ../contracts 优先，否则回退 Mock 单合同', () => {
    const tmp = mkdtempSync(path.join(os.tmpdir(), 'api-gen-default-'));
    try {
      const result = runGenerator(['--out-dir', tmp]);
      expect(result.status, result.stderr).toBe(0);
      const schema = readFileSync(path.join(tmp, 'schema.ts'), 'utf8');
      const realSchema = readFileSync(path.join(tmp, 'real-schema.ts'), 'utf8');
      if (existsSync(defaultContract)) {
        expect(schema).not.toContain('NOT AVAILABLE');
        expect(realSchema).toContain('REAL CONTRACT');
        expect(realSchema).toContain('SystemStatusEnvelope');
      } else {
        expect(schema).toContain('Real contract: NOT AVAILABLE');
        expect(realSchema).toContain('No real contract was available');
        expect(schema).toContain('export type {');
        expect(schema).toContain("from './mock-schema'");
        expect(schema).toContain('"source": "mocks/openapi.v1a.yaml"');
        const mockOnlyLine = schema
          .split('\n')
          .find((line) => line.startsWith('// Mock-only app DTOs (待联调):'))!;
        for (const name of [
          'SystemStatus',
          'SessionView',
          'Candidate',
          'ConfirmRequest',
          'ClusterDetail',
          'ReconcileRequest',
        ]) {
          expect(mockOnlyLine).toContain(name);
        }
      }
    } finally {
      rmSync(tmp, { recursive: true, force: true });
    }
  }, 60_000);

  it('FE-05..07 后端真实样例已复制并保持关键真实字段', () => {
    const expected = [
      'discovery-accepted.json',
      'candidates.json',
      'candidate.json',
      'candidate-recheck.json',
      'candidate-confirm.json',
      'error-stale-review.json',
      'error-validation-failed.json',
      'clusters.json',
      'cluster.json',
      'detach-cluster.json',
      'detach-proxy-group.json',
      'reconcile-same.json',
      'reconcile-replacement.json',
    ];
    for (const file of expected) {
      expect(existsSync(path.join(mockExamples, file)), file).toBe(true);
    }
    const read = (file: string) =>
      JSON.parse(readFileSync(path.join(mockExamples, file), 'utf8')) as Record<string, any>;
    expect(read('discovery-accepted.json').data.run_id).toBeTruthy();
    const candidate = read('candidate.json').data;
    expect(candidate.primary_idc_id).toBeTruthy();
    expect(candidate.review_status).toBe('passed');
    expect(candidate.members[0].observed).toBe(true);
    expect(candidate.conflicts[0]).toHaveProperty('blocking');
    expect(read('candidates.json').data.items[0].status).toBe('reviewed');
    expect(read('candidate-confirm.json').data.cluster_id).toBeTruthy();
    expect(read('candidate-recheck.json').data.run_id).toBeTruthy();
    expect(read('error-stale-review.json').error.code).toBe('STALE_REVIEW');
    expect(read('error-validation-failed.json').error.code).toBe('VALIDATION_FAILED');
    expect(read('clusters.json').data.items[0].freshness.state).toBe('fresh');
    const cluster = read('cluster.json').data;
    expect(cluster.shards[0].master.id).toBeTruthy();
    expect(cluster.shards[0].replicas[0].observed_role).toBe('replica');
    expect(cluster.differences[0].confirmed).toBeTruthy();
    expect(read('detach-cluster.json').data.detached).toBe(true);
    expect(read('detach-proxy-group.json').data.proxy_group_id).toBeTruthy();
    expect(read('reconcile-same.json').data.decision).toBe('same_instance');
    expect(read('reconcile-replacement.json').data.new_instance_id).toBeTruthy();
    if (existsSync(realExamples)) {
      for (const file of readdirSync(realExamples)) {
        const source = path.join(realExamples, file);
        const copy = path.join(mockExamples, file);
        expect(existsSync(copy), file).toBe(true);
        expect(readFileSync(copy, 'utf8').replace(/\r\n/g, '\n'), file)
          .toBe(readFileSync(source, 'utf8').replace(/\r\n/g, '\n'));
      }
    }
  });
});
