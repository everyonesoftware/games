import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const cli = fileURLToPath(new URL('./native-release.mjs', import.meta.url));
const hash = (bytes, alg = 'sha256') => createHash(alg).update(bytes).digest('hex');
const repository = 'fixture/games';
const git = (cwd, ...args) => {
  const r = spawnSync('git', args, { cwd, encoding: 'utf8' });
  assert.equal(r.status, 0, r.stderr);
  return r.stdout.trim();
};

// Stand-in for the authenticated CLI: all reads and writes are local, with
// persisted release state so retries go through the actual command line again.
const fakeGh = `#!${process.execPath}
const fs = require('node:fs');
const f = process.env.FIXTURE;
const s = JSON.parse(fs.readFileSync(f));
const [command, endpoint, ...args] = process.argv.slice(2);
const prefix = 'repos/fixture/games/';
const path = (endpoint.startsWith('https://') ? new URL(endpoint).pathname.slice(1) : endpoint).replace(prefix, '').replace(/\\?.*/, '');
const method = args[args.indexOf('--method')+1];
const releases = Object.values(s.releases);
const stable = releases.filter(r => !r.draft && !r.prerelease);
function send(value, status = 200) {
  if (status >= 400) {
    console.error('gh: Request failed (HTTP '+ status +')');
    process.exit(1);
  }
  process.stdout.write(Buffer.isBuffer(value) ? value : JSON.stringify(value));
  process.exit(0);
}
function persist() { fs.writeFileSync(f, JSON.stringify(s)); }
function body() { return JSON.parse(fs.readFileSync(0)); }
if (command !== 'api') throw Error('Unexpected command '+command);
const id = /^releases\\/(\\d+)(?:\\/(assets))?$/.exec(path);
const release = id && releases.find(r => r.id === Number(id[1]));
const assetId = /^releases\\/assets\\/(\\d+)$/.exec(path);
const tag = path.split('/').at(-1);
if (s.failLatest && path === 'releases/latest') send({}, s.failLatest);
if (method === 'POST' || method === 'PATCH') {
  if (path === 'git/refs') {
    const { ref, sha } = body();
    if (s.tags[ref.split('/').at(-1)]) send({}, 422);
    s.tags[ref.split('/').at(-1)] = sha;
    s.writes.push('tag'); persist(); send({});
  }
  if (path === 'releases') {
    const b = body();
    if (s.releases[b.tag_name]) send({}, 422);
    if (b.draft !== true || b.prerelease !== false || b.make_latest !== 'false' || s.tags[b.tag_name] !== b.target_commitish) throw Error('Unsafe draft creation');
    const r = s.releases[b.tag_name] = { ...b, id: s.next++, assets: [] };
    s.writes.push('draft'); persist(); send(r);
  }
  if (release && id[2] && endpoint.startsWith('https://uploads.github.com/')) {
    const name = new URL(endpoint).searchParams.get('name');
    if (!release.draft || release.assets.some(a => a.name === name)) send({}, 422);
    if (s.failUpload === name) send({}, 502);
    const bytes = fs.readFileSync(args[args.indexOf('--input')+1]);
    const actual = s.corruptUpload === name ? Buffer.alloc(bytes.length, 92) : bytes;
    const asset = { name, id:s.next++, size:actual.length, state:'uploaded', digest:'sha256:'+require('node:crypto').createHash('sha256').update(actual).digest('hex') };
    s.data[asset.id] = actual.toString('base64');
    release.assets.push(asset); s.writes.push('upload:'+name); persist(); send(asset);
  }
  if (release && !id[2] && method === 'PATCH') {
    const b = body();
    if (b.draft !== false || b.prerelease !== false || b.make_latest !== 'true' || !release.draft) throw Error('Unsafe promotion');
    Object.assign(release, b); s.latest = release.tag_name;
    s.writes.push('promote'); persist(); send(release);
  }
}
if (path === 'releases/latest') send(s.releases[s.latest] || {}, s.latest ? 200 : 404);
if (path === 'releases') {
  const listed = s.hideDrafts ? releases.filter(r => !r.draft) : releases;
  send(args.includes('--slurp') ? [listed] : listed);
}
if (path === 'graphql') {
  const { variables } = body();
  const r = s.releases[variables.tag];
  send({ data: { repository: { release: r ? { databaseId: r.id, isDraft: r.draft } : null } } });
}
if (path.startsWith('releases/tags/')) {
  const r = stable.find(r => r.tag_name === tag); send(r || {}, r ? 200 : 404);
}
if (release) send(id[2] ? [release.assets] : release);
if (assetId && s.data[assetId[1]]) send(Buffer.from(s.data[assetId[1]], 'base64'));
if (path === 'git/ref/tags/'+tag && s.tags[tag]) send({ref:'refs/tags/'+tag, object:{type:'commit',sha:s.tags[tag]}});
send({}, 404);
`;

