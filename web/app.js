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
  const j = S.job
  if (!S.scan) return 'look'
  if (j?.running || j?.error) {
    const v = { scan: 'look', connect: 'connect', check: 'choose', copy: 'copy', switch: 'switch', retry: 'done', rollback: 'rollback' }[j.kind]
    if (j.kind === 'switch' && S.phase === 'done' && !j.running) return 'done'
    if (j.kind === 'connect' && S.phase === 'look') return 'connect'
    return v
  }
  return S.phase
}
const STEPS = [['look', 'Look'], ['connect', 'Connect'], ['choose', 'Choose'], ['copy', 'Copy'], ['switch', 'Switch']]
let local = '' // lets "Next" open the connect page before the server knows an address

function draw(force) {
  if (!S) return
  if (local && S.phase !== 'look') local = ''
  const v = local && !running('scan') ? local : view()
  $('#demo').hidden = !S.demo
  rail(v); scene()
  const key = JSON.stringify([v, err, S.job, S.scan?.issues, S.groups, S.target, S.checks, S.copied, S.where, S.closed, S.record, S.picked])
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
  const at = v === 'done' || v === 'rollback' ? 5 : STEPS.findIndex(s => s[0] === v)
  const lock = S.record || running() || S.closed
  const h = STEPS.map(([k, n], i) => {
    const c = i === at ? 'on' : i < at ? 'done' : ''
    return `<li>${i < at && !lock ? `<button class="${c}" data-go="${k}">${n}</button>` : `<span class="${c}"${i === at ? ' aria-current="step"' : ''}>${n}</span>`}</li>`
  }).join('')
  if ($('#rail').dataset.h !== h) { $('#rail').innerHTML = h; $('#rail').dataset.h = h }
}
function scene() {
  const el = $('#scene')
  if (!S.scan) { el.hidden = true; return }
  const pick = form?.picked && view() === 'choose' ? form.picked : S.picked
  const old = [], fresh = []
  for (const s of S.scan.stacks) {
    const w = S.where[s.name]?.state || 'old', p = pick[s.name]
    const right = w === 'new' || (w === 'failed' && S.phase === 'done')
    const c = !p ? 'stay' : w === 'failed' ? 'bad' : w === 'copying' || w === 'moving' ? 'busy' : w === 'copied' ? 'ready' : ''
    const said = !p ? ', staying here' : { copying: ', copying', moving: ', moving', copied: ', copied', failed: ', needs attention' }[w] || '';
    (right ? fresh : old).push(`<span class="box ${c}" style="view-transition-name:b-${s.name.replace(/[^\w-]/g, '_')}">${esc(s.name)}<span class="sr">${said}</span></span>`)
  }
  const t = S.target
  const h = `<div class="room"><b>${esc(S.scan.host)}</b><small>Old server, ${esc(S.scan.ip || S.scan.os)}</small><div class="shelf">${old.join('') || '<p class="empty">Everything has moved out.</p>'}</div></div>
<div class="room"><b>${t?.name ? esc(t.name) : 'Your new server'}</b><small>${t?.name ? 'New server, ' + esc(t.host) : 'Not connected yet'}</small><div class="shelf">${fresh.join('')}</div></div>`
  if (h === sceneKey) return
  const moved = sceneKey && fresh.length !== el.dataset.n * 1 && document.startViewTransition && !matchMedia('(prefers-reduced-motion:reduce)').matches
  sceneKey = h
  const put = () => { el.innerHTML = h; el.dataset.n = fresh.length; el.hidden = false }
  if (moved) { const v = document.startViewTransition(put); v.ready.catch(() => {}); v.finished.catch(() => {}) } else put()
}

