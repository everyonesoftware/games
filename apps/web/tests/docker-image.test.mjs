import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { mkdtemp, mkdir, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { once } from 'node:events';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { gunzipSync } from 'node:zlib';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const sha = spawnSync('git', ['rev-parse', 'HEAD'], { cwd: root, encoding: 'utf8' }).stdout.trim();
const count = spawnSync('git', ['rev-list', '--count', 'HEAD'], { cwd: root, encoding: 'utf8' }).stdout.trim();
const version = `0.1.${count}`;
const image = `ghcr.io/everyonesoftware/games:${version}`;

test('build rejects a version that does not match Git before invoking Docker', () => {
  const result = spawnSync('bash', ['apps/web/build-image.sh', `0.1.${Number(count) + 1}`, sha], { cwd: root, encoding: 'utf8' });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /expected version/);
});

test('staging reloads the saved image before smoke, retries a reset, and records archive integrity', async () => {
  const temp = await mkdtemp(join(tmpdir(), 'games-image-test-'));
  let healthRequests = 0;
  let committed = false;
  const uploadStatuses = [];
  let canUpload = false;
  let logins = 0;
  const setupCalls = [];
  let adminCreated = false;
  const sessions = new Map();
  const coverOperations = [];
  const artworkPreferences = new Map();
  let server, restartedServer;
  let restarted = false;
  try {
    const id = createHash('sha256').update('Smoke_Test.SFC').digest('hex');
    const uploaded = { id: 'fixture-upload', title: 'Upload Smoke', platform: 'nes' };
    const loose = { id, title: 'Smoke Test', platform: 'snes' };
    const responses = {
      '/': '<title>Games</title>',
      '/app.js': 'console.log("games");',
      '/upload.js': 'console.log("uploads");',
      '/cover-picker.js': 'export {};',
      '/game-detail.js': 'export {};',
      '/identify-picker.js': 'export {};',
      '/styles.css': 'body {}',
      '/favicon.svg': '<svg/>',
      '/api/v1/version': JSON.stringify({ version }),
    };
    const handle = (req, res) => {
      if (req.url === '/healthz') {
        if (++healthRequests === 1) return req.socket.resetAndDestroy();
        return res.end('{"status":"ok"}');
      }
      const account = req.headers.cookie?.split('games_session=')[1];
      const binding = req.headers['x-games-session'];
      if (req.url === '/api/v1/auth/setup') {
        setupCalls.push(req.method);
        if (req.method === 'GET') return res.end(JSON.stringify({ required: !adminCreated }));
        let body = '';
        return req.setEncoding('utf8').on('data', (chunk) => { body += chunk; }).on('end', () => {
          assert.equal(req.headers['x-games-request'], '1');
          const { username, password } = JSON.parse(body);
          assert.equal(username, 'admin');
          assert.ok(password.length >= 12);
          assert.equal(adminCreated, false);
          adminCreated = true;
          res.writeHead(201).end(JSON.stringify({ username, admin: true, canUpload: true }));
        });
      }
      if (req.url === '/api/v1/auth/login') {
        let body = '';
        return req.setEncoding('utf8').on('data', (chunk) => { body += chunk; }).on('end', () => {
          const { username, password } = JSON.parse(body);
          assert.ok(password.length >= 12);
          assert.equal(req.headers['x-games-request'], '1');
          assert.equal(adminCreated, true);
          logins++;
          const sessionId = Buffer.alloc(32, logins).toString('base64url');
          sessions.set(username, sessionId);
          res.setHeader('Set-Cookie', `games_session=${username}; Path=/api/v1; HttpOnly`);
          res.end(JSON.stringify({ username, admin: username === 'admin', canUpload, sessionId, expiresAt: '2099-01-01T00:00:00Z' }));
        });
      }
      if (req.url.startsWith('/api/v1/accounts')) {
        if (!binding || binding !== sessions.get(account)) return res.writeHead(401).end('{}');
        assert.equal(account, 'admin');
        assert.equal(req.headers['x-games-request'], '1');
        let body = '';
        return req.setEncoding('utf8').on('data', (chunk) => { body += chunk; }).on('end', () => {
          canUpload = JSON.parse(body).canUpload;
          res.writeHead(req.method === 'POST' ? 201 : 200).end(JSON.stringify({ username: 'reader', admin: false, canUpload }));
        });
      }
      if (req.url === '/api/v1/library' || req.url === '/api/v1/library?include=nes') {
        if (!account) return res.writeHead(401).end('{}');
        return res.end(JSON.stringify({ games: committed && req.url.endsWith('?include=nes') ? [loose, uploaded] : [loose] }));
      }
      if (req.url === `/api/v1/game-details/${id}`) {
        return account && binding === sessions.get(account) ? res.end('{}') : res.writeHead(401).end('{}');
      }
      const kind = ['cover', 'background'].find(kind => req.url === `/api/v1/${kind}-preferences/${id}`);
      if (kind) {
        assert.ok(binding && binding === sessions.get(account));
        coverOperations.push(`${kind} ${req.method} ${account}`);
        if (req.method === 'GET') return res.end(JSON.stringify(account === 'reader' && artworkPreferences.get(kind) || { selected:'automatic', urls:[], revision:0 }));
        assert.equal(req.method, 'PUT');
        assert.equal(account, 'reader');
        assert.equal(req.headers['x-games-request'], '1');
        let body = '';
        return req.setEncoding('utf8').on('data', chunk => { body += chunk; }).on('end', () => {
          const change = JSON.parse(body);
          const url = `https://example.test/${kind}.png`;
          assert.deepEqual(change, {selected:`url:${url}`, urls:[url], revision:0});
          const saved = {...change, revision:1};
          artworkPreferences.set(kind, saved);
          res.end(JSON.stringify(saved));
        });
      }
      if (req.url === '/api/v1/imports' && req.method === 'POST') {
        assert.equal(req.headers['x-games-request'], '1');
        const status = !account || !binding || binding !== sessions.get(account) ? 401 : canUpload ? 201 : 403;
        uploadStatuses.push(status);
        return req.setEncoding('utf8').on('data', () => {}).on('end', () => {
          if (status === 201) committed = true;
          res.writeHead(status).end(status === 201 ? JSON.stringify({ added: [uploaded], skipped: 0 }) : '{}');
        });
      }
      if (Object.hasOwn(responses, req.url)) return res.end(responses[req.url]);
      res.writeHead(404).end();
    };
    server = createServer((req, res) => restarted ? res.writeHead(503).end() : handle(req, res)).listen(0, '127.0.0.1');
    restartedServer = createServer((req, res) => {
      restarted = true;
      handle(req, res);
    }).listen(0, '127.0.0.1');
    await Promise.all([once(server, 'listening'), once(restartedServer, 'listening')]);
    await mkdir(join(temp, 'bin'));
    await writeFile(join(temp, 'bin/docker'), `#!/usr/bin/env bash
set -eu
state=$TMPDIR/docker-state
case "$1 $2" in
  'build --build-arg')
    [[ "$*" == "build --build-arg GAMES_VERSION=$EXPECTED_VERSION --build-arg GAMES_SOURCE_SHA=$EXPECTED_SHA --tag $EXPECTED_IMAGE ." ]]
    [[ ! -e $state ]]
    printf 'built' > "$state" ;;
  'image inspect')
    [[ -e $state && "\${!#}" == "$EXPECTED_IMAGE" ]]
    case "$*" in
      *Config.Labels*) printf '%s\\n' "$EXPECTED_IMAGE_METADATA" ;;
      *) printf 'sha256:test-image\\n' ;;
    esac ;;
  'image save') [[ $(<"$state") == built && "\${!#}" == "$EXPECTED_IMAGE" ]]; printf 'test archive' ;;
  'image rm') [[ "\${!#}" == "$EXPECTED_IMAGE" ]]; rm "$state" ;;
  'image load') [[ ! -e $state && $(gzip -dc -- "\${!#}") == 'test archive' ]]; printf 'loaded' > "$state" ;;
  'network create') printf 'network-id\\n' ;;
  'network rm') touch "$TMPDIR/network-removed" ;;
  'volume create') printf '%s-id\\n' "\${3##*-}" ;;
  'volume rm') [[ "$3" == imports-id || "$3" == accounts-id ]]; touch "$TMPDIR/$3-removed" ;;
  'container rm') touch "$TMPDIR/container-removed" ;;
  'container exec'|'container logs') ;;
  'container port')
    port=$TEST_PORT
    if [[ -f $TMPDIR/container-removed ]]; then port=$TEST_RESTART_PORT; fi
    printf '127.0.0.1:%s\\n' "$port" ;;
  'container run')
    [[ $(<"$state") == loaded && "\${!#}" == "$EXPECTED_IMAGE" ]]
    [[ "$*" == *'--env GAMES_UPLOAD_DIR=/uploads'* ]]
    [[ "$*" == *'target=/library,readonly'* && "$*" == *'type=volume,source=imports-id,target=/uploads'* && "$*" == *'type=volume,source=accounts-id,target=/accounts'* ]]
    printf 'container-id\\n' ;;
  *) printf 'Unexpected Docker command: %s\\n' "$*" >&2; exit 1 ;;
esac
`, { mode: 0o755 });
    const out = join(temp, 'out');
    const child = spawn('bash', ['apps/web/stage-image.sh', version, sha, out], {
      cwd: root, env: { ...process.env, PATH: `${join(temp, 'bin')}:${process.env.PATH}`, TMPDIR: temp,
        EXPECTED_IMAGE: image, EXPECTED_VERSION: version, EXPECTED_SHA: sha,
        TEST_PORT: String(server.address().port), TEST_RESTART_PORT: String(restartedServer.address().port),
        EXPECTED_IMAGE_METADATA: `https://github.com/everyonesoftware/games ${sha} ${version}` },
      stdio: ['ignore', 'ignore', 'pipe'],
    });
    let stderr = '';
    child.stderr.setEncoding('utf8').on('data', (chunk) => { stderr += chunk; });
    const [status] = await once(child, 'close');
    assert.equal(status, 0, stderr);
    assert.equal(healthRequests, 3);
    assert.deepEqual(setupCalls, ['GET', 'POST', 'GET', 'GET']);
    assert.equal(logins, 4);
    assert.deepEqual(uploadStatuses, [401, 403, 201, 403]);
    assert.deepEqual(coverOperations, ['cover PUT reader', 'cover GET reader', 'cover GET admin',
      'background PUT reader', 'cover GET reader', 'cover GET reader', 'background GET reader']);
    assert.deepEqual((await readdir(temp)).sort(), ['accounts-id-removed', 'bin', 'container-removed', 'imports-id-removed', 'network-removed', 'out']);
    assert.deepEqual((await readdir(out)).sort(), ['image.tar.gz', 'web.json']);
    const archive = await readFile(join(out, 'image.tar.gz'));
    assert.equal(gunzipSync(archive).toString(), 'test archive');
    assert.deepEqual(JSON.parse(await readFile(join(out, 'web.json'), 'utf8')), {
      platform: 'web', version, source: sha,
      files: [{ name: 'image.tar.gz', sha256: createHash('sha256').update(archive).digest('hex'), size: archive.length }],
    });
  } finally {
    server?.close();
    restartedServer?.close();
    await rm(temp, { recursive: true, force: true });
  }
});
