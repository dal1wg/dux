// Generates TypeScript DTOs from OpenAPI contracts.
//
// Sources:
//   1. Real backend contract: explicit `--contract <path>` (relative to cwd or absolute),
//      otherwise the post-merge default `../contracts/openapi.yaml`.
//      An invalid explicit contract path MUST fail without writing any output.
//   2. Temporary mock contract: `mocks/openapi.v1a.yaml` for endpoints not yet covered by
//      the real contract (FE-05..07 discovery candidates/clusters etc).
//
// Outputs:
//   - src/api/real-schema.ts : real-contract types only (authoritative when available)
//   - src/api/mock-schema.ts : temporary mock-only types
//   - src/api/schema.ts      : app DTO entrypoint exporting real types first and mock types
//                              only for app DTOs not covered by the real contract.
import { existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import openapiTS, { astToString } from 'openapi-typescript';

const here = path.dirname(fileURLToPath(import.meta.url));
const webRoot = path.resolve(here, '..');
const MOCK_CONTRACT = path.resolve(webRoot, 'mocks', 'openapi.v1a.yaml');
const DEFAULT_REAL_CONTRACT = path.resolve(webRoot, '..', 'contracts', 'openapi.yaml');
const API_DIR = path.resolve(webRoot, 'src', 'api');

const REAL_APP_DTOS = [
  // FE-01..FE-07 aligned with the real contract
  'SystemStatus',
  'DependencyStatus',
  'SchemaStatus',
  'User',
  'Grant',
  'LoginRequest',
  'SessionView',
  'PasswordChangeRequest',
  'RoleView',
  'RoleUpdateRequest',
  'GrantInput',
  'AuditEvent',
  'IDC',
  'Connection',
  'Certificate',
  'CertificateRegisterRequest',
  'Host',
  'HostCreateRequest',
  'Run',
  'StepRun',
  'TargetResult',
  'RunSummary',
  'RunDetail',
  'DiscoverySubmitRequest',
  'Candidate',
  'CandidateMember',
  'CandidateProxy',
  'CandidateConflict',
  'ConfirmRequest',
  'RecheckRequest',
  'Freshness',
  'ClusterSummary',
  'ClusterDetail',
  'DetachRequest',
  'ReconcileRequest',
];

const MOCK_PINNED_APP_DTOS = [];

const DIRECT_APP_DTOS = [...REAL_APP_DTOS, ...MOCK_PINNED_APP_DTOS];

const DERIVED_APP_DTOS = [
  { name: 'AuditEventList', expr: "AuditListEnvelope['data']", requires: ['AuditListEnvelope'] },
  { name: 'RoleList', expr: "RoleListEnvelope['data']", requires: ['RoleListEnvelope'] },
  { name: 'IDCList', expr: "IDCListEnvelope['data']", requires: ['IDCListEnvelope'] },
  { name: 'HostList', expr: "HostListEnvelope['data']", requires: ['HostListEnvelope'] },
  { name: 'RevokedResponse', expr: "RevokedEnvelope['data']", requires: ['RevokedEnvelope'] },
  { name: 'PasswordChangeResponse', expr: "PasswordChangedEnvelope['data']", requires: ['PasswordChangedEnvelope'] },
  { name: 'DiscoveryAcceptedResponse', expr: "OperationAcceptedEnvelope['data']", requires: ['OperationAcceptedEnvelope'] },
  { name: 'RecheckResponse', expr: "OperationAcceptedEnvelope['data']", requires: ['OperationAcceptedEnvelope'] },
  { name: 'ConfirmResponse', expr: "ConfirmEnvelope['data']", requires: ['ConfirmEnvelope'] },
  { name: 'CandidateList', expr: "CandidateListEnvelope['data']", requires: ['CandidateListEnvelope'] },
  { name: 'ClusterList', expr: "ClusterListEnvelope['data']", requires: ['ClusterListEnvelope'] },
  { name: 'ClusterDetachResponse', expr: "ClusterDetachEnvelope['data']", requires: ['ClusterDetachEnvelope'] },
  { name: 'ProxyGroupDetachResponse', expr: "ProxyGroupDetachEnvelope['data']", requires: ['ProxyGroupDetachEnvelope'] },
  { name: 'ReconcileResponse', expr: "ReconcileEnvelope['data']", requires: ['ReconcileEnvelope'] },
];

function fail(message) {
  console.error(`[api:generate] ERROR: ${message}`);
  process.exit(1);
}

function parseArgs(argv) {
  let contract = null;
  let outDir = null;
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--help' || arg === '-h') {
      console.log(`Usage: npm run api:generate [-- --contract <path>] [--out-dir <path>]

Without --contract, the generator prefers ../contracts/openapi.yaml (post-merge default)
and falls back to mocks/openapi.v1a.yaml when the default does not exist.
When --contract is provided it must exist, be a file and parse as OpenAPI; otherwise the
command fails and leaves generated files untouched.
--out-dir overrides the output directory (default: src/api); intended for isolated verification.`);
      process.exit(0);
    }
    if (arg === '--contract') {
      const value = argv[i + 1];
      if (!value || value.startsWith('--')) fail('--contract requires a path');
      contract = value;
      i += 1;
      continue;
    }
    if (arg.startsWith('--contract=')) {
      contract = arg.slice('--contract='.length);
      if (!contract) fail('--contract requires a path');
      continue;
    }
    if (arg === '--out-dir') {
      const value = argv[i + 1];
      if (!value || value.startsWith('--')) fail('--out-dir requires a path');
      outDir = value;
      i += 1;
      continue;
    }
    if (arg.startsWith('--out-dir=')) {
      outDir = arg.slice('--out-dir='.length);
      if (!outDir) fail('--out-dir requires a path');
      continue;
    }
    fail(`unknown argument: ${arg}`);
  }
  return { contract, outDir };
}