const issues = l => l.length ? `<ul class="list warn">${l.map(i => `<li class="${i.level}"><b>${i.stack ? esc(i.stack) + ': ' + esc(i.title[0].toLowerCase() === 'i' ? i.title[0].toLowerCase() + i.title.slice(1) : i.title) : esc(i.title)}</b><span class="soft">${esc(i.fix)}</span></li>`).join('')}</ul>` : ''
const progress = () => {
  const j = S.job, on = j.steps.find(s => s.state === 'doing')
  return (j.running ? `<div class="bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${Math.round(j.pct)}" aria-label="${esc(on?.name)}"><i style="width:${j.pct}%"></i></div><div class="now"><span>${esc(j.now)}</span><span>${j.rate ? esc(j.rate.replace(/([\d.]+)([kMG]?B)/, '$1 $2')) : ''}</span></div>` : '') +
    `<ol class="steps">${j.steps.map(s => `<li class="${s.state}">${esc(s.name)}${s.detail ? `<small>${esc(s.detail)}</small>` : ''}</li>`).join('')}</ol>` +
    (j.notes || []).map(n => `<div class="msg note"><p>${esc(n)}</p></div>`).join('') +
    (j.error ? `<div class="msg" role="alert"><p>${esc(j.error)}</p></div>` : '')
}
const stop = '<div class="act"><button data-do="cancel">Stop</button></div>'

