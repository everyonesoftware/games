import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { createReadStream, constants } from 'node:fs';
import { copyFile, lstat, mkdir, mkdtemp, open, readFile, rename, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { basename, dirname, join, resolve } from 'node:path';
import { isDeepStrictEqual } from 'node:util';

const platforms = ['windows', 'phone', 'tv'];
const indexName = 'current-assets.json';
const shaPattern = /^[0-9a-f]{40}$/;
const hashPattern = /^[0-9a-f]{64}$/;
const namePattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,199}$/;
const metadataLimit = 1024 * 1024;
const assetLimit = 2 * 1024 ** 3 - 1;
const gitEnv = { ...process.env, GIT_NO_REPLACE_OBJECTS: '1' };

function requireValue(ok, message) {
  if (!ok) throw new Error(message);
}

const record = value => value !== null && typeof value === 'object' && !Array.isArray(value);
const matches = (pattern, value) => typeof value === 'string' && pattern.test(value);
const positive = n => Number.isSafeInteger(n) && n > 0;
const versionNumber = version => {
  requireValue(matches(/^0\.1\.[1-9][0-9]{0,9}$/, version), 'Invalid Games native version');
  const number = Number(version.slice(4));
  requireValue(number <= 2_100_000_000, 'Invalid Games native version count');
  return number;
};

// Explicitly reject duplicate decision-bearing keys rather than letting JSON.parse
// silently replace an earlier field (including escaped spellings of the same key).
function parseJson(data, label) {
  let text, parsed;
  try {
    text = new TextDecoder('utf-8', { fatal: true }).decode(data);
    parsed = JSON.parse(text);
  } catch {
    throw new Error(`Invalid JSON: ${label}`);
  }
  if (typeof parsed !== 'object' || parsed === null) return parsed;
  const stack = [];
  for (const token of text.matchAll(/"(?:\\[\s\S]|[^"\\])*"[ \t\r\n]*:?|[{}\[\]]/g)) {
    const value = token[0];
    if (value === '{') stack.push(new Set());
    else if (value === '[') stack.push(null);
    else if (value === '}' || value === ']') stack.pop();
    else if (value.endsWith(':')) {
      const key = JSON.parse(value.slice(0, -1));
      const keys = stack.at(-1);
      requireValue(!keys.has(key), `Duplicate JSON key: ${label}`);
      keys.add(key);
    }
  }
  return parsed;
}

function git(...args) {
  const result = spawnSync('git', args, { encoding: 'utf8', env: gitEnv, timeout: 60_000 });
  requireValue(result.status === 0, `Git ${args[0]} failed; use a full checkout containing the referenced release commits`);
  return result.stdout.trim();
}

function validateSource(version, source) {
  const n = versionNumber(version);
  requireValue(matches(shaPattern, source) && git('cat-file', '-t', source) === 'commit', 'Invalid native release source commit');
  requireValue(git('rev-parse', '--is-shallow-repository') === 'false', 'Native release verification requires full Git history');
  requireValue(git('rev-list', '--count', source) === String(n), `Version ${version} does not match Git commit count`);
}

function requireAncestor(older, newer) {
  if (older === newer) return;
  const r = spawnSync('git', ['merge-base', '--is-ancestor', older, newer], { env: gitEnv, timeout: 60_000 });
  requireValue(r.status === 0, 'Stale or divergent native release source');
}

class GitHubError extends Error {
  constructor(endpoint, result) {
    const match = /^gh: [^\r\n]*\(HTTP (\d{3})\)\s*$/m.exec(String(result.stderr ?? ''));
    const status = match ? Number(match[1]) : undefined;
    super(`GitHub request failed: ${endpoint}${status ? ` (HTTP ${status})` : ''}`);
    this.status = status;
  }
}