function displayPath(absPath) {
  return path.relative(webRoot, absPath).replace(/\\/g, '/') || '.';
}

function assertReadableFile(absPath, label) {
  if (!existsSync(absPath)) fail(`${label} not found: ${absPath}`);
  let stat;
  try {
    stat = statSync(absPath);
  } catch (error) {
    fail(`${label} is not readable: ${absPath} (${error.message})`);
  }
  if (!stat.isFile()) fail(`${label} is not a file: ${absPath}`);
  if (stat.size === 0) fail(`${label} is empty: ${absPath}`);
}

function extractSchemaNames(generatedBody) {
  const start = generatedBody.indexOf('export interface components');
  if (start < 0) return [];
  const end = generatedBody.indexOf('export type $defs', start);
  const section = generatedBody.slice(start, end > start ? end : undefined);
  const schemasAt = section.indexOf('schemas: {');
  if (schemasAt < 0) return [];
  const names = [];
  const lines = section.slice(schemasAt).split(/\r?\n/);
  for (let i = 1; i < lines.length; i += 1) {
    const line = lines[i];
    if (/^    \S/.test(line)) break;
    const match = line.match(/^        ([A-Za-z][A-Za-z0-9_]*):/);
    if (match && !names.includes(match[1])) names.push(match[1]);
  }
  return names;
}

function extractPathNames(generatedBody) {
  const start = generatedBody.indexOf('export interface paths');
  if (start < 0) return [];
  const end = generatedBody.indexOf('export interface components', start);
  const section = generatedBody.slice(start, end > start ? end : undefined);
  const names = [];
  const lines = section.split(/\r?\n/);
  for (const line of lines) {
    const match = line.match(/^    "([^"]+)": \{/);
    if (match && !names.includes(match[1])) names.push(match[1]);
  }
  return names;
}

function extractMeta(yamlText) {
  const titleMatch = yamlText.match(/^\s{2}title:\s*(.+)$/m);
  const versionMatch = yamlText.match(/^\s{2}version:\s*(.+)$/m);
  return {
    title: titleMatch ? titleMatch[1].trim() : '',
    version: versionMatch ? versionMatch[1].trim() : '',
  };
}

