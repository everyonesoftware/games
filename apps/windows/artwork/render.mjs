import assert from 'node:assert/strict';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { createRequire } from 'node:module';
const [playwright, chrome, source, output] = process.argv.slice(2);
if (!playwright || !chrome || !source || !output) {
  throw new Error('Usage: node render.mjs <Playwright installation> <Chromium executable> <SVG> <output directory>');
}
const { chromium } = createRequire(import.meta.url)(playwright);
const svg = await readFile(source, 'utf8');
const sizes = [16, 20, 24, 32, 40, 48, 64, 96, 128, 256];
const browser = await chromium.launch({ executablePath: chrome });
const page = await browser.newPage();
let frames;
try {
  frames = (await page.evaluate(async ({ svg, sizes }) => {
    return Promise.all(sizes.map(async size => {
      const root = new DOMParser().parseFromString(svg, 'image/svg+xml').documentElement;
      if (root.localName !== 'svg' || root.getAttribute('viewBox') !== '0 0 128 128') throw new Error('Unexpected SVG');
      root.setAttribute('width', size);
      root.setAttribute('height', size);
      const image = new Image();
      image.src = `data:image/svg+xml,${encodeURIComponent(new XMLSerializer().serializeToString(root))}`;
      await image.decode();
      const canvas = document.createElement('canvas');
      canvas.width = canvas.height = size;
      canvas.getContext('2d').drawImage(image, 0, 0);
      return canvas.toDataURL('image/png').split(',')[1];
    }));
  }, { svg, sizes })).map(base64 => Buffer.from(base64, 'base64'));
} finally { await browser.close(); }
const header = Buffer.alloc(6 + 16 * sizes.length);
header.writeUInt16LE(1, 2);
header.writeUInt16LE(sizes.length, 4);
let offset = header.length;
for (const [i, size] of sizes.entries()) {
  const png = frames[i];
  assert.equal(png.readUInt32BE(16), size);
  assert.equal(png.readUInt32BE(20), size);
  const pos = 6 + 16 * i;
  header[pos] = header[pos + 1] = size % 256;
  header.writeUInt16LE(1, pos + 4);
  header.writeUInt16LE(32, pos + 6);
  header.writeUInt32LE(png.length, pos + 8);
  header.writeUInt32LE(offset, pos + 12);
  offset += png.length;
}
await mkdir(output, { recursive: true });
await writeFile(join(output, 'Games.ico'), Buffer.concat([header, ...frames]));
await writeFile(join(output, 'Games.png'), frames.at(-1));
await writeFile(join(output, 'Games-16.png'), frames[0]);