function gitHub(repo) {
  requireValue(matches(/^[A-Za-z0-9][A-Za-z0-9-]*\/[A-Za-z0-9_.-]+$/, repo) && !['.', '..'].includes(repo.split('/')[1]),
    'Set GH_REPO or GITHUB_REPOSITORY to owner/repository');
  const root = `repos/${repo}`;
  const env = { ...process.env, GH_PROMPT_DISABLED: '1', GH_NO_UPDATE_NOTIFIER: '1', GH_DEBUG: '' };
  function api(endpoint, { method = 'GET', json, file, size, fd, pages = false } = {}) {
    const args = ['api', endpoint, '--hostname', 'github.com', '--method', method];
    if (json !== undefined) args.push('--input', '-', '-H', 'Content-Type: application/json');
    if (file !== undefined) args.push('--input', file, '-H', 'Content-Type: application/octet-stream', '-H', `Content-Length: ${size}`);
    if (fd !== undefined) args.push('-H', 'Accept: application/octet-stream', '--allow-escape-sequences');
    if (pages) args.push('--paginate', '--slurp');
    const result = spawnSync('gh', args, { input: json === undefined ? undefined : JSON.stringify(json),
      stdio: ['pipe', fd ?? 'pipe', 'pipe'], env, timeout: (file || fd !== undefined) ? 600_000 : 60_000,
      maxBuffer: 16 * metadataLimit });
    if (result.status !== 0) throw new GitHubError(endpoint, result);
    if (fd === undefined) return parseJson(result.stdout, endpoint);
  }
  const path = (suffix, options) => api(`${root}/${suffix}`, options);
  const optional = fn => {
    try { return fn(); }
    catch (e) { if (e instanceof GitHubError && e.status === 404) return null; throw e; }
  };
  function pages(suffix) {
    const result = path(`${suffix}?per_page=100`, { pages: true });
    requireValue(Array.isArray(result) && result.length > 0 && result.every(Array.isArray), `Invalid paginated GitHub response: ${suffix}`);
    return result.flat();
  }
  return {
    repo,
    latest: () => optional(() => path('releases/latest')),
    releases: () => pages('releases'),
    release: id => path(`releases/${id}`),
    tagged: tag => path(`releases/tags/${tag}`),
    assets: id => pages(`releases/${id}/assets`),
    download: (id, fd) => path(`releases/assets/${id}`, { fd }),
    pending(tag) {
      // The REST list or published-tag lookup can omit a draft. Query the exact
      // tag and then validate its full identity through the numeric REST ID.
      const [owner, name] = repo.split('/');
      const result = api('graphql', { method: 'POST', json: {
        query: 'query ($owner:String!, $name:String!, $tag:String!) { repository(owner:$owner,name:$name) { release(tagName:$tag) { databaseId isDraft } } }',
        variables: { owner, name, tag },
      } });
      requireValue(!result?.errors && record(result?.data?.repository) && Object.hasOwn(result.data.repository, 'release'), 'Exact GitHub release lookup failed');
      const release = result.data.repository.release;
      if (release === null) return null;
      requireValue(positive(release?.databaseId) && release.isDraft === true, `Conflicting release at ${tag}`);
      return path(`releases/${release.databaseId}`);
    },
    tagSource(tag) {
      const ref = optional(() => path(`git/ref/tags/${tag}`));
      if (ref === null) return null;
      requireValue(ref?.ref === `refs/tags/${tag}`, 'Wrong GitHub tag ref');
      let obj = ref.object;
      for (let i = 0; i < 8; i++) {
        requireValue(matches(shaPattern, obj?.sha), `Invalid tag object: ${tag}`);
        if (obj.type === 'commit') return obj.sha;
        requireValue(obj.type === 'tag', `Invalid tag target: ${tag}`);
        const annotation = path(`git/tags/${obj.sha}`);
        requireValue(annotation?.sha === obj.sha, `Wrong annotated tag: ${tag}`);
        obj = annotation.object;
      }
      throw new Error(`Too many annotated tag layers: ${tag}`);
    },
    createTag: (tag, source) => path('git/refs', { method: 'POST', json: { ref: `refs/tags/${tag}`, sha: source } }),
    createDraft: json => path('releases', { method: 'POST', json }),
    upload(id, file, size) {
      return api(`https://uploads.github.com/${root}/releases/${id}/assets?name=${encodeURIComponent(basename(file))}`, { method: 'POST', file, size });
    },
    promote: id => path(`releases/${id}`, { method: 'PATCH', json: { draft: false, prerelease: false, make_latest: 'true' } }),
  };
}

function releaseShape(r) {
  requireValue(positive(r?.id) && typeof r.tag_name === 'string' && typeof r.draft === 'boolean' && typeof r.prerelease === 'boolean',
    'Invalid GitHub release metadata');
  return r;
}

function stableRelease(r, tag = r?.tag_name) {
  releaseShape(r);
  requireValue(r.tag_name === tag && !r.draft && !r.prerelease, `Expected published stable release ${tag}`);
  requireValue(tag.startsWith('v'), 'Invalid native release tag');
  versionNumber(tag.slice(1));
  return r;
}

