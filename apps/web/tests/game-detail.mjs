import assert from 'node:assert/strict';
import {spawn} from 'node:child_process';
import {createHash, randomBytes} from 'node:crypto';
import {once} from 'node:events';
import {mkdir, mkdtemp, rename, rm, writeFile} from 'node:fs/promises';
import {createServer} from 'node:net';
import {tmpdir} from 'node:os';
import {join, resolve} from 'node:path';
import {setTimeout as sleep} from 'node:timers/promises';
import {pathToFileURL} from 'node:url';

if (!process.argv[2]) throw Error('Usage: node tests/game-detail.mjs /path/to/built/games');
const executable = resolve(process.argv[2]);
const {chromium} = await import(process.env.PLAYWRIGHT_MODULE ? pathToFileURL(resolve(process.env.PLAYWRIGHT_MODULE)).href : 'playwright');
const root = await mkdtemp(join(tmpdir(), 'games-detail-'));
const library = join(root, 'library');
const accounts = join(root, 'accounts');
const uploads = join(root, 'uploads');
const metadata = join(root, 'metadata.json');
const title = 'Moon Harbor';
const id = createHash('sha256').update(`${title}.sfc`).digest('hex');
const route = `/#game/${id}`;
const details = `/api/v1/game-details/${id}`;
const backgroundPrefs = `/api/v1/background-preferences/${id}`;
const coverPrefs = `/api/v1/cover-preferences/${id}`;
const username = 'detail-admin';
const password = randomBytes(24).toString('hex');
const custom = 'https://art.example.test/harbor.svg';
let processHandle, browser;
try {
  await mkdir(library);
  await mkdir(accounts, {mode:0o700});
  await mkdir(uploads, {mode:0o700});
  await writeFile(join(library, `${title}.sfc`), 'test fixture');
  await writeFile(join(library, 'Pocket Trail.gba'), 'test fixture');
  await writeFile(join(library, 'Dense Notes.sfc'), 'test fixture');
  await writeFile(join(library, 'Final Fantasy 1.nes'), 'test fixture');
  const fullLabel='<'.repeat(128), fullDeveloper='A'.repeat(256);
  await writeFile(metadata, JSON.stringify([
    {title, platform:'snes', description:'Follow the channel markers.\n\nExplore the coast at low tide.', platforms:['SNES','Game Boy Advance'], releases:[{label:'SNES · Japan', date:'1995-09-22'}], developer:'Lowtide Studio'},
    {id:'harbor-usa', title:'Moon Harbor (USA)', platform:'snes', description:'North American release notes.', releases:[{label:'North America',date:'1996-02-16'}], developer:'Lowtide America'},
    {id:'trail', title:'New Trail', platform:'gba', description:'Automatically populated trail notes.'},
    {title:'Dense Notes', platform:'snes', description:'<'.repeat(8192), developer:fullDeveloper, platforms:Array(32).fill(fullLabel), releases:Array(32).fill({label:fullLabel,date:'1995-09-22'})},
    {id:'fantasy-plus',title:'FINAL FANTASY ++',platform:'nes',releases:[{label:'NES · Worldwide',date:'2007-01-01'}]},
    {id:'fantasy-original',title:'Final Fantasy',platform:'nes',developer:'Square',releases:[
      {label:'Wii · Europe',date:'2010-05-07'}, {label:'Wii · Japan',date:'2009-05-26'}, {label:'Wii · Australia',date:'2010-05-07'},
      {label:'Nintendo Entertainment System · North America',date:'1990-07-12'}, {label:'Family Computer · Japan',date:'1987-12-18'},
    ]},
    {id:'fantasy-edition',title:'Final Fantasy',platform:'nes',releases:[{label:'Worldwide',date:'1995-01-01'}]},
    {id:'fantasy-undated',title:'Final Fantasy II',platform:'nes',releases:[{label:'Wii · Japan',date:'2009-06-16'}]},
  ]));
  const listener = createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const address = `127.0.0.1:${listener.address().port}`;
  await new Promise((done, fail) => listener.close(error => error ? fail(error) : done()));
  const base = `http://${address}`;
  const start = async () => {
    processHandle = spawn(executable, ['-listen', address, '-library', library], {stdio:'inherit', env:{...process.env,
      GAMES_AUTH_DIR:accounts, GAMES_METADATA_FILE:metadata, GAMES_IGDB_CLIENT_ID:'', GAMES_IGDB_CLIENT_SECRET:'',
      GAMES_DISABLE_COVERS:'0', GAMES_ALLOWED_HOST:'', GAMES_UPLOAD_DIR:uploads, GAMES_IMPORT_DIR:''}});
    for (let n=0; n<50; n++) {
      assert.equal(processHandle.exitCode, null);
      if (await fetch(base+'/healthz', {signal:AbortSignal.timeout(500)}).then(r=>r.ok,()=>false)) return;
      await sleep(100);
    }
    assert.fail('Games Server did not start');
  };
  const stop = async () => {const exit=once(processHandle, 'exit');processHandle.kill();await exit;};
  await start();
  assert.equal((await fetch(base+details)).status,401);
  assert.equal((await fetch(base+backgroundPrefs)).status,401);
  assert.equal((await fetch(base+'/api/v1/auth/setup', {method:'POST',headers:{'Content-Type':'application/json','X-Games-Request':'1'},body:JSON.stringify({username,password})})).status,201);
  browser = await chromium.launch({...(process.env.CHROME_BIN ? {executablePath:process.env.CHROME_BIN} : {}),chromiumSandbox:true});
  const page = await browser.newPage({viewport:{width:1280,height:850}});
  page.setDefaultTimeout(6500);
  const errors=[];
  page.on('pageerror',error=>errors.push(error.message));
  const png = await page.evaluate(() => {
    const canvas=document.createElement('canvas');canvas.width=640;canvas.height=360;
    const ctx=canvas.getContext('2d');ctx.fillStyle='#5577aa';ctx.fillRect(0,0,640,360);ctx.fillStyle='#44776c';ctx.fillRect(0,195,640,165);
    return canvas.toDataURL().split(',')[1];
  });
  // Fixture only the third-party artwork; metadata and preference routes are real.
  await page.route(/\/api\/v1\/(?:backgrounds|covers)\//, async request => {
    assert.ok(request.request().headers()['x-games-session']);
    if (request.request().url().endsWith('/options')) return request.fulfill({json:{options:[{id:'suggestion:japan',label:'Japan'}]}});
    await request.fulfill({contentType:'image/png',body:Buffer.from(png,'base64')});
  });
  await page.route(custom, async request => {
    assert.equal(request.request().resourceType(),'image');
    assert.equal(request.request().headers().referer,undefined);
    await request.fulfill({contentType:'image/svg+xml',body:'<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360"><rect width="640" height="360" fill="#abc"/></svg>'});
  });
  const heading = name => page.getByRole('heading',{name,exact:true});
  const entry = page.getByRole('link',{name:title,exact:true});
  const detailsMenu = page.getByRole('button',{name:'Game artwork actions'});
  const menu = page.getByRole('menu',{name:'Game artwork actions'});
  const back = page.getByRole('link',{name:'Back to Library'});
  const dialog = page.getByRole('dialog',{name:'Change background'});
  const button = name => dialog.getByRole('button',{name,exact:true});
  const radio = name => dialog.getByRole('radio',{name});
  const backdrop = page.locator('#detail-background img');
  const cover = page.locator('#detail-cover img');
  const focus = el => el.evaluate(node=>node===document.activeElement);
  const fit = () => page.evaluate(()=>document.documentElement.scrollWidth<=document.documentElement.clientWidth);
  const login = async path => {
    await page.goto(base+path);
    await page.locator('#login-username').fill(username);
    await page.locator('#login-password').fill(password);
    await page.getByRole('button',{name:'Sign in',exact:true}).click();
  };
  const select = async name => {await radio(name).focus();await page.keyboard.press('Space');assert.ok(await radio(name).isChecked());};
  const open = async () => {await detailsMenu.click();await menu.getByRole('menuitem',{name:'Change background',exact:true}).click();await dialog.waitFor();};
  const pref = async path => {
    const {sessionId}=await page.request.get(base+'/api/v1/auth/session').then(r=>r.json());
    const response=await page.request.get(base+path,{headers:{'X-Games-Session':sessionId}});
    assert.ok(response.ok());return response.json();
  };
  await login('/');
  await entry.press('Enter');await heading(title).waitFor();assert.ok(await focus(heading(title)));
  assert.ok(page.url().endsWith(route));
  await page.getByText('Lowtide Studio',{exact:true}).waitFor();
  assert.match(await page.locator('#detail-description').textContent(),/channel markers/);
  assert.equal(await page.locator('#detail-platforms').textContent(),'SNES, Game Boy Advance');
  assert.equal(await page.locator('#detail-releases time').getAttribute('datetime'),'1995-09-22');
  await cover.waitFor();await backdrop.waitFor();
  assert.equal(await backdrop.evaluate(img=>getComputedStyle(img.parentElement).opacity),'0.36');
  assert.ok(await backdrop.evaluate(img=>img.decode().then(()=>img.naturalWidth>0)));
  if (process.env.GAMES_DETAIL_SCREENSHOT) await page.screenshot({path:process.env.GAMES_DETAIL_SCREENSHOT,fullPage:true});
  const coverSrc=await cover.getAttribute('src');
  const autoSrc=await backdrop.getAttribute('src');
  await open();await radio('Japan').waitFor();await select('Japan');
  await button('Cancel').click();assert.ok(await focus(detailsMenu));
  assert.equal((await pref(backgroundPrefs)).selected,'automatic');assert.equal(await backdrop.getAttribute('src'),autoSrc);
  await open();await dialog.getByLabel('Custom image URL').fill(custom);await button('Add image').click();
  await select(/^Custom image/);await button('Save changes').click();await dialog.waitFor({state:'hidden'});
  await page.locator(`#detail-background img[src="${custom}"]`).waitFor();
  assert.equal(await cover.getAttribute('src'),coverSrc);assert.equal((await pref(coverPrefs)).selected,'automatic');
  assert.equal((await pref(backgroundPrefs)).selected,`url:${custom}`);
  await page.getByRole('button',{name:'Dismiss artwork message'}).click();assert.ok(await focus(detailsMenu));
  await back.click();await entry.waitFor();assert.ok(await focus(entry));
  await page.getByRole('link',{name:'Pocket Trail',exact:true}).click();
  await page.getByText('No description available.',{exact:true}).waitFor();
  assert.equal(await page.locator('#detail-platforms').textContent(),'Game Boy Advance');
  assert.notEqual(await backdrop.getAttribute('src'),custom);
  await back.click();
  await page.getByRole('link',{name:'Dense Notes',exact:true}).click();
  await heading('Dense Notes').waitFor();
  await page.getByText(fullDeveloper,{exact:true}).waitFor();
  assert.equal(await page.locator('#detail-releases time').count(),32);
  assert.equal(await page.locator('#detail-description').textContent(),'<'.repeat(8192));
  await stop();await start();
  await page.setViewportSize({width:360,height:700});
  await login(route);await heading(title).waitFor();
  await page.locator(`#detail-background img[src="${custom}"]`).waitFor();
  await detailsMenu.press('ArrowUp');await menu.waitFor();await page.keyboard.press('Enter');await dialog.waitFor();
  await radio(/^Custom image/).waitFor();assert.ok(await radio(/^Custom image/).isChecked());
  assert.ok(await fit());assert.ok(await dialog.evaluate(el=>el.scrollWidth<=el.clientWidth));
  await select('Automatic');await button('Save background').click();await dialog.waitFor({state:'hidden'});
  assert.equal((await pref(backgroundPrefs)).selected,'automatic');
  await backdrop.waitFor();assert.match(await backdrop.getAttribute('src'),/^blob:/);
  // Browser Back can leave a modal while a confirmed real write is still in flight.
  await detailsMenu.click();await menu.getByRole('menuitem',{name:'Change cover art'}).click();
  const coverDialog=page.getByRole('dialog',{name:'Change cover art'});
  await coverDialog.getByLabel('Custom image URL').fill(custom);
  await coverDialog.getByRole('button',{name:'Add image'}).click();
  await coverDialog.getByRole('radio',{name:/^Custom image/}).press('Space');
  const committed=Promise.withResolvers(), release=Promise.withResolvers();
  let pending;
  await page.route(`**${coverPrefs}`, request => pending=(async()=>{
    const response=await request.fetch();committed.resolve(response.status());
    await release.promise;await request.fulfill({response});
  })(),{times:1});
  try {
    // Give Back a library entry before opening the game's route again.
    await page.evaluate(()=>history.replaceState(null,'','#library'));
    await page.evaluate(hash=>history.pushState(null,'',hash),route.slice(1));
    await coverDialog.getByRole('button',{name:'Save changes'}).click();
    assert.equal(await Promise.race([committed.promise,sleep(3500).then(()=>assert.fail('No cover write reached the server'))]),200);
    await page.goBack();await entry.waitFor();
  } finally {release.resolve();await pending;}
  const savedThumb=page.locator(`#games img[src="${custom}"]`);
  await savedThumb.waitFor();
  await entry.click();await page.locator(`#detail-cover img[src="${custom}"]`).waitFor();
  await page.setViewportSize({width:1280,height:850});
  await backdrop.waitFor();
  const beforeIdentify = await backdrop.getAttribute('src');
  const matchPicker = page.getByRole('dialog',{name:'Identify',exact:true});
  const searchMatch = async () => {
    await detailsMenu.click();await menu.getByRole('menuitem',{name:'Identify',exact:true}).click();
    await matchPicker.getByRole('textbox',{name:'Search by title'}).fill('Moon America');
    await matchPicker.getByRole('button',{name:'Search',exact:true}).click();
    await matchPicker.getByRole('radio',{name:/Moon Harbor \(USA\)/}).check();
  };
  await searchMatch();assert.ok(await fit());
  await matchPicker.getByRole('button',{name:'Cancel',exact:true}).click();
  assert.ok(await focus(detailsMenu));
  assert.match(await page.locator('#detail-description').textContent(),/channel markers/);
  await searchMatch();
  const revalidate = async () => {
    const seen=Promise.withResolvers(), releaseCheck=Promise.withResolvers();
    await page.route('**/api/v1/auth/session', async route => {
      const response=await route.fetch();seen.resolve(response.status());
      await releaseCheck.promise;await route.fulfill({response});
    }, {times:1});
    try {
      await page.evaluate(() => window.dispatchEvent(new Event('focus')));
      assert.equal(await Promise.race([seen.promise,sleep(3500).then(()=>assert.fail('No session revalidation'))]),200);
      await matchPicker.waitFor({state:'hidden'});
      assert.equal(await page.locator('#private-shell').isVisible(),false);
    } finally {releaseCheck.resolve();}
    await page.locator('#private-shell').waitFor();
  };
  await revalidate();await matchPicker.waitFor();
  assert.equal(await matchPicker.getByRole('textbox',{name:'Search by title'}).inputValue(),'Moon America');
  assert.ok(await matchPicker.getByRole('radio',{name:/Moon Harbor \(USA\)/}).isChecked());
  const matchCommitted=Promise.withResolvers(), dropMatchReply=Promise.withResolvers();
  await page.route(`**${details}`, async route => {
    const response=await route.fetch();matchCommitted.resolve(response.status());
    await dropMatchReply.promise;await route.abort('failed');
  },{times:1});
  try {
    await matchPicker.getByRole('button',{name:'Use this match',exact:true}).click();
    assert.equal(await Promise.race([matchCommitted.promise,sleep(3500).then(()=>assert.fail('No match write reached the server'))]),200);
    await revalidate();
  } finally {dropMatchReply.resolve();}
  await page.getByText('North American release notes.',{exact:true}).waitFor();
  assert.equal(await page.locator('#detail-releases time').getAttribute('datetime'),'1996-02-16');
  assert.equal(await backdrop.getAttribute('src'),beforeIdentify);
  assert.equal(await cover.getAttribute('src'),custom);
  assert.ok(await focus(detailsMenu));
  assert.equal(await page.getByText(/Auto-identified|Selected manually/).count(),0);
  await detailsMenu.click();await menu.getByRole('menuitem',{name:'Identify',exact:true}).click();
  await matchPicker.getByRole('radio',{name:/Lowtide Studio/}).check();
  const {sessionId}=await page.request.get(base+'/api/v1/auth/session').then(r=>r.json());
  const headers={'X-Games-Request':'1','X-Games-Session':sessionId};
  const {matches}=await page.request.get(`${base}${details}/matches?q=Moon`,{headers}).then(r=>r.json());
  const originalID=matches.find(match=>match.title===title).id;
  assert.equal((await page.request.put(base+details,{headers,data:{matchId:originalID}})).status(),200);
  const savedMatches=join(accounts,'game-matches.json');
  const backup=join(accounts,'game-matches-backup.json');
  await rename(savedMatches,backup);
  try {
    await mkdir(savedMatches,{mode:0o700});
    const failed=Promise.withResolvers();
    await page.route(`**${details}`,async route=>{
      const response=await route.fetch();failed.resolve(response.status());await route.abort('failed');
    },{times:1});
    await matchPicker.getByRole('button',{name:'Use this match',exact:true}).click();
    assert.equal(await Promise.race([failed.promise,sleep(3500).then(()=>assert.fail('No blocked match write reached the server'))]),503);
    await matchPicker.getByText('Could not confirm the match was saved. Try again.',{exact:true}).waitFor();
    assert.equal(await page.locator('#detail-match').textContent(),'Moon Harbor (USA)');
    await matchPicker.getByRole('button',{name:'Cancel',exact:true}).click();
  } finally {
    await rm(savedMatches,{recursive:true,force:true});await rename(backup,savedMatches);
  }
  assert.equal((await page.request.put(base+details,{headers,data:{matchId:'harbor-usa'}})).status(),200);
  await page.reload();await page.getByText('North American release notes.',{exact:true}).waitFor();
  await back.click();
  await page.getByRole('link',{name:'Final Fantasy 1',exact:true}).click();
  await detailsMenu.click();await menu.getByRole('menuitem',{name:'Identify',exact:true}).click();
  await matchPicker.getByRole('textbox',{name:'Search by title'}).fill('final fantasy');
  await matchPicker.getByRole('button',{name:'Search',exact:true}).click();
  await matchPicker.getByText('4 matches',{exact:true}).waitFor();
  const fantasyTitles = await matchPicker.locator('#identify-options strong').allTextContents();
  assert.deepEqual(fantasyTitles.slice(0,2).sort(), ['Final Fantasy (1987)', 'Final Fantasy (1995)']);
  assert.equal(fantasyTitles[2], 'FINAL FANTASY ++ (2007)');
  const original = matchPicker.getByRole('radio',{name:/Final Fantasy \(1987\).*Square.*Famicom.*Japan/});
  await original.waitFor();
  assert.ok(await original.evaluate(radio => {
    const row = radio.closest('label').getBoundingClientRect();
    const scroll = radio.closest('.identify-body').getBoundingClientRect();
    return row.top >= scroll.top && row.bottom <= scroll.bottom;
  }), 'The 1987 result is visible without scrolling');
  assert.equal(await matchPicker.getByText('Exact title match',{exact:true}).count(),2);
  await matchPicker.getByRole('radio',{name:/Final Fantasy II.*No NES release date listed/}).waitFor();
  const wiiEurope = matchPicker.getByText('Wii · Europe (2010)',{exact:true});
  assert.equal(await wiiEurope.isVisible(),false);
  await matchPicker.locator('summary[aria-label="Other releases for Final Fantasy (1987)"]').press('Enter');
  assert.equal(await wiiEurope.isVisible(),true);
  assert.equal(await matchPicker.getByRole('radio',{checked:true}).count(),0);
  assert.equal(await matchPicker.getByRole('button',{name:'Use this match',exact:true}).isDisabled(),true);
  await original.check();
  await matchPicker.getByRole('button',{name:'Use this match',exact:true}).click();
  await matchPicker.waitFor({state:'hidden'});
  await page.locator('#detail-releases time[datetime="1987-12-18"]').waitFor();
  assert.equal(await page.locator('#detail-notice').isVisible(), false, 'Saving a match does not open a notification panel');
  await page.reload();
  await page.locator('#detail-releases time[datetime="1987-12-18"]').waitFor();
  await page.setViewportSize({width:360,height:700});
  await page.getByRole('link',{name:'Add games',exact:true}).click();
  await page.getByRole('button',{name:'Choose files',exact:true}).waitFor();
  await page.locator('#upload-files').setInputFiles(['Moon Harbor (Rev 1).sfc','New Trail.gba','Unknown.sfc'].map(name => ({name, mimeType:'application/octet-stream', buffer:Buffer.from(name)})));
  const rows = page.locator('#upload-rows li');
  await rows.filter({hasText:'New Trail.gba'}).getByText('New Trail',{exact:true}).last().waitFor();
  await rows.filter({hasText:'Unknown.sfc'}).getByText('No database match',{exact:true}).waitFor();
  await page.getByRole('button',{name:'Identify Moon Harbor (Rev 1)',exact:true}).click();
  await matchPicker.getByRole('textbox',{name:'Search by title'}).fill('Moon America');
  await matchPicker.getByRole('button',{name:'Search',exact:true}).click();
  await matchPicker.getByRole('radio',{name:/Moon Harbor \(USA\)/}).check();
  await matchPicker.getByRole('button',{name:'Use this match',exact:true}).click();
  await rows.getByText('Moon Harbor (USA)',{exact:true}).waitFor();
  await rows.getByText('North America (1996)',{exact:true}).waitFor();
  await page.getByRole('button',{name:'Upload 3 games',exact:true}).click();
  await heading('3 games added').waitFor();
  await page.getByRole('link',{name:'View library',exact:true}).click();
  await page.getByRole('link',{name:'New Trail',exact:true}).click();
  await page.getByText('Automatically populated trail notes.',{exact:true}).waitFor();
  await back.click();
  await page.getByRole('link',{name:'Moon Harbor (Rev 1)',exact:true}).click();
  await page.getByText('North American release notes.',{exact:true}).waitFor();
  await page.getByRole('button',{name:'Sign out'}).click();await heading('Sign in').waitFor();
  assert.equal(await page.locator('#game-detail-title').textContent(),'');
  assert.equal(await backdrop.count(),0);assert.deepEqual(errors,[]);
  console.log('Chromium PASS: dedicated details, real identify and upload, faded automatic background, independent account-backed artwork, restart, keyboard and phone layout.');
} finally {
  await browser?.close();
  if (processHandle?.exitCode===null && processHandle.signalCode===null) {const exit=once(processHandle,'exit');processHandle.kill();await exit;}
  await rm(root,{recursive:true,force:true});
}
