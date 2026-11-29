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

test('Services capture is advisory and bound to successful Web publication in the release job', () => {
  assert.ok(release.includes('services_artifact: ${{ steps.services_capture.outputs.artifact }}'));
  assert.match(release, /id: image\n        if: steps\.eligible\.outputs\.web == 'true'/);
  assert.ok(release.includes('bash scripts/registry.sh publish "$VERSION" "$SOURCE" "$RUNNER_TEMP/release/web"'));
  assert.ok(release.includes('name: published-web\n          path: ${{ runner.temp }}/release/web/published-web.json'));
  assert.match(release, /id: services_metadata\n        if: steps\.image\.outcome == 'success'\n        continue-on-error: true\n/);
  assert.ok(release.includes('COUNT: ${{ needs.validate.outputs.count }}'));
  const capture = release.match(/id: services_capture\n(.*?)(?=\n      - )/s)?.[1];
  assert.match(capture, /if: steps\.services_metadata\.outcome == 'success'\n        continue-on-error: true\n/);
  assert.match(capture, /uses: everyonesoftware\/workflows-common\/actions\/capture-image-v1@[0-9a-f]{40}/);
  for (const input of ['digest', 'tags', 'version']) {
    assert.ok(capture.includes(`${input}: \${{ steps.services_metadata.outputs.${input} }}`));
  }
});

test('Services notify uses the same pin and requires enabled, successful main publication', () => {
  const notify = workflow.split('\n  services_notify:\n')[1];
  assert.ok(notify, 'missing Services notification job');
  assert.ok(notify.includes("if: ${{ !cancelled() && (github.event_name == 'push' || github.event_name == 'workflow_dispatch') && github.ref == 'refs/heads/main' && needs.release.result == 'success' && needs.release.outputs.services_artifact != '' && vars.SERVICES_PUBLISH_NOTIFICATIONS == 'true' }}"));
  assert.ok(notify.includes('needs: release\n'));
  assert.ok(notify.includes('permissions:\n      contents: read\n      id-token: write\n'));
  const pin = release.match(/capture-image-v1@([0-9a-f]{40})/)?.[1];
  assert.ok(pin && notify.includes(`uses: everyonesoftware/workflows-common/.github/workflows/notify-image-v1.yml@${pin}`));
  assert.ok(notify.includes('artifact: ${{ needs.release.outputs.services_artifact }}'));
  for (const [input, variable] of Object.entries({
    'services-url': 'SERVICES_PUBLISH_URL',
    'tailscale-client-id': 'TAILSCALE_CLIENT_ID',
    'tailscale-audience': 'TAILSCALE_AUDIENCE',
    'tailscale-tags': 'TAILSCALE_TAGS',
  })) assert.ok(notify.includes(`${input}: \${{ vars.${variable} }}`));
  assert.ok(notify.includes('secrets:\n      services-token: ${{ secrets.SERVICES_PUBLISH_TOKEN }}'));
});

test('Services metadata uses only the current verified publication and emits the corresponding full tags', t => {
  const script = release.match(/id: services_metadata\n.*?        run: \|\n(.*?)(?=\n      - )/s)?.[1];
  assert.ok(script, 'missing Services publication metadata step');
  const work = mkdtempSync(join(tmpdir(), 'games-services-metadata-'));
  t.after(() => rmSync(work, {recursive: true, force: true}));
  const publication = join(work, 'published-web.json');
  const output = join(work, 'output');
  const record = {source: 'a'.repeat(40), version: '0.1.47', image: 'ghcr.io/everyonesoftware/games', digest: `sha256:${'b'.repeat(64)}`};
  const env = {...process.env, VERSION: record.version, SOURCE: record.source, COUNT: '47',
    GH_REPO: 'everyonesoftware/games', GAMES_WEB_PUBLICATION: publication, GITHUB_OUTPUT: output};
  function run(changes = {}, overrides = {}) {
    writeFileSync(publication, JSON.stringify({...record, ...changes}));
    writeFileSync(output, '');
    return spawnSync('bash', ['-e', '-c', script.replace(/^ {10}/gm, '')], {env: {...env, ...overrides}, encoding: 'utf8'});
  }
  const valid = run();
  assert.equal(valid.status, 0, valid.stderr);
  assert.equal(readFileSync(output, 'utf8'), `digest=${record.digest}\nversion=47\ntags<<SERVICES_IMAGE_TAGS\n${record.image}:0.1.47\n${record.image}:latest\nSERVICES_IMAGE_TAGS\n`);
  for (const changes of [{source: 'c'.repeat(40)}, {version: '0.1.46'}, {image: 'ghcr.io/everyonesoftware/other'}, {digest: `${record.digest}\nversion=48`}, {digest: undefined}]) {
    assert.equal(run(changes).status, 1, JSON.stringify(changes));
    assert.equal(readFileSync(output, 'utf8'), '');
  }
  assert.equal(run({}, {COUNT: '48'}).status, 1);
  assert.equal(readFileSync(output, 'utf8'), '');
});