function filenameSet(platform, version) {
  const name = { windows: `Games-Windows-${version}.exe`, phone: `Games-Android-${version}.apk`, tv: `Games-Android-TV-${version}.apk` }[platform];
  return [name, `${name}.sha256`, ...(platform === 'windows' ? ['releases.win-x64.json', `Games-${version}-win-x64-full.nupkg`] : [])];
}

function nativeFiles(files, platform, version) {
  requireValue(Array.isArray(files) && files.length <= 64, `Invalid ${platform} file manifest`);
  const seen = new Set();
  const safe = files.map(f => {
    requireValue(matches(namePattern, f?.name) && !f.name.endsWith('.') && f.name.toLowerCase() !== indexName &&
      !platforms.some(p => `${p}.json` === f.name.toLowerCase()) && matches(hashPattern, f.sha256) && positive(f.size) && f.size <= assetLimit,
    `Invalid ${platform} file name, SHA-256 or size`);
    const key = f.name.toLowerCase();
    requireValue(!seen.has(key), `Duplicate ${platform} asset name: ${f.name}`);
    seen.add(key);
    return { name: f.name, sha256: f.sha256, size: f.size };
  }).sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0);
  for (const name of filenameSet(platform, version)) {
    requireValue(safe.some(f => f.name === name), `Missing ${platform} asset: ${name}`);
  }
  return safe;
}

function noCollisions(entries) {
  const names = new Set();
  for (const { files } of entries) for (const { name } of files) {
    const key = name.toLowerCase();
    requireValue(!names.has(key), `Release asset collision: ${name}`);
    names.add(key);
  }
}

async function fileInfo(path, algorithm = 'sha256') {
  const digest = createHash(algorithm);
  let size = 0;
  for await (const bytes of createReadStream(path)) { size += bytes.length; digest.update(bytes); }
  return { size, [algorithm]: digest.digest('hex') };
}

async function metadata(path, label) {
  const meta = await lstat(path);
  requireValue(meta.isFile() && meta.size <= metadataLimit, `Invalid metadata file: ${label}`);
  return readFile(path);
}

async function stageInputs(root, directory, selected, version, source) {
  const staged = {};
  for (const platform of selected) {
    const from = join(resolve(directory), platform);
    requireValue((await lstat(from)).isDirectory(), `Invalid staging directory: ${platform}`);
    const manifest = parseJson(await metadata(join(from, `${platform}.json`), platform), platform);
    requireValue(manifest?.platform === platform && manifest.version === version && manifest.source === source, `Wrong staged identity: ${platform}`);
    staged[platform] = { version, source, tag: `v${version}`, files: nativeFiles(manifest.files, platform, version) };
  }
  noCollisions(Object.values(staged));
  for (const [platform, { files }] of Object.entries(staged)) {
    const from = join(resolve(directory), platform);
    for (const file of files) {
      const original = join(from, file.name);
      const stat = await lstat(original);
      requireValue(stat.isFile() && stat.size === file.size, `Staged file is missing, not regular, or wrong size: ${file.name}`);
      const snapshot = join(root, file.name);
      await copyFile(original, snapshot, constants.COPYFILE_EXCL);
      const actual = await fileInfo(snapshot);
      requireValue(actual.size === file.size && actual.sha256 === file.sha256, `Staged size or SHA-256 mismatch: ${file.name}`);
    }
    const [installer, checksum, feed, pkg] = filenameSet(platform, version);
    const sum = (await metadata(join(root, checksum), checksum)).toString('utf8');
    const match = /^([0-9a-fA-F]{64}) [ *]([^\r\n]+)\r?\n?$/.exec(sum);
    requireValue(match?.[1].toLowerCase() === files.find(f => f.name === installer).sha256 && match[2] === installer,
      `Invalid checksum sidecar: ${checksum}`);
    if (feed) {
      const data = parseJson(await metadata(join(root, feed), feed), feed);
      const entry = data?.Assets?.[0];
      const full = files.find(f => f.name === pkg);
      requireValue(Array.isArray(data?.Assets) && data.Assets.length === 1 && entry?.PackageId === 'Games' && entry.Version === version &&
        entry.Type === 'Full' && entry.FileName === pkg && entry.Size === full.size && matches(/^[a-f0-9]{64}$/i, entry.SHA256) &&
        entry.SHA256.toLowerCase() === full.sha256, 'Invalid Windows feed identity, size or SHA-256');
      if (entry.SHA1 !== undefined) requireValue(matches(/^[a-f0-9]{40}$/i, entry.SHA1) &&
        entry.SHA1.toLowerCase() === (await fileInfo(join(root, pkg), 'sha1')).sha1, 'Invalid Windows feed SHA-1');
    }
  }
  return staged;
}

