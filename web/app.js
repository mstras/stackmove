'use strict'
let S = null, form = null, err = '', shown = '', sceneKey = '', busy = false
const $ = q => document.querySelector(q)
const esc = s => String(s ?? '').replace(/[&<>"']/g, c => '&#' + c.charCodeAt(0) + ';')
const size = n => { if (n < 0) return 'measuring'; let u = 0; while (n >= 1000 && u < 5) { n /= 1000; u++ } return (u < 3 || n >= 100 ? Math.round(n) : n.toFixed(1)) + ' ' + ['B', 'KB', 'MB', 'GB', 'TB', 'PB'][u] }
const count = (n, w) => n + ' ' + w + (n === 1 ? '' : 's')
const ago = t => { const m = Math.round((Date.now() - new Date(t)) / 6e4); return m < 1 ? 'just now' : m < 60 ? count(m, 'minute') + ' ago' : m < 2880 ? count(Math.round(m / 60), 'hour') + ' ago' : count(Math.round(m / 1440), 'day') + ' ago' }
const zero = t => !t || t.startsWith('0001')
const picked = () => S.scan.stacks.filter(s => S.picked[s.name])
const running = k => S.job?.running && (!k || S.job.kind === k)
const blocked = () => (S.checks || []).some(c => c.level === 'block')

async function call(path, body) {
  const r = await fetch('/api/' + path, body === undefined ? {} : { method: 'POST', headers: { 'X-Stackmove': '1', 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
  let j; try { j = await r.json() } catch { j = { error: 'stackmove gave an answer this page didn’t understand. Reload the page.' } }
  if (r.status === 401) { locked(); throw 0 }
  if (!r.ok) throw Error(j.error)
  return j
}
async function act(path, body = {}) {
  if (busy) return
  busy = true; err = ''
  try { S = await call(path, body) } catch (e) { if (e) err = e.message === 'Failed to fetch' ? 'stackmove isn’t answering. Check that it’s still running on the old server.' : e.message; else return } finally { busy = false }
  draw(true)
}
function upload(file) {
  return new Promise(done => {
    const x = new XMLHttpRequest(), say = t => { const u = $('#up'); if (u) u.textContent = t }
    x.open('POST', '/api/upload?name=' + encodeURIComponent(file.name)); x.setRequestHeader('X-Stackmove', '1')
    busy = true; $('[data-do=open]').disabled = true
    x.upload.onprogress = e => say(`Sending the file, ${Math.floor(e.loaded * 100 / e.total)}% done. Keep this page open.`)
    x.onloadend = () => { busy = false; let j = {}; try { j = JSON.parse(x.responseText) } catch { } if (!j.file) err = j.error || 'The upload didn’t finish. Try again.'; draw(true); done(j.file || '') }
    x.send(file)
  })
}
let timer
async function poll() {
  clearTimeout(timer)
  try { if (!busy) { const n = await call('state'); if (!busy) { S = n; if (err.startsWith('stackmove isn’t')) { err = ''; draw(true) } else draw() } } } catch (e) {
    if (!e) return
    if (S && !err) { err = 'stackmove isn’t answering. Check that it’s still running on the old server.'; draw(true) }
  }
  timer = setTimeout(poll, running() ? 500 : 2500)
}
function locked() {
  clearTimeout(timer); $('#rail').innerHTML = ''; $('#scene').hidden = true
  $('#step').innerHTML = '<h1>Open the link from your terminal</h1><p>stackmove printed a private link when it started. Open that link to use this page. Each time stackmove starts, the link changes.</p>'
}

const view = () => {
  const j = S.job, t = S.task
  if (!t && !(j?.running)) return 'home'
  if (t === 'pack') return j?.running && j.kind === 'save' ? 'look' : j?.running && j.kind !== 'scan' ? 'packing' : S.pack ? 'packed' : S.scan && !running('scan') ? 'pack' : 'look'
  if (t === 'unpack') {
    if (j?.kind === 'rollback' && (j.running || j.error)) return 'rollback'
    if (!S.opened) return 'open'
    if (running('unpack') || running('check')) return running('check') ? 'choose' : 'unpack'
    if (j?.error && j.kind === 'unpack' && S.phase !== 'done') return 'unpack'
    if (running('retry')) return 'done'
    return { copy: 'unpack' }[S.phase] || S.phase
  }
  if (t === 'declutter') return S.looked && !running('junk') ? 'declutter' : 'looking'
  if (t === 'storage') {
    if (running('scan') || !S.scan) return 'look'
    if (S.shift || (running() && ['shift', 'unshift', 'tidy'].includes(j.kind)) || (j?.kind === 'shift' && j.error)) return 'shift'
    if (running('connect') || (j?.kind === 'connect' && j.error)) return 'connect'
    if (S.phase === 'send' || S.phase === 'connect') return S.phase
    return 'storage'
  }
  if (!S.scan) return 'look'
  if (j?.running || j?.error) {
    const v = { scan: 'look', connect: 'connect', check: 'choose', copy: 'copy', switch: 'switch', retry: 'done', rollback: 'rollback', save: 'look' }[j.kind]
    if (j.kind === 'switch' && S.phase === 'done' && !j.running) return 'done'
    if (j.kind === 'connect' && S.phase === 'look') return 'connect'
    return v
  }
  return S.phase
}
const FLOW = {
  move: [['look', 'Look'], ['connect', 'Connect'], ['choose', 'Choose'], ['copy', 'Copy'], ['switch', 'Switch']],
  pack: [['look', 'Look'], ['pack', 'Choose'], ['packing', 'Pack']],
  unpack: [['open', 'Open'], ['choose', 'Choose'], ['unpack', 'Unpack']]
}
let local = '' // lets "Next" open the connect page before the server knows an address

function draw(force) {
  if (!S) return
  if (local && S.phase !== 'look') local = ''
  let v = local && !running('scan') ? local : view()
  if (S.task === 'storage' && v === 'connect' && !local && !S.target && !S.job?.error) v = 'storage'
  $('#demo').hidden = !S.demo
  rail(v); scene()
  const key = JSON.stringify([v, err, S.job, S.scan?.issues, S.groups, S.target, S.checks, S.copied, S.where, S.closed, S.record, S.picked, S.task, S.pack, S.opened, S.shift, S.sent, S.paused, S.scan?.stores, S.junk, S.cleared, S.looked, S.saved])
  if (!force && key === shown) return
  const typing = document.activeElement?.closest?.('#step') && document.activeElement.matches('input,select')
  if (!force && typing && !running()) return
  const same = JSON.parse(shown || '[""]')[0] === v
  shown = key
  const id = document.activeElement?.id
  $('#step').innerHTML = PAGES[v]() + (err ? `<div class="msg" role="alert"><p>${esc(err)}</p></div>` : '')
  if (id && same) document.getElementById(id)?.focus()
  if (!same) { const h = $('#step h1'); h.tabIndex = -1; if (shown.length && document.body.dataset.ready) h.focus({ preventScroll: true }); $('#live').textContent = h.textContent }
  document.body.dataset.ready = 1
}
function rail(v) {
  const STEPS = FLOW[S.task] || []
  $('#home').hidden = v === 'home'
  const at = v === 'done' || v === 'rollback' || v === 'packed' ? 9 : STEPS.findIndex(s => s[0] === v)
  const lock = S.record || running() || S.closed || S.task === 'pack'
  const h = STEPS.map(([k, n], i) => {
    const c = i === at ? 'on' : i < at ? 'done' : ''
    return `<li>${i < at && !lock ? `<button class="${c}" data-go="${k}">${n}</button>` : `<span class="${c}"${i === at ? ' aria-current="step"' : ''}>${n}</span>`}</li>`
  }).join('')
  if ($('#rail').dataset.h !== h) { $('#rail').innerHTML = h; $('#rail').dataset.h = h }
}
function scene() {
  const el = $('#scene')
  const v0 = view(), T = S.task
  if (!S.scan || T === 'storage' || T === '') { el.hidden = true; sceneKey = ''; return }
  const pick = form?.picked && (v0 === 'choose' || v0 === 'pack') ? form.picked : S.picked
  const old = [], fresh = []
  for (const s of S.scan.stacks) {
    const w = S.where[s.name]?.state || 'old', p = pick[s.name]
    const right = w === 'new' || (w === 'failed' && S.phase === 'done') || (T === 'pack' && w === 'copied')
    const c = !p ? 'stay' : w === 'failed' ? 'bad' : w === 'copying' || w === 'moving' ? 'busy' : w === 'copied' ? 'ready' : ''
    const said = !p ? ', staying here' : { copying: ', copying', moving: ', moving', copied: ', copied', failed: ', needs attention' }[w] || '';
    (right ? fresh : old).push(`<span class="box ${c}" style="view-transition-name:b-${s.name.replace(/[^\w-]/g, '_')}">${esc(s.name)}<span class="sr">${said}</span></span>`)
  }
  const t = S.target
  const L = T === 'unpack' ? ['Packed file', esc(S.opened?.file.split('/').pop())] : [esc(S.scan.host), (T === 'pack' ? 'This server, ' : 'Old server, ') + esc(S.scan.ip || S.scan.os)]
  const R = T === 'unpack' ? [esc(t?.name), 'This server'] : T === 'pack' ? ['One file', S.pack ? esc(size(S.pack.size)) : 'Nothing packed yet'] : t?.name ? [esc(t.name), 'New server, ' + esc(t.host)] : ['Your new server', 'Not connected yet']
  const h = `<div class="room"><b>${L[0]}</b><small>${L[1]}</small><div class="shelf">${old.join('') || `<p class="empty">${T === 'pack' ? 'Everything is packed.' : T === 'unpack' ? 'Everything is out.' : 'Everything has moved out.'}</p>`}</div></div>
<div class="room"><b>${R[0]}</b><small>${R[1]}</small><div class="shelf">${fresh.join('')}</div></div>`
  if (h === sceneKey) return
  const moved = sceneKey && fresh.length !== el.dataset.n * 1 && document.startViewTransition && !matchMedia('(prefers-reduced-motion:reduce)').matches
  sceneKey = h
  const put = () => { el.innerHTML = h; el.dataset.n = fresh.length; el.hidden = false }
  if (moved) { const v = document.startViewTransition(put); v.ready.catch(() => {}); v.finished.catch(() => {}) } else put()
}

const issues = l => l.length ? `<ul class="list warn">${l.map(i => `<li class="${i.level}"><b>${i.stack ? esc(i.stack) + ': ' + esc(/^(Its?|Some) /.test(i.title) ? i.title[0].toLowerCase() + i.title.slice(1) : i.title) : esc(i.title)}</b><span class="soft">${esc(i.fix)}</span>${i.action === 'save' ? `<button style="margin-top:10px" data-save="${esc(i.stack)}">Save its settings</button>` : ''}</li>`).join('')}</ul>` : ''
const progress = () => {
  const j = S.job, on = j.steps.find(s => s.state === 'doing')
  return (j.running ? `<div class="bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${Math.round(j.pct)}" aria-label="${esc(on?.name)}"><i style="width:${j.pct}%"></i></div><div class="now"><span>${esc(j.now)}</span><span>${j.rate ? esc(j.rate.replace(/([\d.]+)([kMG]?B)/, '$1 $2')) : ''}</span></div>` : '') +
    `<ol class="steps">${j.steps.map(s => `<li class="${s.state}">${esc(s.name)}${s.detail ? `<small>${esc(s.detail)}</small>` : ''}</li>`).join('')}</ol>` +
    (j.notes || []).map(n => `<div class="msg note"><p>${esc(n)}</p></div>`).join('') +
    (j.error ? `<div class="msg" role="alert"><p>${esc(j.error)}</p></div>` : '')
}
const stop = '<div class="act"><button data-do="cancel">Stop</button></div>'

const failed = bad => bad.length ? `<ul class="list">${bad.map(s => `<li class="block"><b>${esc(s.name)}</b><span class="soft" style="margin-bottom:10px">${esc(S.where[s.name]?.note || 'It hasn’t been started yet.')}</span><button data-retry="${esc(s.name)}">Start it again</button></li>`).join('')}</ul>` : ''
const picker = () => `<div class="pick">${S.scan.stacks.map((s, i) => `<label class="${s.movable ? '' : 'no'}"><input type="checkbox" id="p${i}" data-pick="${esc(s.name)}" ${form.picked[s.name] ? 'checked' : ''} ${s.movable ? '' : 'disabled'}>${esc(s.name)}</label>`).join('')}</div>`
const jobError = k => S.job?.kind === k && S.job.error && !err ? `<div class="msg" role="alert"><p>${esc(S.job.error)}</p></div>` : ''
const where = p => { const d = (S.scan.disks || []).find(d => d.mount === p); return d ? `${size(d.free)} free` : '' }
const store = p => S.scan.stores.find(s => s.path === p)
const base = p => p.split('/').filter(Boolean).pop()

const PAGES = {
  home() {
    const c = (t, h, d) => `<button class="card" data-begin="${t}"><b>${h}</b><span>${d}</span></button>`
    return `<div class="hello"><div><h1>What are you moving?</h1><p>Your Docker Compose stacks, with all of their data. Nothing changes until you say so.</p></div><img src="/icon.svg" alt="" width="190" height="190"></div>
<div class="cards">${c('move', 'Move to a new server', 'Both servers are on. Your apps keep running while the data copies, and you can go back.')}
${c('pack', 'Pack into one file', 'Put everything in a single file, to carry on a USB drive or keep as a backup.')}
${c('unpack', 'Unpack a file here', 'This is the new server, and you have a file that stackmove packed.')}
${c('storage', 'Move storage', 'Put a volume or folder on a bigger drive, or copy it to another server.')}
${c('declutter', 'Clear out what you don’t use', 'Find old images, volumes and folders, and pick what to delete. Good to do before a move.')}</div>`
  },
  pack() {
    if (!form?.picked) form = { ...form, picked: { ...S.picked } }
    const n = Object.values(form.picked).filter(Boolean).length
    const use = S.groups.reduce((a, g) => a < 0 || g.size < 0 ? -1 : a + g.size, 0)
    return `<h1>Pack into one file</h1><p>${use < 0 ? 'Your data is being measured.' : `All of your stacks together have ${size(use)} of data.`} Each app is off only while its own data is packed.</p>
${S.saved ? `<div class="msg good"><p>Saved ${esc(S.saved.stack)}’s settings in ${esc(S.saved.file)}.</p></div>` : ''}${jobError('save')}
${picker()}
<h2>Where to save it</h2><div class="field"><label for="folder">Folder on this server</label><input type="text" class="path" id="folder" data-f="folder" spellcheck="false" autocapitalize="off" placeholder="/media/usb" value="${esc(form.folder ?? '')}"><p class="soft">Leave it empty to use this server’s main drive. You can download the file to your computer afterwards.</p></div>
<div class="field"><label for="pw">Password</label><input type="password" id="pw" data-f="password" autocomplete="new-password" value="${esc(form.password ?? '')}"><p class="soft">Recommended, because the file contains your apps’ passwords. There’s no way in without it, so write it down.</p></div>
<label class="check"><input type="checkbox" id="images" data-f="images" ${form.images === false ? '' : 'checked'}><span><b>Include the apps</b><span class="soft">The new server won’t need to download them. The file is bigger.</span></span></label>
<label class="check"><input type="checkbox" id="compress" data-f="compress" ${form.compress === false ? '' : 'checked'}><span><b>Compress it</b><span class="soft">Turn this off if it’s mostly photos, music or video, which don’t get smaller.</span></span></label>
<label class="check"><input type="checkbox" id="off" data-f="off" ${form.off ? 'checked' : ''}><span><b>Leave the apps off afterwards</b><span class="soft">Choose this if you’re moving for good, so nothing changes here after it’s packed.</span></span></label>
${jobError('pack')}
<div class="act"><button class="go" data-do="pack" ${n ? '' : 'disabled'}>Pack ${count(n, 'stack')}</button></div>
${S.scan.issues.length ? `<h2>Worth knowing first</h2>${issues(S.scan.issues)}` : ''}`
  },
  looking() { return `<h1>${running() ? 'Looking for things you don’t use' : 'That didn’t finish'}</h1><p>This only reads. Nothing is changed.</p>${S.job ? progress() : ''}${running() ? stop : '<div class="act"><button class="go" data-do="scan">Look again</button></div>'}` },
  declutter() {
    if (running('clear')) return `<h1>Clearing out</h1>${progress()}${stop}`
    const f = form = { junk: {}, ...form }, l = S.junk || [], on = l.filter(x => f.junk[x.id]), c = S.cleared
    const part = (t, d, ks, all) => { const g = l.filter(x => ks.includes(x.kind)); return g.length ? `<div class="split"><h2>${t}</h2>${all ? `<button data-all="${ks}">${g.every(x => f.junk[x.id]) ? 'Untick all' : 'Tick all'}</button>` : ''}</div><p class="soft">${d}</p><ul class="list stores">${g.map(x => `<li><label><input type="checkbox" id="j${l.indexOf(x)}" data-junk="${esc(x.id)}" ${f.junk[x.id] ? 'checked' : ''}><span class="nm">${x.kind === 'folder' || x.kind === 'volume' ? `<span class="path">${esc(x.name)}</span>` : esc(x.name)}<span class="soft">${esc(x.note || '')}</span></span><span class="sz"><b>${size(x.size)}</b></span></label></li>`).join('')}</ul>` : '' }
    return `<h1>${l.length ? 'Clear out what you don’t use' : 'Nothing to clear out'}</h1><p>${l.length ? 'No container uses these, running or stopped. Nothing is ticked for you.' : 'Everything on this server is used by a container.'}</p>
${c ? `<div class="msg ${c.kept?.length ? 'note' : 'good'}"><p>${count(c.count, 'item')} deleted, and ${size(c.freed)} freed.${c.kept?.length ? '\nKept:\n' + esc(c.kept.join('\n')) : ''}</p></div>` : ''}${jobError('clear')}
${part('Folders and volumes', 'These can hold data you want. Once deleted, they’re gone, so open them first if you’re not sure.', ['folder', 'volume'])}
${part('Images', 'These are the apps themselves, without your data. Docker downloads them again if you need them, unless you built them yourself.', ['image', 'cache'], true)}
${l.length ? `<div class="act"><button class="${on.some(x => x.kind === 'folder' || x.kind === 'volume') ? 'risk' : 'go'}" data-ask="clear" ${on.length ? '' : 'disabled'}>Delete${on.length ? ' ' + count(on.length, 'item') : ''}</button><span class="soft">${on.length ? 'About ' + size(on.reduce((a, x) => a + x.size, 0)) : 'Nothing picked yet'}</span></div>` : ''}`
  },
  packing() { return `<h1>${S.job.kind === 'resume' ? 'Starting your apps' : 'Packing'}</h1><p>You can close this page and come back.</p>${progress()}${S.job.kind === 'pack' ? stop : ''}` },
  packed() {
    const p = S.pack
    return `<h1>Packed and checked</h1><p>${p.off ? 'Your apps are off on this server.' : 'Your apps are running here as before.'} The file is ${size(p.size)}${p.locked ? ' and locked with your password' : ''}.</p>
<div class="cmd"><code id="file">${esc(p.file)}</code><button data-copy="file">Copy</button></div>
${jobError('resume')}
<div class="act"><a class="btn go" href="/api/file" download>Download it</a>${p.off ? '<button data-do="resume">Start the apps here again</button>' : ''}</div>
<h2>On the new server</h2>
<ol class="nums" style="margin-top:14px"><li><b>Copy the file there</b><span class="soft">A USB drive or any file transfer works.</span></li><li><b>Run stackmove there and choose “Unpack a file here”</b></li>${p.off ? '' : `<li><b>Turn these apps off here before you use them there</b><span class="soft">Otherwise two copies run at once, and changes made here after packing don’t carry over.</span></li>`}</ol>
${p.locked ? '' : '<div class="msg note"><p>This file isn’t locked. Anyone who has it can read your apps’ passwords and data.</p></div>'}`
  },
  open() {
    if (running('open')) return `<h1>Opening the file</h1>${progress()}`
    return `<h1>Unpack a file here</h1><p>This server needs Docker and rsync. Nothing is changed yet.</p>
<div class="field"><label for="ofile">Where the file is on this server</label><input type="text" class="path" id="ofile" data-f="file" spellcheck="false" autocapitalize="off" placeholder="/media/usb/homelab-2026-12-26-1610.tar.gz" value="${esc(form?.file ?? '')}"></div>
<div class="field"><label for="opick">Or send it from this device</label><input type="file" id="opick"><p class="soft" id="up" role="status">Best for smaller files. For big ones, use a USB drive.</p></div>
<div class="field"><label for="opw">Password, if it has one</label><input type="password" id="opw" data-f="password" autocomplete="off" value="${esc(form?.password ?? '')}"></div>
${jobError('open')}
<div class="act"><button class="go" data-do="open">Open the file</button></div>`
  },
  unpack() {
    if (running('unpack')) return `<h1>Unpacking</h1><p>You can close this page and come back.</p>${progress()}${stop}`
    const bad = S.job?.kind === 'unpack' && S.job.error, n = picked().length
    return `<h1>${bad ? 'Unpacking didn’t finish' : 'Ready to unpack'}</h1><p>${bad ? 'You can try again. It starts over and replaces what it unpacked before.' : `Everything fits. ${count(n, 'stack')} will be unpacked and started on this server.`}</p>${bad ? progress() : ''}
${!bad && S.checks?.length ? `<h2>Worth knowing first</h2>${issues(S.checks)}` : ''}
<div class="msg note"><p>Make sure these apps are off on ${esc(S.scan.host)} first. Two copies running at once can clash, especially tunnels and anything that reads your email.</p></div>
<div class="act"><button class="go" data-do="unpack">${bad ? 'Try again' : `Unpack ${count(n, 'stack')}`}</button></div>`
  },
  storage() {
    const f = form = { items: {}, ...form }, l = S.scan.stores, on = l.filter(x => f.items[x.path])
    const one = on.length === 1 ? on[0] : null
    if (one && f.for !== one.path) { f.for = one.path; const d = S.scan.disks.filter(d => d.mount !== one.disk).sort((a, b) => b.free - a.free)[0]; f.disk = d?.mount || one.disk; f.dest = (f.disk === '/' ? '/srv' : f.disk) + '/' + base(one.path) }
    return `<h1>Move storage</h1><p>Pick one to move it to another drive on this server, or several to copy them to another server.</p>
${S.sent ? `<div class="msg good"><p>${count(S.sent.items.length, 'item')} copied to ${esc(S.sent.host)}, and both copies match. The originals are still here.</p></div>` : ''}
<ul class="list stores">${l.map((x, i) => `<li><label><input type="checkbox" id="t${i}" data-item="${esc(x.path)}" ${f.items[x.path] ? 'checked' : ''}><span class="nm"><span class="path">${esc(x.path)}</span><span class="soft">${x.kind === 'volume' ? 'Docker volume' : 'Folder'}, ${x.stacks?.length ? 'used by ' + esc(x.stacks.join(', ')) : 'not used by any app'}</span></span><span class="sz"><b>${size(x.size)}</b><span class="soft">on ${esc(x.disk)}</span></span></label></li>`).join('')}</ul>
<div class="dock">${!on.length ? '<p class="soft">Nothing picked yet.</p>' : `
${one ? `<h2>Move it to another drive</h2>${one.why ? `<p class="soft">${esc(one.why)}</p>` : `<div class="pair two"><label for="disk">Drive<select id="disk" data-f="disk">${S.scan.disks.map(d => `<option value="${esc(d.mount)}" ${d.mount === f.disk ? 'selected' : ''}>${esc(d.mount)}, ${size(d.free)} free</option>`).join('')}</select></label><label for="dest">New folder<input type="text" class="path" id="dest" data-f="dest" spellcheck="false" autocapitalize="off" value="${esc(f.dest)}"></label></div>
${one.kind === 'folder' ? '<p class="soft" style="margin-top:10px">Your compose file on this server is updated to match. The original is kept next to it.</p>' : '<p class="soft" style="margin-top:10px">The volume keeps its name, so your compose file doesn’t change.</p>'}
${jobError('shift')}<div class="act"><button class="go" data-do="shift">Move ${size(one.size)} to ${esc(f.disk)}</button></div>`}` : ''}
<h2>${one ? 'Or copy it to another server' : `Copy ${count(on.length, 'item')} to another server`}</h2><p class="soft">Only the data is copied, not the apps. The originals stay here.</p>
<div class="act" style="margin-top:12px"><button ${one ? '' : 'class="go"'} data-do="to-server">${S.target?.ready ? 'Copy to ' + esc(S.target.name) : 'Connect the other server'}</button></div>`}</div>`
  },
  send() {
    if (running('send')) return `<h1>Copying to ${esc(S.target.name)}</h1><p>You can close this page and come back.</p>${progress()}${stop}`
    const items = Object.entries(form?.items || {}).filter(x => x[1]).map(x => x[0])
    if (S.sent || !items.length) return PAGES.storage()
    const bad = S.job?.kind === 'send' && S.job.error
    const who = [...new Set(items.flatMap(p => store(p)?.stacks || []))]
    return `<h1>${bad ? 'The copy didn’t finish' : `Copy to ${esc(S.target.name)}`}</h1><p>${who.length ? `${esc(who.join(', '))} will be off for a moment at the end, so the copy is exact, and then start again here.` : 'No app uses these, so nothing has to stop.'}</p>
<ul class="list">${items.map(p => `<li><span class="path">${esc(p)}</span><span class="soft">${size(store(p)?.size ?? 0)}, to the same ${store(p)?.kind === 'volume' ? 'volume name' : 'folder'} there</span></li>`).join('')}</ul>
${bad ? progress() : ''}<div class="act"><button class="go" data-do="send">${bad ? 'Try again' : 'Start copying'}</button><button data-do="unpick">Pick something else</button></div>`
  },
  shift() {
    const x = S.shift, j = S.job
    if (j?.running) return `<h1>${{ shift: 'Moving ' + (x ? esc(base(x.path)) : 'storage'), unshift: 'Putting it back', tidy: 'Tidying up' }[j.kind] || 'Working'}</h1><p>You can close this page and come back.</p>${progress()}${j.kind === 'shift' ? stop : ''}`
    if (!x) return `<h1>It wasn’t moved</h1>${progress()}<div class="act"><button class="go" data-do="scan">Back to the list</button></div>`
    if (x.stage !== 'done') return `<h1>This move was interrupted</h1><p>stackmove can put everything back the way it was.</p>${j ? progress() : ''}<div class="act"><button class="go" data-do="unshift">Put it back</button></div>`
    const who = x.stacks?.length ? esc(x.stacks.join(', ')) : ''
    return `<h1>Moved. The old copy is still there.</h1><p>${who ? `${who} ${x.stacks.length > 1 ? 'are' : 'is'} running from <span class="path">${esc(x.dest)}</span>. Open ${x.stacks.length > 1 ? 'them' : 'it'} and look for something recent` : `It’s now in <span class="path">${esc(x.dest)}</span>. Have a look`} before you delete the old copy.</p>
<p>The old copy uses ${size(x.size)} on <span class="path">${esc(x.old)}</span>.</p>${jobError('tidy')}
<div class="act"><button class="risk" data-ask="tidy">Delete the old copy</button><button data-do="keep">Keep it for now</button></div>`
  },
  look() {
    if (running('scan') || running('save') || !S.scan) return `<h1>${running('save') ? 'Saving settings' : S.job?.running ? 'Looking at this server' : 'The scan didn’t finish'}</h1><p>${running('save') ? 'Then stackmove scans again.' : 'This only reads. Nothing is changed.'}</p>${S.job ? progress() : ''}${S.job?.running ? '' : '<div class="act"><button class="go" data-do="scan">Scan again</button></div>'}`
    const n = S.scan.stacks.length, can = S.scan.stacks.filter(s => s.movable).length, tot = S.groups.reduce((a, g) => a < 0 || g.size < 0 ? -1 : a + g.size, 0)
    if (!n) return `<h1>There are no Compose stacks here</h1><p>stackmove moves apps that were started with Docker Compose. Run it on the server your apps are on now.</p><div class="act"><button data-do="scan">Scan again</button></div>`
    return `<h1>${can === n ? `All ${count(n, 'stack')} can move` : `${can} of ${n} stacks can move`}</h1><p>${tot < 0 ? 'Their data is being measured' : `They have ${size(tot)} of data`}, found in ${count(S.groups.length, 'place')}. You can pick what goes, and where, in a moment.</p>
${S.saved ? `<div class="msg good"><p>Saved ${esc(S.saved.stack)}’s settings in ${esc(S.saved.file)}.</p></div>` : ''}${jobError('save')}
<div class="act"><button class="go" data-do="next-connect">Connect the new server</button><button data-do="scan">Scan again</button></div>
${S.scan.issues.length ? `<h2>Worth knowing first</h2>${issues(S.scan.issues)}` : ''}`
  },
  connect() {
    const t = S.target, bad = t?.problems || []
    if (running('connect')) return `<h1>Connecting to the new server</h1>${progress()}${stop}`
    return `<h1>Connect the new server</h1><p>It needs Docker, and to be switched on and on your network.</p>
<ol class="nums"><li><b>Run this on the new server</b><div class="cmd"><code id="setup">${esc(S.setup)}</code><button data-copy="setup">Copy</button></div><p class="soft" style="margin:8px 0 0">It lets this server sign in there, using a key made only for this move.</p></li>
<li><b>Enter its address</b><div class="pair"><label for="host">Address<input type="text" id="host" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="192.168.1.50" value="${esc(form?.host ?? t?.host ?? '')}"></label><label for="port">SSH port<input type="number" id="port" min="1" max="65535" value="${esc(form?.port ?? t?.port ?? 22)}"></label></div></li></ol>
${S.job?.kind === 'connect' && S.job.error && !err ? `<div class="msg" role="alert"><p>${esc(S.job.error)}</p></div>` : ''}
${bad.length ? `<h2>${esc(t.name)} needs a little setup</h2><ul class="list">${bad.map((p, i) => `<li class="block"><b>${esc(p.title)}</b>${/^(sudo|curl) /.test(p.fix) ? `<div class="cmd" style="margin-top:8px"><code id="fix${i}">${esc(p.fix)}</code><button data-copy="fix${i}">Copy</button></div>` : `<span class="soft">${esc(p.fix)}</span>`}</li>`).join('')}</ul>` : ''}
<div class="act" style="margin-top:6px"><button class="go" data-do="connect">${bad.length ? 'Check again' : 'Connect'}</button></div>`
  },
  choose() {
    if (running('check')) return `<h1>Checking there’s room</h1>${progress()}${stop}`
    if (!form?.picked) form = { ...form, picked: { ...S.picked }, map: { ...S.map }, skip: { ...S.skip } }
    const n = Object.values(form.picked).filter(Boolean).length
    const rows = S.groups.filter(g => g.kind !== 'volume'), vol = S.groups.find(g => g.kind === 'volume')
    return `<h1>Choose what moves</h1><p>Everything that can move is ticked. Leave it like this to move the lot.</p>
${picker()}
<h2>Where it goes on ${S.task === 'unpack' ? 'this' : 'the new'} server</h2><p>Keep the same folders, or type a new one to rename it. Your compose files are updated to match.</p>
<ul class="list">${rows.map((g, i) => `<li><div class="dest"><div><span class="path">${esc(g.path)}</span><span class="soft">${g.places.length > 1 ? count(g.places.length, 'folder') + ', ' : ''}${size(g.size)}</span></div>
<input type="text" id="d${i}" class="path" spellcheck="false" autocapitalize="off" data-dest="${esc(g.path)}" aria-label="New folder for ${esc(g.path)}" value="${esc(form.map[g.path] || g.path)}">
<select id="s${i}" data-skip="${esc(g.path)}" aria-label="What to do with ${esc(g.path)}"><option value="">${S.task === 'unpack' ? 'Unpack it' : 'Copy it'}</option><option value="1" ${form.skip[g.path] ? 'selected' : ''}>It’s already there</option></select></div></li>`).join('')}
${vol ? `<li><b>${count(vol.places.length, 'Docker volume')}</b><span class="soft">${size(vol.size)}. These keep their names.</span></li>` : ''}</ul>
<p class="soft" style="margin-top:12px">Choose “It’s already there” for a drive you’re moving across yourself, or network storage both servers use.</p>
${S.job?.kind === 'check' && S.job.error ? `<div class="msg" role="alert"><p>${esc(S.job.error)}</p></div>` : ''}
${blocked() ? `<h2>Fix these first</h2>${issues(S.checks)}` : ''}
<div class="act"><button class="go" data-do="plan" ${n ? '' : 'disabled'}>${blocked() ? 'Check again' : 'Check it fits'}</button><span class="soft">${count(n, 'stack')} selected</span></div>`
  },
  copy() {
    if (running('copy')) return `<h1>Copying your data</h1><p>Your apps are still running. You can close this page and come back.</p>${progress()}${stop}`
    const again = S.job?.kind === 'copy' && S.job.error
    return `<h1>${again ? 'The copy didn’t finish' : 'Ready to copy'}</h1><p>${again ? 'What’s already copied is kept, so starting again picks up where it left off.' : 'Everything fits. This is the long part, and your apps keep running the whole time.'}</p>${again ? progress() : ''}
${!again && S.checks?.length ? `<h2>Worth knowing first</h2>${issues(S.checks)}` : ''}
<div class="act"><button class="go" data-do="copy">${again ? 'Continue copying' : 'Start copying'}</button></div>`
  },
  switch() {
    if (running('switch')) return `<h1>${S.phase === 'done' ? 'Starting your apps on the new server' : S.record ? 'Your apps are off while the last changes copy' : 'Getting ready to switch'}</h1><p>You can close this page. The move carries on without it.</p>${progress()}${stop}`
    if (S.job?.kind === 'switch' && S.job.error) return `<h1>The switch stopped</h1><p>${S.record ? 'Some or all of your apps are off right now. Try again, or start them here as they were.' : 'Nothing was stopped, and your apps are still running here.'}</p>${progress()}
<div class="act"><button class="go" data-do="switch">Try again</button>${S.record ? '<button class="risk" data-ask="rollback">Go back to the old server</button>' : ''}</div>`
    const n = picked().length
    return `<h1>Copied. Switch over when it suits you.</h1><p>Your apps are still running on ${esc(S.scan.host)}. Pick a quiet moment, because switching turns them off for a short while.</p>
<ol class="nums"><li><b>Your apps stop on ${esc(S.scan.host)}</b><span class="soft">Databases are backed up first.</span></li><li><b>The last changes copy across</b><span class="soft">Only what changed since the last copy, so this is much quicker.</span></li><li><b>Your apps start on ${esc(S.target.name)}</b><span class="soft">Same versions, same settings, checked one by one.</span></li></ol>
<p>Nothing is deleted from ${esc(S.scan.host)}, so you can go back.</p>
<div class="act"><button class="go" data-ask="switch">Switch ${count(n, 'stack')} over</button><button data-do="copy">Copy again first</button><span class="soft">Last copied ${ago(S.copied)}</span></div>`
  },
  rollback() {
    if (S.task === 'unpack') return `<h1>${S.job.running ? 'Removing the apps' : 'The apps weren’t all removed'}</h1>${progress()}${S.job.running ? '' : '<div class="act"><button class="go" data-ask="rollback">Try again</button></div>'}`
    if (S.job.running) return `<h1>Going back to ${esc(S.scan.host)}</h1>${progress()}`
    return `<h1>Going back didn’t finish</h1>${progress()}<div class="act"><button class="go" data-ask="rollback">Try again</button></div>`
  },
  done() {
    if (running('retry')) return `<h1>Starting it again</h1>${progress()}`
    const p = picked(), bad = p.filter(s => S.where[s.name]?.state !== 'new'), old = esc(S.scan.host), nw = esc(S.target.name)
    if (S.task === 'unpack') {
      if (S.closed) return `<h1>All unpacked</h1><p>Keep the packed file until you’ve had working backups on ${nw} for a couple of weeks.</p>`
      return `<h1>${bad.length ? `${p.length - bad.length} of ${p.length} stacks are running` : `Your apps are running on ${nw}`}</h1><p>${bad.length ? 'The rest need a look.' : `All ${count(p.length, 'stack')} started and passed their checks, and the file wasn’t damaged.`}</p>
${failed(bad)}<h2>Before you finish</h2><ol class="nums" style="margin-top:14px"><li><b>Open a few apps and look for something recent</b></li><li><b>Keep the same apps off on ${old}</b></li>${S.scan.ip ? `<li><b>Give ${nw} the old address, ${esc(S.scan.ip)}</b><span class="soft">Then links, bookmarks and tunnels keep working. You can also do this later.</span></li>` : ''}<li><b>Set up backups on ${nw}</b></li></ol>
<div class="act"><button class="go" data-do="finish">Finish</button><button class="risk" data-ask="rollback">Remove these apps again</button></div>`
    }
    if (S.closed) return `<h1>All moved</h1><p>stackmove can no longer sign in to ${nw}. Your data on ${old} is still there, so keep it until you’ve had working backups on ${nw} for a couple of weeks.</p>`
    const notes = S.job?.kind === 'switch' ? (S.job.notes || []).filter(n => !/didn't start$/.test(n)) : []
    return `<h1>${bad.length ? `${p.length - bad.length} of ${p.length} stacks are running on ${nw}` : `Your apps are running on ${nw}`}</h1>
<p>${bad.length ? 'The rest need a look. Everything else is already working.' : `All ${count(p.length, 'stack')} started and passed their checks, and the data matched on both servers.`}</p>
${failed(bad)}
${notes.map(n => `<div class="msg note"><p>${esc(n)}</p></div>`).join('')}
<h2>Before you finish</h2>
<ol class="nums" style="margin-top:14px"><li><b>Open a few apps and look for something recent</b><span class="soft">Use the new server’s address, ${esc(S.target.host)}.</span></li>
${S.scan.ip ? `<li><b>Give ${nw} the old address, ${esc(S.scan.ip)}</b><span class="soft">Turn ${old} off or change its address first. Then links, bookmarks and tunnels keep working. You can also change it later.</span></li>` : ''}
<li><b>Set up backups on ${nw}</b><span class="soft">${S.backups ? `Until then, copies of your databases are on ${old} in <span class="path">${esc(S.backups)}</span>.` : `Until then, ${old} still has your data as it was.`}</span></li></ol>
<div class="act"><button class="go" data-ask="finish">Finish the move</button><button class="risk" data-ask="rollback">Go back to the old server</button></div>`
  }
}

const ASK = {
  switch: () => [`Switch over now?`, `Your apps will be off until they start on ${esc(S.target.name)}.`, 'Switch over', 'go'],
  save: () => { const s = S.scan.stacks.find(x => x.name === askArg); return [`Save ${esc(askArg)}’s settings?`, `stackmove reads ${s.missing.length > 1 ? 'these' : 'this'} from the running app and writes ${s.missing.length > 1 ? 'them' : 'it'} to <span class="path">${esc((s.envFiles || []).at(-1) || s.dir + '/.env')}</span>. Only root and the file’s owner can read it. If the file exists, a copy is kept.<ul>${s.missing.map(m => `<li class="path">${esc(m)}</li>`).join('')}</ul>`, 'Save settings', 'go'] },
  clear: () => { const on = S.junk.filter(x => form.junk[x.id]), d = on.filter(x => x.kind === 'folder' || x.kind === 'volume'); return [`Delete ${count(on.length, 'item')}?`, d.length ? `This can’t be undone. All data in ${d.length > 1 ? 'these' : 'this'} will be gone for good:<ul>${d.map(x => `<li class="path">${esc(x.name)}</li>`).join('')}</ul>${on.length > d.length ? `${count(on.length - d.length, 'other item')} can be downloaded or built again.` : ''}` : 'Your data isn’t touched. Docker downloads an image again if you need it, unless you built it yourself.', 'Delete', 'risk'] },
  tidy: () => ['Delete the old copy?', `This deletes <span class="path">${esc(S.shift.old)}</span> and frees ${size(S.shift.size)}. It can’t be undone.`, 'Delete it', 'risk'],
  rollback: () => S.task === 'unpack' ? ['Remove these apps?', `They stop and are removed from this server. The unpacked data stays, and so does the packed file.`, 'Remove them', 'risk'] : ['Go back to the old server?', `Your apps stop on ${esc(S.target.name)} and start on ${esc(S.scan.host)} exactly as they were. Anything saved on ${esc(S.target.name)} since the switch isn’t copied back.<label class="check"><input type="checkbox" id="force"><span>The new server is off or broken, so skip it</span></label>`, 'Go back', 'risk'],
  finish: () => ['Finish the move?', `This removes stackmove’s access to ${esc(S.target.name)}. After that, going back to ${esc(S.scan.host)} is something you’d do by hand.`, 'Finish the move', 'go']
}
let askArg = ''
function ask(k) {
  const [t, b, y, c] = ASK[k](), d = $('#ask')
  d.innerHTML = `<h1 id="askt">${t}</h1><div>${b}</div><div class="act"><button class="${c}" data-yes="${k}">${y}</button><button data-no>Not yet</button></div>`
  d.setAttribute('aria-labelledby', 'askt'); d.showModal()
}

document.addEventListener('click', async e => {
  const b = e.target.closest('button'); if (!b) return
  const d = b.dataset
  if (d.copy) {
    const el = document.getElementById(d.copy)
    // Clipboard access needs HTTPS, so fall back to selecting the text.
    try { await navigator.clipboard.writeText(el.textContent); b.textContent = 'Copied' } catch {
      const r = document.createRange(); r.selectNodeContents(el); const s = getSelection(); s.removeAllRanges(); s.addRange(r)
      b.textContent = document.execCommand('copy') ? 'Copied' : 'Press Ctrl+C'
    }
    setTimeout(() => b.textContent = 'Copy', 2500); return
  }
  if ('no' in d) return $('#ask').close()
  if (d.ask) return ask(d.ask)
  if (d.yes) { const force = !!$('#force')?.checked; $('#ask').close(); await act(d.yes, d.yes === 'tidy' ? { delete: true } : d.yes === 'save' ? { stack: askArg } : d.yes === 'clear' ? { items: Object.keys(form.junk).filter(k => form.junk[k]) } : { force }); if (d.yes === 'clear' || d.yes === 'save') { form = null } }
  if (d.save) { askArg = d.save; return ask('save') }
  if (d.all) { const g = S.junk.filter(x => d.all.split(',').includes(x.kind)), v = !g.every(x => form.junk[x.id]); g.forEach(x => form.junk[x.id] = v); return draw(true) }
  if (d.begin) { form = null; local = ''; await act('begin', { task: d.begin }); scrollTo(0, 0) }
  if (b.id === 'home') { form = null; local = ''; await act('home') }
  if (d.retry) await act('retry', { stack: d.retry })
  if (d.go) { err = ''; if (d.go !== 'choose') form = null; local = ''; if (d.go === 'connect' && S.phase === 'look') local = 'connect'; else await act('goto', { phase: d.go }) }
  if (d.do === 'next-connect') { err = ''; local = 'connect'; if (S.phase !== 'look') await act('goto', { phase: 'connect' }); draw(true) }
  else if (d.do === 'connect') { form = { ...form, host: $('#host').value, port: +$('#port').value }; const f = form; await act('connect', { host: f.host, port: f.port }) }
  else if (d.do === 'plan') await act('plan', { picked: form.picked, map: form.map, skip: form.skip })
  else if (d.do === 'pack') await act('pack', { picked: form.picked, folder: form.folder || '', password: form.password || '', images: form.images !== false, compress: form.compress !== false, off: !!form.off })
  else if (d.do === 'open') { const f = form = { file: $('#ofile').value, password: $('#opw').value }; const pick = $('#opick').files[0]; if (pick && !f.file) { f.file = await upload(pick); if (!f.file) return } await act('open', f); if (S.opened) form = null }
  else if (d.do === 'shift') await act('shift', { path: form.for, dest: form.dest })
  else if (d.do === 'keep') await act('tidy', { delete: false })
  else if (d.do === 'to-server') { err = ''; if (S.target?.ready) { S.sent = null; await act('goto', { phase: 'send' }) } else { local = 'connect'; draw(true) } }
  else if (d.do === 'unpick') await act('goto', { phase: 'look' })
  else if (d.do === 'send') { const items = Object.keys(form.items).filter(k => form.items[k]); await act('send', { items }) }
  else if (d.do === 'scan') { local = ''; form = null; await act('scan') }
  else if (d.do) await act(d.do)
  poll()
})
document.addEventListener('input', e => {
  const d = e.target.dataset
  if (e.target.id === 'host' || e.target.id === 'port') form = { ...form, host: $('#host').value, port: $('#port').value }
  if (d.f) { form = { ...form, [d.f]: e.target.type === 'checkbox' ? e.target.checked : e.target.value }; if (d.f === 'disk') { form.dest = (form.disk === '/' ? '/srv' : form.disk) + '/' + base(form.for); draw(true) } }
  if (d.junk) { form.junk[d.junk] = e.target.checked; draw(true) }
  if (d.item) { form.items[d.item] = e.target.checked; draw(true) }
  if (d.pick) { form.picked[d.pick] = e.target.checked; draw(true) }
  if (d.dest) form.map[d.dest] = e.target.value
  if (d.skip) form.skip[d.skip] = e.target.value === '1'
})
document.addEventListener('keydown', e => { if (e.key === 'Enter' && (e.target.id === 'host' || e.target.id === 'port')) $('[data-do=connect]').click() })
poll()
