import { readFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

const start = '<!-- games-downloads:start -->';
const end = '<!-- games-downloads:end -->';
const platforms = [['windows','Windows x64','.exe','Unsigned'],['phone','Android','.apk','Signed'],['tv','Android TV','.apk','Signed']];
export function renderDownloads(original, inventory, repo, webVersion = '') {
  if (!/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repo) || (webVersion && !/^0\.1\.[1-9]\d*$/.test(webVersion))) throw Error('Invalid downloads inputs');
  const a = original.indexOf(start), b = original.indexOf(end);
  if (a < 0 || b < a || original.lastIndexOf(start) !== a || original.lastIndexOf(end) !== b) throw Error('Invalid downloads markers');
  const rows = ['| Platform | Version | Download | Status |','| --- | --- | --- | --- |',webVersion
    ? `| Web / Docker | ${webVersion} | [Deploy](#run-the-web-app) · \`ghcr.io/${repo}:${webVersion}\` | Private GHCR package |`
    : '| Web / Docker | — | [Build locally](#run-the-web-app) | Not published |'];
  for (const [id, title, ext, status] of platforms) {
    const asset = inventory.platforms[id];
    if (!asset) {
      rows.push(`| ${title} | — | [Build locally](apps/${id === 'windows' ? 'windows' : 'android'}/README.md) | Not published |`);
      continue;
    }
    const binary = asset.files.find(x => x.name.endsWith(ext));
    if (!binary || !asset.files.some(x => x.name === `${binary.name}.sha256`) || !/^v0\.1\.[1-9]\d*$/.test(asset.tag)) throw Error(`Incomplete ${id} inventory`);
    const url = `https://github.com/${repo}/releases/download/${asset.tag}/${encodeURIComponent(binary.name)}`;
    rows.push(`| ${title} | ${asset.version} | [${ext === '.exe' ? 'Installer' : 'APK'}](${url}) · [SHA-256](${url}.sha256) | ${status} |`);
  }
  return original.slice(0, a + start.length) + '\n' + rows.join('\n') + '\n' + original.slice(b);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const [, , file, inventory, repo, webVersion] = process.argv;
  process.stdout.write(renderDownloads(readFileSync(file, 'utf8'), JSON.parse(readFileSync(inventory, 'utf8')), repo, webVersion));
}