function setup(t) {
  const cwd = mkdtempSync(join(tmpdir(), 'games-release-test-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  git(cwd, 'init', '-q');
  git(cwd, 'config', 'user.name', 'Fixture');
  git(cwd, 'config', 'user.email', 'fixture@example.invalid');
  const fixture = join(cwd, 'fixture.json');
  const stage = join(cwd, 'stage');
  const output = join(cwd, 'output.json');
  writeFileSync(join(cwd, 'gh'), fakeGh, { mode: 0o755 });
  const save = s => writeFileSync(fixture, JSON.stringify(s));
  const load = () => JSON.parse(readFileSync(fixture));
  save({ next: 1, tags: {}, releases: {}, writes: [], data: {} });
  const run = (...args) => spawnSync(process.execPath, [cli, ...args], {
    cwd, encoding: 'utf8', env: { ...process.env, FIXTURE: fixture, GH_REPO: repository, GH_TOKEN: 'fixture-only', PATH: `${cwd}:${process.env.PATH}` },
  });
  const commit = () => {
    git(cwd, 'commit', '--allow-empty', '-qm', 'fixture');
    return git(cwd, 'rev-parse', 'HEAD');
  };
  return { stage, output, save, load, run, commit, cwd };
}

function put(staging, version, source, platforms = ['windows', 'phone', 'tv']) {
  for (const platform of platforms) {
    const dir = join(staging, platform);
    rmSync(dir, { recursive: true, force: true });
    mkdirSync(dir, { recursive: true });
    const file = { windows: `Games-Windows-${version}.exe`, phone: `Games-Android-${version}.apk`, tv: `Games-Android-TV-${version}.apk` }[platform];
    const binary = `${platform} ${version}`;
    const items = { [file]: binary, [`${file}.sha256`]: `${hash(binary)}  ${file}\n` };
    if (platform === 'windows') {
      const pkg = `Games-${version}-win-x64-full.nupkg`;
      items[pkg] = `fixture package ${version}`;
      items['releases.win-x64.json'] = JSON.stringify({ Assets: [{ PackageId: 'Games', Version: version, Type: 'Full', FileName: pkg, SHA1: hash(items[pkg], 'sha1'), SHA256: hash(items[pkg]), Size: Buffer.byteLength(items[pkg]) }] });
    }
    const files = Object.entries(items).map(([name, bytes]) => {
      writeFileSync(join(dir, name), bytes);
      return { name, size: Buffer.byteLength(bytes), sha256: hash(bytes) };
    });
    writeFileSync(join(dir, `${platform}.json`), JSON.stringify({ platform, version, source, files }));
  }
}
const ok = r => assert.equal(r.status, 0, r.stderr);
const failed = (r, message) => { assert.equal(r.status, 1, r.stderr); assert.match(r.stderr, message); };

async function initial(f) {
  const source = f.commit();
  put(f.stage, '0.1.1', source);
  ok(f.run('publish', '0.1.1', source, f.stage, 'windows,phone,tv'));
  return source;
}

test('inventory distinguishes a confirmed empty repo from a broken Latest lookup', t => {
  const f = setup(t);
  ok(f.run('inventory', f.output));
  assert.deepEqual(JSON.parse(readFileSync(f.output)), { schema:1, platforms:{} });
  const s = f.load();
  s.failLatest = 403; f.save(s);
  failed(f.run('inventory', f.output), /403/);
});

test('publishes one full initial release and retains untouched platforms at original tags', async t => {
  const f = setup(t);
  const first = await initial(f);
  const second = f.commit();
  put(f.stage, '0.1.2', second, ['phone']);
  ok(f.run('publish', '0.1.2', second, f.stage, 'phone'));
  ok(f.run('inventory', f.output));
  const { platforms } = JSON.parse(readFileSync(f.output));
  assert.deepEqual(Object.fromEntries(Object.entries(platforms).map(([key, value]) => [key, [value.version, value.source, value.tag]])), {
    windows: ['0.1.1', first, 'v0.1.1'], phone: ['0.1.2', second, 'v0.1.2'], tv: ['0.1.1', first, 'v0.1.1'],
  });
  const state = f.load();
  assert.deepEqual(state.releases['v0.1.2'].assets.map(x => x.name).sort(), ['Games-Android-0.1.2.apk', 'Games-Android-0.1.2.apk.sha256', 'current-assets.json']);
  assert.match(state.releases['v0.1.2'].body, /Current downloads[\s\S]+v0\.1\.1\/Games-Windows-0\.1\.1\.exe/);
  const before = state.writes;
  ok(f.run('publish', '0.1.2', second, f.stage, 'phone'));
  assert.deepEqual(f.load().writes, before);
  git(f.cwd, 'checkout', '--detach', first);
  put(f.stage, '0.1.1', first);
  failed(f.run('publish', '0.1.1', first, f.stage, 'windows,phone,tv'), /stale/i);
});

test('rejects incomplete first release and wrong commit-count version before writes', t => {
  const f = setup(t);
  const source = f.commit();
  put(f.stage, '0.1.1', source, ['phone']);
  failed(f.run('publish', '0.1.1', source, f.stage, 'phone'), /first.*all/i);
  failed(f.run('publish', '0.1.2', source, f.stage, 'phone'), /commit count/i);
  assert.deepEqual(f.load().writes, []);
});

test('recovers a partially uploaded draft without overwriting existing assets', t => {
  const f = setup(t);
  const source = f.commit();
  put(f.stage, '0.1.1', source);
  const state = f.load(); state.failUpload = 'current-assets.json'; f.save(state);
  failed(f.run('publish', '0.1.1', source, f.stage, 'windows,phone,tv'), /502/);
  assert.equal(f.load().releases['v0.1.1'].draft, true);
  const after = f.load(); delete after.failUpload; after.hideDrafts = true; f.save(after);
  ok(f.run('publish', '0.1.1', source, f.stage, 'windows,phone,tv'));
  assert.deepEqual(f.load().writes.slice(after.writes.length), ['upload:current-assets.json', 'promote']);
});

test('a failed asset readback never promotes the draft', t => {
  const f = setup(t);
  const source = f.commit();
  put(f.stage, '0.1.1', source);
  const state = f.load(); state.corruptUpload = 'Games-Android-TV-0.1.1.apk'; f.save(state);
  failed(f.run('publish', '0.1.1', source, f.stage, 'windows,phone,tv'), /digest|hash/i);
  assert.equal(f.load().releases['v0.1.1'].draft, true);
  assert.equal(f.load().latest, undefined);
});

test('inventory rejects tampering with original retained bytes and uses fallback reads without digests', async t => {
  const f = setup(t);
  await initial(f);
  const second = f.commit();
  put(f.stage, '0.1.2', second, ['tv']);
  ok(f.run('publish', '0.1.2', second, f.stage, 'tv'));
  const state = f.load();
  const asset = state.releases['v0.1.1'].assets.find(a => a.name.endsWith('.apk'));
  delete asset.digest; f.save(state);
  ok(f.run('inventory', f.output));
  state.data[asset.id] = Buffer.alloc(asset.size, 31).toString('base64'); f.save(state);
  failed(f.run('inventory', f.output), /digest|SHA-256/i);
});

test('an empty selection is a no-op even with no staging directory', t => {
  const f = setup(t);
  ok(f.run('publish', '0.1.1', f.commit(), f.stage, ''));
  assert.deepEqual(f.load().writes, []);
});

test('a matching tag name cannot hide a different source before publishing', t => {
  const f = setup(t);
  const source = f.commit();
  put(f.stage, '0.1.1', source);
  const s = f.load(); s.tags['v0.1.1'] = 'a'.repeat(40); f.save(s);
  failed(f.run('publish', '0.1.1', source, f.stage, 'windows,phone,tv'), /Tag source conflict/);
  assert.deepEqual(f.load().writes, []);
});

test('missing Latest never emits a clean baseline over existing stable releases', async t => {
  const f = setup(t);
  await initial(f);
  const s = f.load(); delete s.latest; f.save(s);
  failed(f.run('inventory', f.output), /stable release exists/);
  assert.throws(() => readFileSync(f.output), { code: 'ENOENT' });
});

test('a drafted filename conflict blocks repair without new writes', t => {
  const f = setup(t);
  const source = f.commit();
  put(f.stage, '0.1.1', source);
  const s = f.load(); s.failUpload = 'current-assets.json'; f.save(s);
  failed(f.run('publish', '0.1.1', source, f.stage, 'windows,phone,tv'), /502/);
  const broken = f.load(); delete broken.failUpload;
  broken.releases['v0.1.1'].assets[0].digest = 'sha256:' + '0'.repeat(64);
  f.save(broken);
  failed(f.run('publish', '0.1.1', source, f.stage, 'windows,phone,tv'), /digest mismatch/);
  assert.deepEqual(f.load().writes, broken.writes);
});

test('invalid checksum and feed metadata fail before a remote write even when staged hashes agree', t => {
  const f = setup(t);
  const source = f.commit();
  const selection = ['windows', 'phone', 'tv'];
  for (const [platform, name, alter, error] of [
    ['phone', 'Games-Android-0.1.1.apk.sha256', text => text.replace('Games-Android', 'different'), /checksum sidecar/],
    ['windows', 'releases.win-x64.json', text => text.replace('"PackageId":"Games"', '"PackageId":"Different"'), /feed identity/],
  ]) {
    put(f.stage, '0.1.1', source);
    const folder = join(f.stage, platform);
    const path = join(folder, name);
    const bytes = Buffer.from(alter(readFileSync(path, 'utf8')));
    writeFileSync(path, bytes);
    const manifestPath = join(folder, `${platform}.json`);
    const manifest = JSON.parse(readFileSync(manifestPath));
    Object.assign(manifest.files.find(x => x.name === name), { size: bytes.length, sha256: hash(bytes) });
    writeFileSync(manifestPath, JSON.stringify(manifest));
    failed(f.run('publish', '0.1.1', source, f.stage, selection.join(',')), error);
    assert.deepEqual(f.load().writes, []);
  }
});

test('a duplicated index key cannot be trusted even with a matching GitHub digest', async t => {
  const f = setup(t);
  await initial(f);
  const s = f.load();
  const index = s.releases[s.latest].assets.find(a => a.name === 'current-assets.json');
  const raw = Buffer.from(s.data[index.id], 'base64').toString('utf8');
  const duplicated = raw.replace('"schema":1', '"schema":2,"sche\\u006da":1');
  index.size = Buffer.byteLength(duplicated);
  index.digest = 'sha256:' + hash(duplicated);
  s.data[index.id] = Buffer.from(duplicated).toString('base64');
  f.save(s);
  failed(f.run('inventory', f.output), /Duplicate JSON key/);
});
