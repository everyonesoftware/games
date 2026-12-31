import assert from 'node:assert/strict';
import test from 'node:test';
import {mkdtempSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import {spawnSync} from 'node:child_process';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
const workflow = readFileSync(new URL('../.github/workflows/ci.yml',import.meta.url),'utf8');
const release = workflow.split('\n  release:\n')[1]?.split(/^  \w+:\n/m)[0];
test('each native artifact downloads into its own directory even when selected alone', () => {
  for (const platform of ['windows','phone','tv']) assert.match(release,new RegExp(`name: ${platform}\\n +path: \\$\\{\\{ runner\\.temp \\}\\}/release/native/${platform}\\n`));
});
test('README downloads use a single permanent link without a CI refresh', () => {
  const readme = readFileSync(new URL('../README.md',import.meta.url),'utf8');
  const downloads = readme.split('## Current downloads\n')[1]?.split(/^## /m)[0];
  assert.equal(downloads?.trim(), '[Latest release](https://github.com/everyonesoftware/games/releases/latest)');
  assert.doesNotMatch(workflow, /current-downloads\.sh|Refresh Current downloads/);
});
