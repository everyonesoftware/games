#!/usr/bin/env node
import {execFileSync} from 'node:child_process';
import {appendFileSync, readFileSync} from 'node:fs';

const native = ['windows', 'phone', 'tv'];
const platforms = ['web', ...native];
const android = ['phone', 'tv'];
const webInputs = new Set(['Dockerfile', '.dockerignore', 'docker-compose.yml', '.env.example']);
const controlFiles = new Set([
  'AGENTS.md', 'README.md', '.gitignore', 'scripts/plan.mjs', 'scripts/plan.test.mjs', 'scripts/registry.sh',
  'scripts/native-release.mjs', 'scripts/native-release.test.mjs', 'scripts/current-downloads.sh',
  'scripts/render-downloads.mjs', 'scripts/render-downloads.test.mjs', 'scripts/workflow.test.mjs',
  '.github/workflows/ci.yml',
]);
const git = (...args) => execFileSync('git', ['--no-replace-objects', ...args], {encoding: 'utf8'});

function affected(path) {
  if (controlFiles.has(path) || /^(?:docs|mockups)\//.test(path)) return [];
  if (webInputs.has(path) || path.startsWith('apps/web/')) return ['web'];
  if (path.startsWith('apps/windows/')) return ['windows'];
  if (path.startsWith('apps/android/app/src/phone/')) return ['phone'];
  if (path.startsWith('apps/android/app/src/tv/')) return ['tv'];
  if (path.startsWith('apps/android/') || path === 'scripts/package-android.sh') return android;
  return platforms;
}

function readBaselines(env) {
  const baselines = new Map();
  if (env.GAMES_WEB_BASELINE) baselines.set('web', env.GAMES_WEB_BASELINE);
  if (env.GAMES_NATIVE_INVENTORY) {
    // This local file must already have been verified by the caller. Only the
    // schema and fields that feed this decision are interpreted here.
    const inventory = JSON.parse(readFileSync(env.GAMES_NATIVE_INVENTORY, 'utf8'));
    if (inventory?.schema !== 1 || !inventory.platforms ||
        typeof inventory.platforms !== 'object' || Array.isArray(inventory.platforms)) {
      throw new Error('Invalid native inventory');
    }
    for (const [platform, entry] of Object.entries(inventory.platforms)) {
      if (!native.includes(platform)) throw new Error(`Invalid native inventory platform: ${platform}`);
      baselines.set(platform, entry?.source);
    }
  }
  return baselines;
}

function changedPlatforms(baseline, source, platform) {
  if (typeof baseline !== 'string' || !/^[a-f0-9]{40}$/.test(baseline)) {
    throw new Error(`Invalid ${platform} baseline: expected a full commit SHA`);
  }
  try {
    git('merge-base', '--is-ancestor', baseline, source);
    // merge-base can peel tags; only accept the commit ID itself.
    if (git('rev-parse', '--verify', `${baseline}^{commit}`).trim() !== baseline) throw new Error('Not a commit');
  } catch {
    throw new Error(`${platform} baseline is not an available ancestor commit of HEAD`);
  }
  // Treat renames as removal + addition so both categories are considered.
  const paths = git('diff', '--name-only', '-z', '--no-renames', '--no-relative', baseline, source, '--');
  return new Set(paths.split('\0').filter(Boolean).flatMap(affected));
}

function main() {
  const env = process.env;
  if (!env.GITHUB_OUTPUT) throw new Error('GITHUB_OUTPUT is required');
  const force = env.GAMES_FORCE || '';
  if (!['', 'all', ...platforms].includes(force)) throw new Error('Invalid GAMES_FORCE');
  if (git('rev-parse', '--is-shallow-repository').trim() !== 'false') throw new Error('Full Git history required');
  const source = git('rev-parse', '--verify', 'HEAD^{commit}').trim();
  const count = git('rev-list', '--count', source).trim();
  const outputs = {version: `0.1.${count}`, count, source};
  const baselines = readBaselines(env);
  const changed = new Map();
  for (const platform of platforms) {
    if (!baselines.has(platform)) {
      outputs[platform] = true;
      continue;
    }
    const baseline = baselines.get(platform);
    if (!changed.has(baseline)) changed.set(baseline, changedPlatforms(baseline, source, platform));
    outputs[platform] = force === 'all' || force === platform || changed.get(baseline).has(platform);
  }
  appendFileSync(env.GITHUB_OUTPUT, Object.entries(outputs).map(([key, value]) => `${key}=${value}\n`).join(''));
}

try {
  main();
} catch (error) {
  console.error(`Games build plan: ${error.message}`);
  process.exitCode = 1;
}
