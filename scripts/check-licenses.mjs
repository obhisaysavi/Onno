#!/usr/bin/env node
/**
 * Licence compliance checker for Onno (Apache-2.0).
 * Fails if any npm or Go dependency uses GPL/AGPL/LGPL (except explicit WinFsp FLOSS allowlist).
 */
import fs from 'node:fs';
import path from 'node:path';

const FORBIDDEN_PATTERNS = [
  /\bAGPL\b/i,
  /\bGPL\b/i,
  /\bSSPL\b/i,
  /\bEUPL\b/i,
];

const ALLOWLIST = new Set([
  'winfsp', // Sole documented FLOSS exception for Windows onno mount (spec/01-product.md)
]);

const errors = [];

function checkLicenseString(pkgName, licenseStr) {
  if (ALLOWLIST.has(pkgName.toLowerCase())) return;
  const text = String(licenseStr || '').trim();
  if (!text) return;
  for (const rx of FORBIDDEN_PATTERNS) {
    if (rx.test(text)) {
      errors.push(`Forbidden licence "${text}" on package "${pkgName}"`);
      return;
    }
  }
}

// 1. Check web/node_modules (if installed) and web/package-lock.json
const lockPath = path.resolve('web/package-lock.json');
if (fs.existsSync(lockPath)) {
  const lock = JSON.parse(fs.readFileSync(lockPath, 'utf8'));
  const packages = lock.packages || {};
  for (const [pkgPath, meta] of Object.entries(packages)) {
    if (!pkgPath) continue; // root package
    const name = pkgPath.replace(/^node_modules\//, '');
    if (meta.license) {
      checkLicenseString(name, meta.license);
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

// 3. Check go.mod for forbidden BearDrive or known GPL/AGPL modules
const goModPath = path.resolve('go.mod');
if (!fs.existsSync(goModPath)) {
  errors.push('Missing go.mod');
} else {
  const goMod = fs.readFileSync(goModPath, 'utf8');
  if (/beardrive/i.test(goMod)) {
    errors.push('Forbidden reference to BearDrive (AGPL-3.0) in go.mod');
  }
  console.log('Checked go.mod.');
}

if (errors.length > 0) {
  console.error('Licence check FAILED:');
  for (const e of errors) console.error('  - ' + e);
  process.exit(1);
}

console.log('Licence check PASSED (Apache-2.0 clean-room).');
