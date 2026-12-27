#!/usr/bin/env node
/**
 * Real OpenAPI 3.1 structural validator + live Go server route-parity check.
 * Parses openapi.yaml with js-yaml, validates OpenAPI 3.1 structure & all $ref pointers,
 * and cross-checks every /api/v1/* route registered in internal/httpapi/server.go.
 */
import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);
const yaml = require(path.resolve('web/node_modules/js-yaml'));

const VALID_METHODS = new Set(['get', 'post', 'put', 'patch', 'delete', 'head', 'options', 'trace']);

const specPath = path.resolve('openapi.yaml');
const serverPath = path.resolve('internal/httpapi/server.go');

const raw = fs.readFileSync(specPath, 'utf8');
let doc;
try {
  doc = yaml.load(raw);
} catch (err) {
  console.error(`OpenAPI YAML parse error: ${err.message}`);
  process.exit(1);
}

const errors = [];

if (!doc || typeof doc !== 'object') {
  errors.push('Root document must be a YAML mapping');
} else {
  if (typeof doc.openapi !== 'string' || !/^3\.1\.\d+$/.test(doc.openapi)) {
    errors.push(`Invalid openapi version: ${JSON.stringify(doc.openapi)} (expected 3.1.x)`);
  }
  if (!doc.info || typeof doc.info !== 'object') {
    errors.push('Missing required "info" object');
  } else {
    if (!doc.info.title) errors.push('Missing info.title');
    if (!doc.info.version) errors.push('Missing info.version');
    if (doc.info.license?.name !== 'Apache-2.0') {
      errors.push(`info.license.name must be Apache-2.0, got ${JSON.stringify(doc.info.license?.name)}`);
    }
  }
  if (!Array.isArray(doc.servers) || doc.servers.length === 0) {
    errors.push('Missing non-empty "servers" array');
  }
  if (!doc.paths || typeof doc.paths !== 'object' || Object.keys(doc.paths).length === 0) {
    errors.push('Missing non-empty "paths" object');
  }
}

// Validate every path, method, operationId uniqueness, and responses object.
const opIds = new Set();
const documentedRoutes = new Set();

if (doc?.paths && typeof doc.paths === 'object') {
  for (const [p, pathItem] of Object.entries(doc.paths)) {
    if (!p.startsWith('/')) {
      errors.push(`Path "${p}" must start with "/"`);
    }
    if (!pathItem || typeof pathItem !== 'object') {
      errors.push(`Path "${p}" must map to an object`);
      continue;
    }
    for (const [key, op] of Object.entries(pathItem)) {
      if (key === 'parameters' || key === 'summary' || key === 'description' || key === 'servers' || key === '$ref') {
        continue;
      }
      if (!VALID_METHODS.has(key)) {
        errors.push(`Invalid HTTP method "${key}" under path "${p}"`);
        continue;
      }
      documentedRoutes.add(`${key.toUpperCase()} ${p}`);
      if (!op || typeof op !== 'object') {
        errors.push(`Operation ${key.toUpperCase()} ${p} must be an object`);
        continue;
      }
      if (op.operationId) {
        if (opIds.has(op.operationId)) {
          errors.push(`Duplicate operationId "${op.operationId}" at ${key.toUpperCase()} ${p}`);
        }
        opIds.add(op.operationId);
      }
      if (!op.responses || typeof op.responses !== 'object' || Object.keys(op.responses).length === 0) {
        errors.push(`Operation ${key.toUpperCase()} ${p} missing non-empty "responses"`);
      } else {
        for (const status of Object.keys(op.responses)) {
          if (status !== 'default' && !/^[1-5](\d\d|XX)$/.test(String(status))) {
            errors.push(`Invalid response status "${status}" at ${key.toUpperCase()} ${p}`);
          }
        }
      }
    }
  }
}

// Resolve every internal JSON pointer $ref in the document.
function resolvePointer(root, pointer) {
  if (!pointer.startsWith('#/')) return { ok: false, reason: 'only internal #/ refs supported' };
  const parts = pointer
    .slice(2)
    .split('/')
    .map((s) => s.replace(/~1/g, '/').replace(/~0/g, '~'));
  let cur = root;
  for (const part of parts) {
    if (cur && typeof cur === 'object' && Object.prototype.hasOwnProperty.call(cur, part)) {
      cur = cur[part];
    } else {
      return { ok: false, reason: `segment "${part}" not found` };
    }
  }
  return { ok: true };
}

let refCount = 0;
function walkRefs(node, loc) {
  if (!node || typeof node !== 'object') return;
  if (Array.isArray(node)) {
    node.forEach((item, idx) => walkRefs(item, `${loc}[${idx}]`));
    return;
  }
  for (const [k, v] of Object.entries(node)) {
    if (k === '$ref' && typeof v === 'string') {
      refCount++;
      const res = resolvePointer(doc, v);
      if (!res.ok) {
        errors.push(`Broken $ref "${v}" at ${loc}: ${res.reason}`);
      }
    } else {
      walkRefs(v, `${loc}.${k}`);
    }
  }
}
walkRefs(doc, '$');

// Cross-check every /api/v1/* route registered in internal/httpapi/server.go against openapi.yaml.
const serverSrc = fs.readFileSync(serverPath, 'utf8');
const routeRe = /mux\.HandleFunc\("(GET|POST|PUT|PATCH|DELETE)\s+\/api\/v1(\/[^"]+)"/g;
const serverRoutes = [];
let m;
while ((m = routeRe.exec(serverSrc)) !== null) {
  serverRoutes.push(`${m[1]} ${m[2]}`);
}
if (serverRoutes.length === 0) {
  errors.push('Failed to extract any /api/v1/* routes from internal/httpapi/server.go');
}
for (const route of serverRoutes) {
  if (!documentedRoutes.has(route)) {
    errors.push(`Server route "${route}" is missing from openapi.yaml`);
  }
}

if (errors.length > 0) {
  console.error(`OpenAPI 3.1 validation FAILED (${errors.length} error(s)):`);
  for (const e of errors) console.error(`  - ${e}`);
  process.exit(1);
}

console.log(
  `OpenAPI 3.1 validation PASSED: ${documentedRoutes.size} documented ops, ${serverRoutes.length}/${serverRoutes.length} server /api/v1 routes matched, ${refCount} $refs resolved.`,
);