function extractExtensions(yamlText) {
  const lines = yamlText.split(/\r?\n/);
  function block(name) {
    const start = lines.findIndex((line) => line.trimEnd() === `${name}:`);
    if (start < 0) return [];
    const out = [];
    for (let i = start + 1; i < lines.length; i += 1) {
      const line = lines[i];
      if (line && !line.startsWith(' ') && !line.startsWith('#')) break;
      out.push(line);
    }
    return out;
  }

  const capabilities = [];
  for (const line of block('x-capabilities')) {
    const match = line.match(/^  ([A-Za-z][A-Za-z0-9_]*):/);
    if (match) capabilities.push(match[1]);
  }

  const roleActions = {};
  let currentRole = null;
  for (const line of block('x-role-actions')) {
    const roleMatch = line.match(/^  ([A-Za-z][A-Za-z0-9_-]*):\s*$/);
    if (roleMatch) {
      currentRole = roleMatch[1];
      roleActions[currentRole] = [];
      continue;
    }
    const actionMatch = line.match(/^\s{4}-\s*(\S+)\s*$/);
    if (actionMatch && currentRole) roleActions[currentRole].push(actionMatch[1]);
  }
  return { capabilities, roleActions };
}

function buildAliases(schemaNames, contractLabel) {
  const aliases = new Map();
  for (const name of schemaNames) {
    // `Error` is a global type name; expose it as ErrorDetail instead.
    if (name === 'Error') continue;
    aliases.set(name, `components['schemas']['${name}']`);
  }
  if (schemaNames.includes('Error')) {
    aliases.set('ErrorDetail', "components['schemas']['Error']");
  }
  for (const derived of DERIVED_APP_DTOS) {
    if (derived.requires.every((required) => aliases.has(required)) && !aliases.has(derived.name)) {
      aliases.set(derived.name, derived.expr);
    }
  }
  return aliases;
}

function renderAliases(aliases) {
  return [...aliases.entries()]
    .map(([name, expr]) => `export type ${name} = ${expr};`)
    .join('\n');
}

function renderSchemaFile({ sourceLabel, meta, body, aliases }) {
  const headerLines = [
    '/* eslint-disable */',
    '// AUTO-GENERATED by `npm run api:generate`. Do not edit manually.',
    `// Source: REAL CONTRACT ${sourceLabel}`,
  ];
  if (meta.title || meta.version) {
    headerLines.push(`// Contract: ${meta.title || '(untitled)'} v${meta.version || '?'}`);
  }
  headerLines.push('// These types are authoritative for the endpoints covered by the real contract.');
  return `${headerLines.join('\n')}\n\n${body}\n\n// ---- Real contract type aliases ----\n${renderAliases(aliases)}\n`;
}

function renderMockSchemaFile({ body, aliases }) {
  const header = `/* eslint-disable */
// AUTO-GENERATED by \`npm run api:generate\`. Do not edit manually.
// Source: TEMPORARY MOCK CONTRACT mocks/openapi.v1a.yaml
// Mock-only DTOs for endpoints not yet covered by ../contracts/openapi.yaml (待联调).
// Do not treat these types as real backend contract types.

`;
  return `${header}${body}\n\n// ---- Temporary mock type aliases ----\n${renderAliases(aliases)}\n`;
}

async function generateTypes(contractPath, label) {
  let ast;
  try {
    ast = await openapiTS(pathToFileURL(contractPath));
  } catch (error) {
    fail(`${label} failed to parse as OpenAPI (${contractPath}): ${error.message}`);
  }
  const body = astToString(ast);
  if (!body.includes('export interface paths') || !body.includes('export interface components')) {
    fail(`${label} did not produce an OpenAPI paths/components schema: ${contractPath}`);
  }
  return body;
}

