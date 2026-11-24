import assert from 'node:assert/strict';
import {execFileSync, spawnSync} from 'node:child_process';
import {mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {dirname, join} from 'node:path';
import {fileURLToPath} from 'node:url';
import test from 'node:test';

const planner = fileURLToPath(new URL('./plan.mjs', import.meta.url));
const platforms = ['web', 'windows', 'phone', 'tv'];

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'games-plan-'));
  t.after(() => rmSync(dir, {recursive: true, force: true}));
  const repo = join(dir, 'repo');
  mkdirSync(repo);
  const gitAt = (cwd, ...args) => execFileSync('git', ['-C', cwd, ...args], {encoding: 'utf8'}).trim();
  const git = (...args) => gitAt(repo, ...args);
  git('init', '-q');
  git('config', 'user.name', 'Plan Test');
  git('config', 'user.email', 'test@example.invalid');
  git('config', 'commit.gpgsign', 'false');

  const write = (path, content = 'fixture\n') => {
    const file = join(repo, path);
    mkdirSync(dirname(file), {recursive: true});
    writeFileSync(file, content);
  };
  const commit = (...paths) => {
    for (const path of paths) write(path, `${git('rev-parse', '--short', 'HEAD')}\n`);
    git('add', '-A');
    git('commit', '-qm', 'test change');
    return git('rev-parse', 'HEAD');
  };
  write('README.md');
  write('apps/android/app/src/phone/res/old.xml');
  const initial = commit();
  const nativeInventory = (sources) => {
    const file = join(dir, 'current-assets.json');
    writeFileSync(file, JSON.stringify({schema: 1, platforms: Object.fromEntries(
      Object.entries(sources).map(([platform, source]) => [platform, {
        source, version: '0.1.1', tag: 'v0.1.1', files: [{name: `${platform}.zip`, sha256: 'a'.repeat(64), size: 1}],
      }]),
    )}));
    return file;
  };
  const baselines = (source = initial) => ({
    GAMES_NATIVE_INVENTORY: nativeInventory({windows: source, phone: source, tv: source}),
    GAMES_WEB_BASELINE: source,
  });
  const run = (vars = {}, cwd = repo) => {
    const output = join(dir, 'output');
    writeFileSync(output, 'existing=value\n');
    const env = {...process.env, GAMES_NATIVE_INVENTORY: '', GAMES_WEB_BASELINE: '', GAMES_FORCE: '', GITHUB_OUTPUT: output, ...vars};
    const result = spawnSync(process.execPath, [planner], {cwd, env, encoding: 'utf8'});
    assert.ifError(result.error);
    return {...result, output: readFileSync(output, 'utf8')};
  };
  return {repo, dir, git, gitAt, initial, write, commit, nativeInventory, baselines, run};
}

function assertPlan(result, source, count, selected) {
  assert.equal(result.status, 0, result.stderr);
  const expected = {existing: 'value', version: `0.1.${count}`, count: String(count), source,
    ...Object.fromEntries(platforms.map(platform => [platform, String(selected.includes(platform))]))};
  assert.ok(result.output.endsWith('\n'));
  const lines = result.output.trimEnd().split('\n');
  assert.equal(lines.length, Object.keys(expected).length);
  assert.deepEqual(Object.fromEntries(lines.map(line => line.split('='))), expected);
}

test('first build emits every platform and versions the committed source', t => {
  const f = fixture(t);
  const head = f.commit('docs/notes.md');
  f.write('apps/web/untracked.go');
  assertPlan(f.run(), head, 2, platforms);
});

for (const [path, selected] of [
  ['apps/web/static/app.js', ['web']],
  ['Dockerfile', ['web']],
  ['.dockerignore', ['web']],
  ['docker-compose.yml', ['web']],
  ['.env.example', ['web']],
  ['apps/windows/validation/Program.cs', ['windows']],
  ['apps/android/app/src/phone/res/phone.xml', ['phone']],
  ['apps/android/app/src/tv/res/tv.xml', ['tv']],
  ['apps/android/app/src/main/res/shared.xml', ['phone', 'tv']],
  ['apps/android/gradle.properties', ['phone', 'tv']],
  ['scripts/package-android.sh', ['phone', 'tv']],
  ['.github/workflows/ci.yml', []],
  ['.github/workflows/other.yml', platforms],
  ['docs/notes.md', []],
  ['mockups/study.html', []],
  ['AGENTS.md', []],
  ['README.md', []],
  ['scripts/plan.mjs', []],
  ['scripts/plan.test.mjs', []],
  ['scripts/workflow.test.mjs', []],
  ['scripts/registry.sh', []],
  ['scripts/native-release.mjs', []],
  ['scripts/native-release.test.mjs', []],
  ['scripts/current-downloads.sh', []],
  ['scripts/render-downloads.mjs', []],
  ['scripts/render-downloads.test.mjs', []],
  ['scripts/render-downloads.extra.mjs', platforms],
  ['apps/android/stage-release.sh', ['phone', 'tv']],
  ['apps/web/build-image.sh', ['web']],
  ['scripts/new-tool.sh', platforms],
  ['shared/contracts.json', platforms],
]) {
  test(`selects only affected platforms for ${path}`, t => {
    const f = fixture(t);
    const head = f.commit(path);
    assertPlan(f.run(f.baselines()), head, 2, selected);
  });
}

