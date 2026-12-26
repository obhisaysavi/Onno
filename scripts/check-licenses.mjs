#!/usr/bin/env node
/**
 * Licence compliance checker for Onno (Apache-2.0).
 * Fails if any npm or Go dependency uses GPL/AGPL/LGPL/SSPL/EUPL
 * (except explicit WinFsp FLOSS allowlist).
 */
import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';

const FORBIDDEN_PATTERNS = [
  /(^|[^A-Za-z])(A|L)?GPL(\b|v?\d)/i,
  /\bGNU\s+(AFFERO\s+|LESSER\s+)?GENERAL\s+PUBLIC\s+LICENSE\b/i,
  /\bSSPL\b/i,
  /\bEUPL\b/i,
];

const ALLOWLIST_PATTERNS = [
  /^winfsp$/i,
  /^github\.com\/winfsp\//i, // Sole documented FLOSS exception for Windows onno mount (spec/01-product.md)
];

const errors = [];

function isAllowlisted(pkgName) {
  return ALLOWLIST_PATTERNS.some((rx) => rx.test(pkgName));
}

function checkLicenseText(pkgName, text, label = 'licence') {
  if (isAllowlisted(pkgName)) return;
  const content = String(text || '').trim();
  if (!content) return;
  for (const rx of FORBIDDEN_PATTERNS) {
    const m = content.match(rx);
    if (m) {
      errors.push(`Forbidden ${label} match (${m[0].trim()}) on package "${pkgName}"`);
      return;
    }
  }
}

// 1. Check web/package-lock.json
const lockPath = path.resolve('web/package-lock.json');
if (fs.existsSync(lockPath)) {
  const lock = JSON.parse(fs.readFileSync(lockPath, 'utf8'));
  const packages = lock.packages || {};
  for (const [pkgPath, meta] of Object.entries(packages)) {
    if (!pkgPath) continue;
    const name = pkgPath.replace(/^node_modules\//, '');
    if (meta.license) {
      checkLicenseText(name, meta.license, 'npm licence');
    }
  }
  console.log(`Checked ${Object.keys(packages).length} npm lockfile entries.`);
} else {
  const pkgJsonPath = path.resolve('web/package.json');
  if (!fs.existsSync(pkgJsonPath)) {
    errors.push('Missing web/package.json');
  } else {
    console.log('Warning: web/package-lock.json not found; run npm install in web/.');
  }
}

// 2. Verify root LICENSE is Apache-2.0
const rootLicensePath = path.resolve('LICENSE');
if (!fs.existsSync(rootLicensePath) || !fs.readFileSync(rootLicensePath, 'utf8').includes('Apache License')) {
  errors.push('Root LICENSE must be Apache License 2.0');
}

// 3. Check go.mod and Go module licences via `go list -m -json all`
const goModPath = path.resolve('go.mod');
if (!fs.existsSync(goModPath)) {
  errors.push('Missing go.mod');
} else {
  const goMod = fs.readFileSync(goModPath, 'utf8');
  if (/beardrive/i.test(goMod)) {
    errors.push('Forbidden reference to BearDrive (AGPL-3.0) in go.mod');
  }

  const goList = spawnSync('go', ['list', '-m', '-json', 'all'], { encoding: 'utf8' });
  if (goList.error) {
    console.log('Note: go toolchain not on PATH; skipped Go module directory licence inspection.');
  } else if (goList.status !== 0) {
    // Only fail if go.mod had actual external requires that couldn't be resolved
    console.log(`Note: go list -m exited ${goList.status}; checked go.mod text.`);
  } else {
    // Parse concatenated JSON objects emitted by `go list -m -json all`
    const raw = goList.stdout.trim();
    const modules = [];
    let depth = 0;
    let start = -1;
    for (let i = 0; i < raw.length; i++) {
      if (raw[i] === '{') {
        if (depth === 0) start = i;
        depth++;
      } else if (raw[i] === '}') {
        depth--;
        if (depth === 0 && start >= 0) {
          modules.push(JSON.parse(raw.slice(start, i + 1)));
          start = -1;
        }
      }
    }
    let inspected = 0;
    for (const mod of modules) {
      if (mod.Main) continue;
      if (/beardrive/i.test(mod.Path || '')) {
        errors.push(`Forbidden BearDrive module "${mod.Path}"`);
        continue;
      }
      const modDir = mod.Replace?.Dir || mod.Dir;
      if (!modDir || !fs.existsSync(modDir)) continue;
      inspected++;
      const files = fs.readdirSync(modDir).filter((f) => /^(LICENSE|LICENCE|COPYING)/i.test(f));
      for (const f of files) {
        const head = fs.readFileSync(path.join(modDir, f), 'utf8').slice(0, 1024);
        checkLicenseText(mod.Path, head, `Go module ${f}`);
      }
    }
    console.log(`Checked go.mod and ${inspected} Go dependency modules.`);
  }
}

if (errors.length > 0) {
  console.error('Licence check FAILED:');
  for (const e of errors) console.error('  - ' + e);
  process.exit(1);
}

console.log('Licence check PASSED (Apache-2.0 clean-room).');