async function main() {
  const args = parseArgs(process.argv.slice(2));
  assertReadableFile(MOCK_CONTRACT, 'mock contract');

  let realPath = null;
  let realExplicit = false;
  if (args.contract !== null) {
    realPath = path.resolve(process.cwd(), args.contract);
    assertReadableFile(realPath, 'explicit --contract');
    realExplicit = true;
  } else if (existsSync(DEFAULT_REAL_CONTRACT)) {
    assertReadableFile(DEFAULT_REAL_CONTRACT, 'default real contract');
    realPath = DEFAULT_REAL_CONTRACT;
  }

  // Parse both contracts before touching any generated file so failures leave outputs intact.
  const mockYamlText = readFileSync(MOCK_CONTRACT, 'utf8');
  const mockBody = await generateTypes(MOCK_CONTRACT, 'mock contract');
  const mockSchemas = extractSchemaNames(mockBody);
  const mockPaths = extractPathNames(mockBody);
  const mockAliases = buildAliases(mockSchemas, 'mock');
  const mockMeta = extractMeta(mockYamlText);
  const mockExt = extractExtensions(mockYamlText);

  let realBody = null;
  let realSchemas = [];
  let realPaths = [];
  let realAliases = new Map();
  let realMeta = { title: '', version: '' };
  let realSourceLabel = null;
  let realYamlText = '';
  if (realPath) {
    realYamlText = readFileSync(realPath, 'utf8');
    realBody = await generateTypes(realPath, realExplicit ? 'explicit contract' : 'default real contract');
    realSchemas = extractSchemaNames(realBody);
    realPaths = extractPathNames(realBody);
    realAliases = buildAliases(realSchemas, displayPath(realPath));
    realSourceLabel = displayPath(realPath);
    realMeta = extractMeta(realYamlText);
    if (realSchemas.length === 0) {
      fail(`real contract contains no component schemas: ${realPath}`);
    }
  }

  // App DTOs: prefer real contract types; any DTO not yet present in the real contract
  // falls back explicitly to the mock schema and is reported in CONTRACT_COVERAGE.
  const appDtoNames = [...DIRECT_APP_DTOS, ...DERIVED_APP_DTOS.map((item) => item.name)];
  const realMigratedNames = [...REAL_APP_DTOS, ...DERIVED_APP_DTOS.map((item) => item.name)];
  const realCoveredAppDtos = realMigratedNames.filter((name) => realAliases.has(name));
  const mockCoveredAppDtos = appDtoNames.filter(
    (name) => !realCoveredAppDtos.includes(name) && mockAliases.has(name),
  );
  const missingAppDtos = appDtoNames.filter(
    (name) => !realCoveredAppDtos.includes(name) && !mockAliases.has(name),
  );
  if (missingAppDtos.length > 0) {
    fail(
      `required app DTOs missing from both contracts: ${missingAppDtos.join(', ')}. ` +
        'Keep them in mocks/openapi.v1a.yaml until the real contract covers them.',
    );
  }

  const realExtraTypes = realPath
    ? [...realAliases.keys()].filter((name) => !appDtoNames.includes(name))
    : [];

  const realExt = realYamlText ? extractExtensions(realYamlText) : { capabilities: [], roleActions: {} };
  const roleActionsSource =
    Object.keys(realExt.roleActions).length > 0 ? realExt.roleActions : mockExt.roleActions;
  const capabilitiesSource =
    realExt.capabilities.length > 0 ? realExt.capabilities : mockExt.capabilities;

  let systemStatusPath = '/system/status';
  if (realPaths.includes('/api/v1/system/status')) {
    systemStatusPath = '/api/v1/system/status';
  } else if (realPaths.includes('/system/status')) {
    systemStatusPath = '/system/status';
  } else if (mockPaths.includes('/system/status')) {
    systemStatusPath = '/system/status';
  }

  const coverage = {
    real: realPath
      ? {
          source: realSourceLabel,
          contractVersion: realMeta.version,
          schemas: realSchemas,
          paths: realPaths,
          appTypes: realCoveredAppDtos,
        }
      : null,
    mock: {
      source: 'mocks/openapi.v1a.yaml',
      contractVersion: mockMeta.version,
      paths: mockPaths,
      appTypes: mockCoveredAppDtos,
      // FE-05..07 mock DTOs intentionally stay on mock-schema even if the real contract
      // now declares schemas with the same names, until the pages are migrated.
      pinnedDespiteRealSchema: mockCoveredAppDtos.filter((name) => realAliases.has(name)),
    },
    appTypes: {
      real: realCoveredAppDtos,
      mockOnly: mockCoveredAppDtos,
    },
  };

  const aggregatorHeader = [
    '/* eslint-disable */',
    '// AUTO-GENERATED by `npm run api:generate`. Do not edit manually.',
    realPath
      ? `// Real contract: ${realSourceLabel} (v${realMeta.version || '?'})`
      : '// Real contract: NOT AVAILABLE — all types below are temporary mock types (待联调)',
    '// Temporary mock contract: mocks/openapi.v1a.yaml',
    `// Real-covered app DTOs: ${realCoveredAppDtos.join(', ') || '(none)'}`,
    `// Mock-only app DTOs (待联调): ${mockCoveredAppDtos.join(', ') || '(none)'}`,
    '',
  ].join('\n');

  const exportLines = [];
  if (realPath) {
    const allRealExports = [...realCoveredAppDtos, ...realExtraTypes];
    exportLines.push(`export type {\n  ${allRealExports.join(',\n  ')},\n} from './real-schema';`);
    exportLines.push(`export type { paths as RealContractPaths } from './real-schema';`);
  }
  if (mockCoveredAppDtos.length > 0) {
    exportLines.push(`export type {\n  ${mockCoveredAppDtos.join(',\n  ')},\n} from './mock-schema';`);
  }
  exportLines.push(`export type { paths as MockContractPaths } from './mock-schema';`);

  const constants = [
    `/** GET system status path from the active contract. The client normalizes /api/v1 so it is never doubled. */`,
    `export const SYSTEM_STATUS_PATH = ${JSON.stringify(systemStatusPath)} as const;`,
    '',
    `export const CONTRACT_ROLE_ACTIONS = ${JSON.stringify(roleActionsSource, null, 2)} as const;`,
    '',
    `export const CONTRACT_CAPABILITIES = ${JSON.stringify(capabilitiesSource)} as const;`,
    '',
    `export const CONTRACT_COVERAGE = ${JSON.stringify(coverage, null, 2)} as const;`,
  ].join('\n');

  const realContent = realPath
    ? renderSchemaFile({
        sourceLabel: realSourceLabel,
        meta: realMeta,
        body: realBody,
        aliases: realAliases,
      })
    : `/* eslint-disable */
// AUTO-GENERATED by \`npm run api:generate\`. Do not edit manually.
// No real contract was available at generation time (explicit --contract not provided and
// ../contracts/openapi.yaml not found). Types are temporarily supplied by ./mock-schema.ts.
export {};
`;

  const mockContent = renderMockSchemaFile({ body: mockBody, aliases: mockAliases });
  const schemaContent = `${aggregatorHeader}\n${exportLines.join('\n\n')}\n\n${constants}\n`;

  const targetDir = args.outDir ? path.resolve(process.cwd(), args.outDir) : API_DIR;
  mkdirSync(targetDir, { recursive: true });
  writeFileSync(path.resolve(targetDir, 'real-schema.ts'), realContent, 'utf8');
  writeFileSync(path.resolve(targetDir, 'mock-schema.ts'), mockContent, 'utf8');
  writeFileSync(path.resolve(targetDir, 'schema.ts'), schemaContent, 'utf8');

  console.log(
    `[api:generate] wrote ${displayPath(targetDir)}/{real-schema,mock-schema,schema}.ts\n` +
      `  real contract: ${realPath ? realSourceLabel : 'none (mock-only fallback)'}\n` +
      `  real-covered app DTOs: ${realCoveredAppDtos.length} (${realCoveredAppDtos.join(', ')})\n` +
      `  mock-only app DTOs: ${mockCoveredAppDtos.length} (${mockCoveredAppDtos.join(', ')})\n` +
      `  system status path: ${systemStatusPath}${systemStatusPath.startsWith('/api/v1') ? ' (client normalizes single /api/v1 prefix)' : ''}`,
  );
}

main().catch((error) => {
  fail(error && error.stack ? error.stack : String(error));
});