function releaseAssets(gh, id) {
  const assets = new Map();
  const ids = new Set();
  const names = new Set();
  for (const a of gh.assets(id)) {
    requireValue(positive(a?.id) && typeof a.name === 'string' && a.name.length > 0, 'Invalid GitHub release asset');
    const key = a.name.toLowerCase();
    requireValue(!ids.has(a.id) && !names.has(key), `Duplicate GitHub release asset: ${a.name}`);
    ids.add(a.id);
    names.add(key);
    assets.set(a.name, a);
  }
  return assets;
}

async function download(gh, root, asset) {
  const file = join(root, `asset-${asset.id}`);
  const output = await open(file, 'w', 0o600);
  try { gh.download(asset.id, output.fd); }
  finally { await output.close(); }
  return file;
}

function assetShape(asset, name, maxSize) {
  requireValue(asset?.state === 'uploaded' && positive(asset.size) && asset.size <= maxSize, `Missing or invalid uploaded asset: ${name}`);
  requireValue(asset.digest == null || matches(/^sha256:[a-f0-9]{64}$/, asset.digest), `Invalid GitHub digest: ${name}`);
}

async function verifyAsset(gh, root, assets, expected, readBack = false) {
  const asset = assets.get(expected.name);
  assetShape(asset, expected.name, assetLimit);
  requireValue(asset.size === expected.size, `GitHub asset size mismatch: ${expected.name}`);
  requireValue(asset.digest == null || asset.digest === `sha256:${expected.sha256}`, `GitHub asset digest mismatch: ${expected.name}`);
  if (readBack || asset.digest == null) {
    const downloaded = await download(gh, root, asset);
    const actual = await fileInfo(downloaded);
    await rm(downloaded);
    requireValue(actual.size === expected.size && actual.sha256 === expected.sha256, `Downloaded asset SHA-256/size mismatch: ${expected.name}`);
  }
}

async function discover(gh, root, latest = gh.latest()) {
  if (latest === null) {
    // A Latest 404 alone can hide auth/configuration problems or a removed Latest pointer.
    requireValue(!gh.releases().map(releaseShape).some(r => !r.draft && !r.prerelease), 'GitHub Latest is missing but a stable release exists');
    return { latest: null, source: null, inventory: { schema: 1, platforms: {} } };
  }
  stableRelease(latest);
  const topTag = latest.tag_name;
  const version = topTag.slice(1);
  const exactTop = stableRelease(gh.tagged(topTag), topTag);
  requireValue(exactTop.id === latest.id, 'GitHub Latest does not match its exact tag');
  const source = gh.tagSource(topTag);
  validateSource(version, source);
  const topAssets = releaseAssets(gh, latest.id);
  const idx = topAssets.get(indexName);
  assetShape(idx, indexName, metadataLimit);
  const indexPath = await download(gh, root, idx);
  const raw = await metadata(indexPath, indexName);
  const sha256 = createHash('sha256').update(raw).digest('hex');
  requireValue(raw.length === idx.size && (idx.digest == null || idx.digest === `sha256:${sha256}`), 'Current assets index digest/size mismatch');
  const data = parseJson(raw, indexName);
  requireValue(data?.schema === 1 && record(data.platforms) && Object.keys(data.platforms).length === platforms.length &&
    platforms.every(p => Object.hasOwn(data.platforms, p)), 'Incomplete or unsupported current assets inventory');
  const verified = {};
  const origins = new Map([[topTag, { source, assets: topAssets }]]);
  for (const platform of platforms) {
    const value = data.platforms[platform];
    const n = versionNumber(value?.version);
    requireValue(value.tag === `v${value.version}` && n <= versionNumber(version) && matches(shaPattern, value.source), `Invalid ${platform} inventory provenance`);
    const files = nativeFiles(value.files, platform, value.version);
    if (!origins.has(value.tag)) {
      const release = stableRelease(gh.tagged(value.tag), value.tag);
      const exactSource = gh.tagSource(value.tag);
      validateSource(value.version, exactSource);
      requireAncestor(exactSource, source);
      origins.set(value.tag, { source: exactSource, assets: releaseAssets(gh, release.id) });
    }
    const origin = origins.get(value.tag);
    requireValue(origin.source === value.source, `Wrong source for ${platform} at ${value.tag}`);
    for (const file of files) await verifyAsset(gh, root, origin.assets, file);
    verified[platform] = { version: value.version, source: value.source, tag: value.tag, files };
  }
  for (const tag of origins.keys()) noCollisions(Object.values(verified).filter(p => p.tag === tag));
  requireValue(Object.values(verified).some(p => p.tag === topTag), 'Latest tag contains no current native publication');
  return { latest, source, index: { id: idx.id, size: idx.size, sha256 }, inventory: { schema: 1, platforms: verified } };
}

