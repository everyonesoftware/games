import assert from 'node:assert/strict';
import test from 'node:test';
import {readFileSync} from 'node:fs';
const workflow = readFileSync(new URL('../.github/workflows/ci.yml',import.meta.url),'utf8');
test('each native artifact downloads into its own directory even when selected alone', () => {
  const release = workflow.slice(workflow.indexOf('\n  release:'));
  for (const platform of ['windows','phone','tv']) assert.match(release,new RegExp(`name: ${platform}\\n +path: \\$\\{\\{ runner\\.temp \\}\\}/release/native/${platform}\\n`));
});
test('an incomplete release cannot advance main with a README commit', () => {
  assert.match(workflow,/name: Refresh Current downloads\n +if: [^\n]*success\(\)[^\n]*blocked != 'true'/);
});