const PAGES = {
  look() {
    if (running('scan') || !S.scan) return S.job?.kind === 'scan'
      ? `<h1>${S.job.running ? 'Looking at this server' : 'The scan didn’t finish'}</h1><p>This only reads. Nothing is changed.</p>${progress()}${S.job.running ? '' : '<div class="act"><button class="go" data-do="scan">Scan again</button></div>'}`
      : `<div class="hello"><div><h1>Move your Docker stacks to a new server</h1><p>stackmove finds every stack and all of its data, copies it while your apps keep running, then switches over when you say so. If anything goes wrong, one button puts it all back.</p><div class="act"><button class="go" data-do="scan">Look at this server</button><span class="soft">This only reads. Nothing is changed.</span></div></div><img src="/icon.svg" alt="" width="230" height="230"></div>`
    const n = S.scan.stacks.length, can = S.scan.stacks.filter(s => s.movable).length, tot = S.groups.reduce((a, g) => a < 0 || g.size < 0 ? -1 : a + g.size, 0)
    if (!n) return `<h1>There are no Compose stacks here</h1><p>stackmove moves apps that were started with Docker Compose. Run it on the server your apps are on now.</p><div class="act"><button data-do="scan">Scan again</button></div>`
    return `<h1>${can === n ? `All ${count(n, 'stack')} can move` : `${can} of ${n} stacks can move`}</h1><p>${tot < 0 ? 'Their data is being measured' : `They have ${size(tot)} of data`}, found in ${count(S.groups.length, 'place')}. You can pick what goes, and where, in a moment.</p>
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
    if (running('check')) return `<h1>Checking the new server</h1>${progress()}${stop}`
    if (!form?.picked) form = { ...form, picked: { ...S.picked }, map: { ...S.map }, skip: { ...S.skip } }
    const n = Object.values(form.picked).filter(Boolean).length
    const rows = S.groups.filter(g => g.kind !== 'volume'), vol = S.groups.find(g => g.kind === 'volume')
    return `<h1>Choose what moves</h1><p>Everything that can move is ticked. Leave it like this to move the lot.</p>
<div class="pick">${S.scan.stacks.map((s, i) => `<label class="${s.movable ? '' : 'no'}"><input type="checkbox" id="p${i}" data-pick="${esc(s.name)}" ${form.picked[s.name] ? 'checked' : ''} ${s.movable ? '' : 'disabled'}>${esc(s.name)}</label>`).join('')}</div>
<h2>Where it goes on the new server</h2><p>Keep the same folders, or type a new one to rename it. Your compose files are updated to match.</p>
<ul class="list">${rows.map((g, i) => `<li><div class="dest"><div><span class="path">${esc(g.path)}</span><span class="soft">${g.places.length > 1 ? count(g.places.length, 'folder') + ', ' : ''}${size(g.size)}</span></div>
<input type="text" id="d${i}" class="path" spellcheck="false" autocapitalize="off" data-dest="${esc(g.path)}" aria-label="New folder for ${esc(g.path)}" value="${esc(form.map[g.path] || g.path)}">
<select id="s${i}" data-skip="${esc(g.path)}" aria-label="What to do with ${esc(g.path)}"><option value="">Copy it</option><option value="1" ${form.skip[g.path] ? 'selected' : ''}>It’s already there</option></select></div></li>`).join('')}
${vol ? `<li><b>${count(vol.places.length, 'Docker volume')}</b><span class="soft">${size(vol.size)}. These keep their names.</span></li>` : ''}</ul>
<p class="soft" style="margin-top:12px">Choose “It’s already there” for a drive you’re moving across yourself, or network storage both servers use.</p>
${S.job?.kind === 'check' && S.job.error ? `<div class="msg" role="alert"><p>${esc(S.job.error)}</p></div>` : ''}
${blocked() ? `<h2>Fix these before copying</h2>${issues(S.checks)}` : ''}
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
    if (S.job.running) return `<h1>Going back to ${esc(S.scan.host)}</h1>${progress()}`
    return `<h1>Going back didn’t finish</h1>${progress()}<div class="act"><button class="go" data-ask="rollback">Try again</button></div>`
  },
  done() {
    if (running('retry')) return `<h1>Starting it again</h1>${progress()}`
    const p = picked(), bad = p.filter(s => S.where[s.name]?.state !== 'new'), old = esc(S.scan.host), nw = esc(S.target.name)
    if (S.closed) return `<h1>All moved</h1><p>stackmove can no longer sign in to ${nw}. Your data on ${old} is still there, so keep it until you’ve had working backups on ${nw} for a couple of weeks.</p><div class="act"><button data-do="restart">Start a new move</button></div>`
    const notes = S.job?.kind === 'switch' ? (S.job.notes || []).filter(n => !/didn't start$/.test(n)) : []
    return `<h1>${bad.length ? `${p.length - bad.length} of ${p.length} stacks are running on ${nw}` : `Your apps are running on ${nw}`}</h1>
<p>${bad.length ? 'The rest need a look. Everything else is already working.' : `All ${count(p.length, 'stack')} started and passed their checks, and the data matched on both servers.`}</p>
${bad.length ? `<ul class="list">${bad.map(s => `<li class="block"><b>${esc(s.name)}</b><span class="soft" style="margin-bottom:10px">${esc(S.where[s.name]?.note || 'It hasn’t been started yet.')}</span><button data-retry="${esc(s.name)}">Start it again</button></li>`).join('')}</ul>` : ''}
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
  rollback: () => ['Go back to the old server?', `Your apps stop on ${esc(S.target.name)} and start on ${esc(S.scan.host)} exactly as they were. Anything saved on ${esc(S.target.name)} since the switch isn’t copied back.<label class="check"><input type="checkbox" id="force"><span>The new server is off or broken, so skip it</span></label>`, 'Go back', 'risk'],
  finish: () => ['Finish the move?', `This removes stackmove’s access to ${esc(S.target.name)}. After that, going back to ${esc(S.scan.host)} is something you’d do by hand.`, 'Finish the move', 'go']
}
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
  if (d.yes) { const force = !!$('#force')?.checked; $('#ask').close(); await act(d.yes, { force }) }
  if (d.retry) await act('retry', { stack: d.retry })
  if (d.go) { err = ''; if (d.go !== 'choose') form = null; local = ''; if (d.go === 'connect' && S.phase === 'look') local = 'connect'; else await act('goto', { phase: d.go }) }
  if (d.do === 'next-connect') { err = ''; local = 'connect'; if (S.phase !== 'look') await act('goto', { phase: 'connect' }); draw(true) }
  else if (d.do === 'connect') { form = { host: $('#host').value, port: +$('#port').value }; const f = form; await act('connect', { host: f.host, port: f.port }) }
  else if (d.do === 'plan') await act('plan', { picked: form.picked, map: form.map, skip: form.skip })
  else if (d.do === 'scan') { local = ''; form = null; await act('scan') }
  else if (d.do) await act(d.do)
  poll()
})
document.addEventListener('input', e => {
  const d = e.target.dataset
  if (e.target.id === 'host' || e.target.id === 'port') form = { ...form, host: $('#host').value, port: $('#port').value }
  if (d.pick) { form.picked[d.pick] = e.target.checked; draw(true) }
  if (d.dest) form.map[d.dest] = e.target.value
  if (d.skip) form.skip[d.skip] = e.target.value === '1'
})
document.addEventListener('keydown', e => { if (e.key === 'Enter' && (e.target.id === 'host' || e.target.id === 'port')) $('[data-do=connect]').click() })
poll()