function downloadsTable(repo, inventory) {
  const labels = { windows: ['Windows', 'Unsigned x64 installer'], phone: ['Android phone', 'Signed APK'], tv: ['Android TV', 'Signed APK'] };
  const lines = ['## Current downloads', '', '| Platform | Version | Download | SHA-256 | Status |', '| --- | --- | --- | --- | --- |'];
  for (const platform of platforms) {
    const { version, tag } = inventory.platforms[platform];
    const [filename, checksum] = filenameSet(platform, version);
    const [label, status] = labels[platform];
    const base = `https://github.com/${repo}/releases/download/${tag}`;
    lines.push(`| ${label} | ${version} | [${filename}](${base}/${filename}) | [Checksum](${base}/${checksum}) | ${status} |`);
  }
  return `${lines.join('\n')}\n`;
}

function expectedDraft(release, id, tag, source, title, body) {
  releaseShape(release);
  requireValue(release.id === id && release.tag_name === tag && release.target_commitish === source && release.draft &&
    !release.prerelease && release.name === title && release.body === body, `Draft identity or description conflict at ${tag}`);
}

async function publish(gh, root, version, source, directory, selected) {
  validateSource(version, source);
  if (selected.length === 0) return;
  requireValue(git('rev-parse', 'HEAD') === source, 'Publication source does not match checkout HEAD');
  const tag = `v${version}`;
  const uploadRoot = join(root, 'upload');
  await mkdir(uploadRoot);
  const staged = await stageInputs(uploadRoot, directory, selected, version, source);
  const before = await discover(gh, root);
  const catalog = gh.releases().map(releaseShape);
  for (const r of catalog) {
    if (!r.draft && !r.prerelease && /^v0\.1\.[1-9][0-9]{0,9}$/.test(r.tag_name)) {
      requireValue(versionNumber(r.tag_name.slice(1)) <= versionNumber(version), 'Stale native release: newer stable release already exists');
    }
  }
  const candidates = catalog.filter(r => r.tag_name === tag);
  requireValue(candidates.length <= 1, `Conflicting releases at ${tag}`);
  let release = candidates[0];
  const latestTag = before.latest?.tag_name;
  if (latestTag === tag) {
    requireValue(before.source === source && (!release || release.id === before.latest.id), `Published release source conflict at ${tag}`);
    const published = before.inventory.platforms;
    requireValue(isDeepStrictEqual(Object.keys(published).filter(p => published[p].tag === tag).sort(), [...selected].sort()),
      `Published platform selection conflict at ${tag}`);
    for (const [platform, entry] of Object.entries(staged)) {
      requireValue(isDeepStrictEqual(entry, published[platform]), `Published asset conflict: ${platform} at ${tag}`);
    }
    return;
  }
  if (!before.latest) requireValue(selected.length === platforms.length, 'First native release requires all three platforms');
  else {
    requireValue(versionNumber(latestTag.slice(1)) < versionNumber(version), 'Stale native release version');
    requireAncestor(before.source, source);
  }
  const inventory = { schema: 1, platforms: Object.fromEntries(platforms.map(p => [p, staged[p] ?? before.inventory.platforms[p]])) };
  const title = `Games ${version}`;
  const body = downloadsTable(gh.repo, inventory);
  const indexPath = join(uploadRoot, indexName);
  await writeFile(indexPath, `${JSON.stringify(inventory)}\n`, { flag: 'wx', mode: 0o600 });
  const files = [...Object.values(staged).flatMap(p => p.files), { name: indexName, ...await fileInfo(indexPath) }];

  release ??= gh.pending(tag);
  let tagSource = gh.tagSource(tag);
  requireValue(tagSource === null || tagSource === source, `Tag source conflict at ${tag}`);
  if (release) {
    expectedDraft(gh.release(release.id), release.id, tag, source, title, body);
  }
  if (tagSource === null) {
    gh.createTag(tag, source);
    tagSource = gh.tagSource(tag);
  }
  requireValue(tagSource === source, `Exact tag readback failed at ${tag}`);
  if (!release) release = releaseShape(gh.createDraft({ tag_name: tag, target_commitish: source, name: title, body, draft: true, prerelease: false, make_latest: 'false' }));
  const id = release.id;
  expectedDraft(gh.release(id), id, tag, source, title, body);
  const existing = releaseAssets(gh, id);
  // Preflight every collision before uploading anything. Starter assets and wrong
  // bytes need operator intervention; the publisher never deletes release assets.
  for (const name of existing.keys()) requireValue(files.some(f => f.name === name), `Unexpected draft asset: ${name}`);
  for (const file of files.filter(f => existing.has(f.name))) await verifyAsset(gh, root, existing, file, true);
  for (const file of files.filter(f => !existing.has(f.name))) gh.upload(id, join(uploadRoot, file.name), file.size);

  const readBack = releaseAssets(gh, id);
  requireValue(readBack.size === files.length, 'Draft asset readback has an unexpected file count');
  for (const file of files) {
    requireValue(!existing.has(file.name) || existing.get(file.name).id === readBack.get(file.name)?.id, `Existing draft asset replaced: ${file.name}`);
    await verifyAsset(gh, root, readBack, file, true);
  }
  // The workflow owns serialization; reject changes observable since our baseline read.
  const recheck = await discover(gh, root);
  requireValue(recheck.latest?.id === before.latest?.id && recheck.source === before.source && isDeepStrictEqual(recheck.index, before.index),
    'GitHub Latest changed during native publication');
  const latestAssets = releaseAssets(gh, id);
  requireValue(latestAssets.size === readBack.size && [...readBack].every(([name, a]) => {
    const b = latestAssets.get(name);
    return b?.id === a.id && b.size === a.size && b.digest === a.digest && b.state === a.state;
  }), 'Draft asset inventory changed after readback');
  requireValue(gh.tagSource(tag) === source, `Tag changed during native publication: ${tag}`);
  expectedDraft(gh.release(id), id, tag, source, title, body);
  gh.promote(id);
  const after = await discover(gh, root);
  requireValue(after.latest?.id === id && after.latest.name === title && after.latest.body === body && after.source === source &&
    isDeepStrictEqual(after.inventory, inventory) && after.index.sha256 === files.at(-1).sha256,
  'Published release or Latest readback does not match the verified draft');
}

