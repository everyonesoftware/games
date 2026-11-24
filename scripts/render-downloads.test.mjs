import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import test from 'node:test';
import {renderDownloads} from './render-downloads.mjs';

const repo = 'everyonesoftware/games';
const original = readFileSync(new URL('../README.md',import.meta.url),'utf8');
test('renders independently published versions without replacing surrounding README text', () => {
  const end = '<!-- games-downloads:end -->';
  const prior = {version:'0.1.2',tag:'v0.1.2',files:[{name:'Games-Android-TV-0.1.2.apk'},{name:'Games-Android-TV-0.1.2.apk.sha256'}]};
  const result = renderDownloads(original,{platforms:{tv:prior}},repo,'0.1.6');
  assert.match(result,/ghcr\.io\/everyonesoftware\/games:0\.1\.6/);
  assert.match(result,/releases\/download\/v0\.1\.2\/Games-Android-TV-0\.1\.2\.apk\.sha256/);
  assert.match(result,/\| Android \| — /);
  assert.equal(result.split(end)[1],original.split(end)[1]);
  assert.equal(renderDownloads(result,{platforms:{tv:prior}},repo,'0.1.6'),result);
});
test('refuses ambiguous markers and missing checksum instead of publishing broken links', () => {
  assert.throws(() => renderDownloads(original + original,{platforms:{}},repo),/markers/);
  assert.throws(() => renderDownloads(original,{platforms:{windows:{tag:'v0.1.1',files:[{name:'Games-Windows-0.1.1.exe'}]}}},repo),/Incomplete/);
});