test('an unaffected commit does not mask unpublished changes since each baseline', t => {
  const f = fixture(t);
  const windows = f.commit('apps/windows/Games.App/Shell.xaml');
  const phone = f.commit('apps/android/app/src/phone/res/remote.xml');
  const head = f.commit('README.md');
  const inventory = f.nativeInventory({windows, phone: f.initial, tv: phone});
  f.write('apps/web/untracked.go');
  assertPlan(f.run({GAMES_WEB_BASELINE: f.initial, GAMES_NATIVE_INVENTORY: inventory}), head, 4, ['phone']);
});

test('a cross-flavor rename affects both the old and new paths', t => {
  const f = fixture(t);
  f.write('apps/android/app/src/tv/res/moved.xml', 'fixture\n');
  rmSync(join(f.repo, 'apps/android/app/src/phone/res/old.xml'));
  const head = f.commit();
  assertPlan(f.run(f.baselines()), head, 2, ['phone', 'tv']);
});

test('path classification survives a filename containing a newline', t => {
  const f = fixture(t);
  const head = f.commit('apps/android/app/src/tv/res/line\nbreak.xml');
  assertPlan(f.run(f.baselines()), head, 2, ['tv']);
});

test('version counts both parents of a merge', t => {
  const f = fixture(t);
  const original = f.git('branch', '--show-current');
  f.git('switch', '-q', '-c', 'parallel');
  f.commit('apps/windows/Games.App/Shell.xaml');
  f.git('switch', '-q', original);
  f.commit('README.md');
  f.git('merge', '-q', '--no-edit', 'parallel');
  assertPlan(f.run(f.baselines()), f.git('rev-parse', 'HEAD'), 4, ['windows']);
});

test('a platform with no baseline still builds when existing platforms are unchanged', t => {
  const f = fixture(t);
  const inventory = f.nativeInventory({windows: f.initial, phone: f.initial});
  const head = f.commit('docs/notes.md');
  assertPlan(f.run({GAMES_NATIVE_INVENTORY: inventory, GAMES_WEB_BASELINE: f.initial}), head, 2, ['tv']);
});

test('forcing one platform adds it without dropping detected changes', t => {
  const f = fixture(t);
  const head = f.commit('apps/web/server.go');
  assertPlan(f.run({...f.baselines(), GAMES_FORCE: 'tv'}), head, 2, ['web', 'tv']);
});

test('forcing all builds all platforms when the baselines equal HEAD', t => {
  const f = fixture(t);
  assertPlan(f.run({...f.baselines(), GAMES_FORCE: 'all'}), f.initial, 1, platforms);
});

function assertRejected(result, message) {
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, message);
  assert.equal(result.output, 'existing=value\n');
}

test('invalid force does not emit a plan', t => {
  const f = fixture(t);
  assertRejected(f.run({GAMES_FORCE: 'android'}), /GAMES_FORCE/);
});

test('invalid or unavailable web baselines do not emit a plan', t => {
  const f = fixture(t);
  for (const [baseline, message] of [['HEAD', /full commit SHA/], ['f'.repeat(40), /available ancestor/]]) {
    assertRejected(f.run({GAMES_WEB_BASELINE: baseline}), message);
  }
});

test('a divergent baseline fails even when forced', t => {
  const f = fixture(t);
  const original = f.git('branch', '--show-current');
  f.git('switch', '-q', '-c', 'parallel');
  const baseline = f.commit('apps/android/app/src/main/res/shared.xml');
  f.git('switch', '-q', original);
  f.commit('apps/web/server.go');
  assertRejected(f.run({GAMES_NATIVE_INVENTORY: f.nativeInventory({phone: baseline}), GAMES_FORCE: 'all'}), /phone baseline.*ancestor/);
});

test('a baseline ahead of the checkout fails closed', t => {
  const f = fixture(t);
  const baseline = f.commit('apps/web/server.go');
  f.git('switch', '--detach', '-q', f.initial);
  assertRejected(f.run({GAMES_WEB_BASELINE: baseline}), /web baseline.*ancestor/);
});

test('a missing native source is invalid, not a first build', t => {
  const f = fixture(t);
  assertRejected(f.run({GAMES_NATIVE_INVENTORY: f.nativeInventory({phone: undefined})}), /phone baseline/);
});

test('malformed inventory does not emit a plan', t => {
  const f = fixture(t);
  const inventory = join(f.dir, 'inventory.json');
  for (const content of ['{', '{"schema":1,"platforms":[]}', '{"schema":2,"platforms":{}}']) {
    writeFileSync(inventory, content);
    assertRejected(f.run({GAMES_NATIVE_INVENTORY: inventory}), /Games build plan:/);
  }
});

test('shallow checkouts cannot produce release versions', t => {
  const f = fixture(t);
  f.commit('README.md');
  const clone = join(f.dir, 'shallow');
  f.git('clone', '-q', '--no-local', '--depth=1', f.repo, clone);
  assertRejected(f.run({}, clone), /Full Git history required/);
});