async function writeInventory(path, inventory) {
  const dir = await mkdtemp(join(dirname(resolve(path)), '.games-native-inventory-'));
  try {
    const tmp = join(dir, 'output.json');
    await writeFile(tmp, `${JSON.stringify(inventory)}\n`, { flag: 'wx' });
    await rename(tmp, path);
  } finally { await rm(dir, { recursive: true, force: true }); }
}

async function main([command, ...args]) {
  const usage = 'Usage: native-release.mjs inventory <outpath> | publish <version> <source> <directory> <windows,phone,tv or empty>';
  requireValue((command === 'inventory' && args.length === 1 && args[0]) ||
    (command === 'publish' && args.length === 4 && args[0] && args[1] && args[2]), usage);
  const root = await mkdtemp(join(tmpdir(), 'games-native-release-'));
  try {
    const gh = gitHub(process.env.GH_REPO || process.env.GITHUB_REPOSITORY);
    if (command === 'inventory') {
      const { inventory } = await discover(gh, root);
      await writeInventory(args[0], inventory);
    } else {
      const [version, source, dir, selection] = args;
      const requested = selection === '' ? [] : selection.split(',');
      requireValue(new Set(requested).size === requested.length && requested.every(p => platforms.includes(p)), 'Invalid selected native platforms');
      await publish(gh, root, version, source, dir, platforms.filter(p => requested.includes(p)));
    }
  } finally { await rm(root, { recursive: true, force: true }); }
}

try { await main(process.argv.slice(2)); }
catch (error) { console.error(`Games native release: ${error.message}`); process.exitCode = 1; }
