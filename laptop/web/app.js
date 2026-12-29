'use strict';
const $ = id => document.getElementById(id);
const el = (t, c, x) => { const e = document.createElement(t); if (c) e.className = c; if (x != null) e.textContent = x; return e; };
const btn = (text, act, c = 'link') => { const b = el('button', c, text); b.type = 'button'; b.onclick = act; return b; };
const num = (n, d = 0) => (n || 0).toLocaleString('nl-NL', { maximumFractionDigits: d, minimumFractionDigits: d });
const gb = n => n >= 1e9 ? num(n / 1e9, 1) + ' GB' : num(n / 1e6) + ' MB';
const short = n => n.replace(/\.gguf$/i, '');
let S = { jobs: [], local: [], tuned: {} }, view = '', toastT;

function toast(t) { $('toast').textContent = t; clearTimeout(toastT); toastT = setTimeout(() => $('toast').textContent = '', 8000); }
async function api(path, body, method) {
  const o = { headers: { 'X-Werkpaard': '1' } };
  if (body !== undefined) { o.method = method || 'POST'; o.body = body instanceof Blob ? body : JSON.stringify(body); }
  let r; try { r = await fetch(path, o); } catch { throw Error('Het programma op de laptop reageert niet. Staat het zwarte venster nog open?'); }
  const d = await r.json().catch(() => ({}));
  if (!r.ok) throw Error(d.error || 'Er ging iets mis.');
  return d;
}
const go = (...a) => api(...a).then(d => { refresh(); return d; }, e => { toast(e.message); });
function sure(b) { const act = b.onclick, label = b.textContent; b.onclick = () => { if (b.textContent === label) { b.textContent = 'Zeker?'; setTimeout(() => b.textContent = label, 3000); } else act(); }; return b; }

// ---- toestand
let seen = new Set();
async function refresh() {
  let d; try { d = await api('/api/state'); } catch (e) { d = { ...S, phone: null, models: null, problem: e.message }; }
  for (const j of d.jobs || []) if (j.state !== 'bezig' && S.jobs.some(o => o.id === j.id && o.state === 'bezig')) { if (j.state === 'fout' && j.error !== 'Gestopt') toast(j.error); if (j.kind === 'beeld') loadImages(); }
  const changed = JSON.stringify([d.models, d.local, d.phone && d.phone.llm, d.tuned]) !== JSON.stringify([S.models, S.local, S.phone && S.phone.llm, S.tuned]);
  S = d; drawPhone(); drawJobs(); if (changed) { drawModels(); selects(); } drawTune();
}
const NAMES = { 'iPhone15,2': 'iPhone 14 Pro', 'iPhone15,3': 'iPhone 14 Pro Max' }, HEAT = ['koel', 'lauw', 'warm, remt af', 'te heet'];
function drawPhone() {
  const p = $('phone'); p.className = S.phone ? 'on' : 'off'; p.replaceChildren();
  if (!S.phone) { p.append(el('p', '', S.problem || 'Zoekt de iPhone')); return; }
  const d = S.phone.device, l = S.phone.llm;
  p.append(el('p', '', NAMES[d.name] || d.name), el('p', d.thermal >= 2 ? 'bad' : 'dim', `iOS ${d.ios}, ${HEAT[d.thermal] || 'onbekend'}, accu ${d.battery}%`),
    el('p', 'dim', l.state === 'klaar' ? 'Draait ' + short(l.options.model) : l.state === 'laden' ? 'Laadt ' + short(l.options.model) : 'Geen model geladen'));
}
function drawJobs() {
  $('jobs').replaceChildren(...S.jobs.filter(j => j.state === 'bezig').map(j => {
    const d = el('div', 'job'); d.append(el('p', '', j.kind === 'beeld' ? 'Afbeelding' : short(j.name)), el('p', 'dim', j.text + (j.kind === 'model' && j.speed ? `, ${num(j.speed / 1e6)} MB per seconde` : '')));
    if (j.kind !== 'meting') { const m = el('progress'); if (j.total) { m.max = j.total; m.value = j.done; } d.append(m); }
    d.append(btn('Stoppen', () => go('/api/job-stop', { id: j.id }))); return d;
  }));
}
const phoneModels = k => (S.models || []).filter(m => m.kind === k && m.complete);
function fill(s, list, empty) {
  const was = s.value || localStorage.getItem(s.id); s.replaceChildren(...(list.length ? list.map(m => { const o = el('option', '', short(m.name)); o.value = m.name; return o; }) : [Object.assign(el('option', '', empty), { value: '' })]));
  if (list.some(m => m.name === was)) s.value = was;
}
function selects() {
  const t = phoneModels('taal'); fill($('model'), t, 'Nog geen model op de iPhone'); fill($('tmodel'), t, 'Nog geen model op de iPhone'); fill($('imodel'), phoneModels('beeld'), 'Nog geen beeldmodel op de iPhone');
}
for (const id of ['model', 'tmodel', 'imodel']) $(id).onchange = e => { localStorage.setItem(id, e.target.value); if (id === 'tmodel') drawTune(true); };

// ---- modellen
const TIPS = [
  ['saidutta69/Qwen3.5-4B-heretic', 'Slimste keuze voor chat en code. Abliterated. Neem Q4_K_M.'],
  ['mradermacher/Qwen3.5-4B-abliterated-GGUF', 'Hetzelfde basismodel, andere bewerking.'],
  ['openbmb/MiniCPM5-2B-GGUF', 'Kleiner en sneller. Niet abliterated.'],
  ['LiquidAI/LFM3-1.7B-GGUF', 'Snelste van dit rijtje dat nog bruikbaar is. Niet abliterated.'],
  ['apple/coreml-stable-diffusion-v1-5-palettized', 'Beeldmodel voor de Neural Engine. Nodig voor Beeld.'],
];
const fits = n => n < 2.9e9 ? ['good', 'past goed'] : n < 4.3e9 ? ['dim', 'krap'] : ['bad', 'waarschijnlijk te groot'];
function item(title, sub, ...acts) { const d = el('div', 'item'), a = el('div'), r = el('div', 'row'); a.append(el('span', '', title)); for (const s of [sub].flat()) a.append(typeof s === 'string' ? el('p', '', s) : s); r.append(...acts); d.append(a, r); return d; }
function drawModels() {
  const have = new Set(S.local.map(m => m.name)), on = S.models || [];
  $('onphone').replaceChildren(...(!S.phone ? [el('p', 'dim', 'Zie je zodra de iPhone verbonden is.')] : on.length ? on.map(m => {
    const run = S.phone.llm.state === 'klaar' && S.phone.llm.options.model === m.name, acts = [];
    if (m.complete && m.kind === 'taal') { if (!run) acts.push(btn('Laden', () => go('/api/load', { name: m.name }))); else acts.push(btn('Uit geheugen', () => go('/api/unload', {}))); if (!have.has(m.name)) acts.push(btn('Naar laptop', () => go('/api/fetch', { name: m.name }))); }
    if (!m.complete && have.has(m.name)) acts.push(btn('Verder sturen', () => go('/api/send', { name: m.name })));
    acts.push(sure(btn('Verwijderen', () => go('/api/delete-phone', { name: m.name }))));
    return item(short(m.name), `${gb(m.size)}${m.kind === 'beeld' ? ', beeldmodel' : ''}${m.complete ? '' : ', nog niet compleet'}${run ? ', geladen' : ''}${S.tuned[m.name] ? ', afgesteld' : ''}`, ...acts);
  }) : [el('p', 'dim', 'Nog leeg. Haal hieronder een model op.')]));
  const there = new Set(on.filter(m => m.complete).map(m => m.name));
  $('onlaptop').replaceChildren(...(S.local.length ? S.local.map(m => item(short(m.name), `${gb(m.size)}${m.kind === 'beeld' ? ', beeldmodel' : ''}${there.has(m.name) ? ', staat ook op de iPhone' : ''}`,
    ...(there.has(m.name) ? [] : [btn('Naar iPhone', () => go('/api/send', { name: m.name }))]), sure(btn('Verwijderen', () => go('/api/delete-local', { name: m.name }))))) : [el('p', 'dim', `Nog leeg. Bestanden komen in ${S.folder || 'je gebruikersmap'}.`)]));
}
function repoItem(id, note) {
  const files = el('div'), d = item(id, note, btn('Bestanden', async e => {
    if (files.childElementCount) { files.replaceChildren(); return; }
    files.append(el('p', 'dim', 'Ophalen')); let r;
    try { r = await api('/api/hf/files?repo=' + encodeURIComponent(id)); } catch (x) { files.replaceChildren(el('p', 'bad', x.message)); return; }
    files.replaceChildren(...(r.files.length ? r.files.map(f => { const zip = f.path.endsWith('.zip'), [c, t] = zip ? ['good', 'beeldmodel'] : fits(f.size), s = el('p', c, `${gb(f.size)}, ${t}`);
      return item(f.path, s, btn('Naar iPhone', async () => { if (await go('/api/get', { repo: id, path: f.path })) toast2('Download gestart. Links zie je de voortgang.'); }, 'quiet')); }) : [el('p', 'dim', 'Hier staan geen bestanden die de iPhone kan gebruiken.')]));
  }));
  d.firstChild.append(files); return d;
}
const toast2 = t => { $('q').value || 0; const p = $('found').querySelector('.said') || el('p', 'said good'); p.textContent = t; $('found').prepend(p); };
const tips = () => $('found').replaceChildren(...TIPS.map(t => repoItem(...t)));
$('find').onsubmit = async e => { e.preventDefault(); const q = $('q').value.trim(); if (!q) return tips();
  $('found').replaceChildren(el('p', 'dim', 'Zoeken'));
  if (/^[\w.-]+\/[\w.-]+$/.test(q)) return $('found').replaceChildren(repoItem(q, 'Rechtstreeks opgegeven'));
  try { const r = await api('/api/hf/search?q=' + encodeURIComponent(q)); $('found').replaceChildren(...(r.models && r.models.length ? r.models.map(m => repoItem(m.id, `${num(m.downloads)} downloads`)) : [el('p', 'dim', 'Niets gevonden.')])); } catch (x) { $('found').replaceChildren(el('p', 'bad', x.message)); } };
$('import').onclick = () => $('importpick').click();
$('importpick').onchange = async e => { const f = e.target.files[0]; e.target.value = ''; if (!f) return; $('import').disabled = true; $('import').textContent = 'Kopiëren';
  if (await go('/api/import?name=' + encodeURIComponent(f.name), f, 'PUT')) await go('/api/send', { name: f.name }); $('import').disabled = false; $('import').textContent = 'Eigen GGUF-bestand toevoegen'; };

// ---- afstellen
let drawnTune = '';
$('tuneform').onsubmit = e => { e.preventDefault(); if ($('tmodel').value) go('/api/tune', { name: $('tmodel').value }); };
function drawTune() {
  const m = $('tmodel').value, j = S.jobs.filter(x => x.kind === 'meting' && x.name === m).pop(), live = j && j.state === 'bezig', t = live ? j.result : S.tuned[m] || (j && j.result);
  const key = JSON.stringify([m, live && j.text, t]); $('tuneform').querySelector('button').disabled = !!live || !m; if (key === drawnTune) return; drawnTune = key;
  const out = $('result'); out.replaceChildren(); if (live) out.append(el('p', 'good', j.text)); if (!t) { if (!live) out.append(el('p', 'dim', m ? 'Dit model is nog niet afgesteld. Reken op ongeveer tien minuten.' : 'Zet eerst een model op de iPhone.')); return; }
  if (t.ceiling && t.speed && t.speed.write) {
    const pct = Math.min(100, 100 * t.speed.write / t.ceiling), b = el('div', 'meter'), i = el('i'); i.style.width = pct + '%'; b.append(i);
    out.append(el('h3', '', `${num(t.speed.write, 1)} tokens per seconde, ${num(pct)}% van het plafond`), b,
      el('p', 'dim', `Je iPhone leest ${num(t.bandwidth, 1)} GB per seconde uit zijn geheugen. Voor elk token moet hij ${gb(t.per_token)} van dit model lezen, dus sneller dan ${num(t.ceiling, 1)} tokens per seconde kan niet zonder een kleiner model of raden vooruit.`));
  }
  if (t.trials && t.trials.length) { const tb = el('table'), h = el('tr'); for (const x of ['Instelling', 'Lezen', 'Schrijven', 'Code herschrijven']) h.append(el('th', '', x)); tb.append(h);
    for (const r of t.trials) { const tr = el('tr'); tr.append(el('td', '', r.label)); if (r.error) { const td = el('td', 'bad', 'werkt niet'); td.colSpan = 3; td.title = r.error; tr.append(td); } else tr.append(el('td', '', num(r.read)), el('td', '', num(r.write, 1)), el('td', '', r.edit ? num(r.edit, 1) : '')); tb.append(tr); }
    out.append(tb, el('p', 'dim', 'In tokens per seconde.' + (t.hot ? ' De telefoon was tijdens de meting warm; koel gaat het sneller.' : '') + (live ? '' : ` Gemeten op ${t.when}.`)));
  }
}

// ---- beeld
async function loadImages() {
  let r; try { r = await api('/api/images'); } catch { return; }
  $('images').replaceChildren(...(r.images.length ? r.images.map(v => { const f = el('figure'), a = el('a'), g = el('img'), row = el('div', 'row dim'), dl = el('a', '', 'Downloaden');
    g.src = '/api/images/' + v.id; g.alt = v.prompt; g.loading = 'lazy'; a.href = g.src; a.target = '_blank'; a.append(g); dl.href = g.src + '?dl=1';
    row.append(el('span', '', num(v.seconds, 1) + ' s'), dl, btn('Opnieuw gebruiken', () => { $('iprompt').value = v.prompt; $('iprompt').focus(); }), sure(btn('Verwijderen', async () => { await go('/api/images/' + v.id + '/delete', {}); loadImages(); })));
    const c = el('figcaption', '', v.prompt); c.title = v.prompt; f.append(a, c, row); return f; }) : [el('p', 'dim', 'Hier komen je afbeeldingen. De eerste duurt langer, omdat iOS het model dan klaarmaakt voor de Neural Engine.')]));
}
$('imgform').onsubmit = e => { e.preventDefault(); if (!$('imodel').value) return toast('Zet eerst een beeldmodel op de iPhone, bij Modellen.');
  go('/api/image', { prompt: $('iprompt').value.trim(), negative: $('ineg').value.trim(), model: $('imodel').value, steps: +$('isteps').value, units: $('iunits').value, seed: Math.floor(Math.random() * 4294967295) }); };

// ---- tekst van het model: alleen DOM-knopen, nooit innerHTML
function inline(into, text) { for (const p of text.split(/(`[^`\n]+`|\*\*[^*\n]+\*\*)/)) { if (/^`.+`$/s.test(p)) into.append(el('code', '', p.slice(1, -1))); else if (/^\*\*.+\*\*$/s.test(p)) into.append(el('strong', '', p.slice(2, -2))); else into.append(p); } }
const EXT = { python: 'py', py: 'py', powershell: 'ps1', ps1: 'ps1', javascript: 'js', js: 'js', typescript: 'ts', bash: 'sh', sh: 'sh', html: 'html', css: 'css', json: 'json', yaml: 'yml', sql: 'sql', go: 'go', csharp: 'cs', cpp: 'cpp', c: 'c', rust: 'rs', java: 'java', swift: 'swift', xml: 'xml', markdown: 'md' };
function block(lang, code) {
  const d = el('div', 'block'), h = el('header'), c = btn('Kopiëren', async () => { try { await navigator.clipboard.writeText(code); c.textContent = 'Gekopieerd'; } catch { c.textContent = 'Lukte niet'; } setTimeout(() => c.textContent = 'Kopiëren', 1500); });
  const s = btn('Opslaan', () => { const a = el('a'); a.href = URL.createObjectURL(new Blob([code + '\n'])); a.download = 'code.' + (EXT[lang.toLowerCase()] || 'txt'); a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 1000); });
  h.append(el('span', '', lang), c, s); d.append(h, el('pre', '', code)); return d;
}
function markdown(into, text) {
  let lang = null, code = [], p = null, ul = null;
  for (const line of text.split('\n')) {
    const f = line.match(/^\s*```\s*([\w+#.-]*)/);
    if (f) { if (lang === null) { lang = f[1]; code = []; } else { into.append(block(lang, code.join('\n'))); lang = null; } p = ul = null; continue; }
    if (lang !== null) { code.push(line); continue; }
    const li = line.match(/^\s*(?:[-*]|(\d+)\.)\s+(.*)/), h = line.match(/^#{1,4}\s+(.*)/);
    if (!line.trim()) { p = ul = null; } else if (h) { const x = el('h3'); inline(x, h[1]); into.append(x); p = ul = null; }
    else if (li) { if (!ul) { ul = el(li[1] ? 'ol' : 'ul'); into.append(ul); } const x = el('li'); inline(x, li[2]); ul.append(x); p = null; }
    else { if (!p) { p = el('p'); into.append(p); ul = null; } else p.append('\n'); inline(p, line); }
  }
  if (lang !== null) into.append(block(lang, code.join('\n')));
}

// ---- gesprekken
const SYS = { chat: 'Je bent een behulpzame assistent. Antwoord kort en in de taal van de gebruiker.', code: 'Je bent een ervaren programmeur. Geef werkende code in codeblokken met de taal erbij en leg alleen uit wat nodig is. Zeg het als je iets niet zeker weet. Antwoord in de taal van de gebruiker.' };
let chat = null, stopper = null, attached = [];
const newChat = mode => ({ id: [...crypto.getRandomValues(new Uint8Array(8))].map(b => b.toString(16).padStart(2, '0')).join(''), title: '', mode, messages: [] });
const near = () => { const l = $('log'); return l.scrollHeight - l.scrollTop - l.clientHeight < 90; };
function drawMsg(m) { if (m.role === 'user') { const d = el('div', 'user', m.shown || m.content); if (m.files && m.files.length) d.append(el('small', '', 'Met ' + m.files.join(', '))); return d; } const d = el('div', 'ai'); markdown(d, m.content); if (m.error) d.append(el('p', 'err', m.error)); return d; }
function drawChat() {
  const l = $('log'); if (chat.messages.length) l.replaceChildren(...chat.messages.map(drawMsg)); else { const b = el('div'); b.id = 'blank'; b.append(el('h2', '', chat.mode === 'code' ? 'Welke code heb je nodig?' : 'Waar wil je het over hebben?'), el('p', '', chat.mode === 'code' ? 'Voeg bestanden toe of sleep ze hierheen. Codeblokken kun je opslaan.' : 'Alles wordt op je iPhone uitgerekend. Er gaat niets naar internet.')); l.replaceChildren(b); }
  l.scrollTop = 1e9; $('meta').textContent = ''; $('in').placeholder = chat.mode === 'code' ? 'Beschrijf wat de code moet doen' : 'Typ een bericht';
}
async function loadChats() { let r; try { r = await api('/api/chats'); } catch { return; }
  $('chats').replaceChildren(...r.chats.map(c => { const d = el('div', 'chat' + (chat && c.id === chat.id ? ' on' : '')); d.append(btn((c.mode === 'code' ? '# ' : '') + (c.title || 'Zonder titel'), async () => { if (stopper) return toast('Wacht tot het antwoord klaar is.'); const x = await go('/api/chats/' + c.id); if (x) { chat = x; show(x.mode, true); loadChats(); } }),
    Object.assign(sure(btn('wis', async () => { await go('/api/chats/' + c.id + '/delete', {}); if (chat && chat.id === c.id) { chat = newChat(chat.mode); if (view === chat.mode) drawChat(); } loadChats(); })), { className: 'x' })); return d; })); }
const keep = () => api('/api/chats/' + chat.id, chat, 'PUT').then(loadChats, e => toast(e.message));
function drawFiles() { $('files').replaceChildren(...attached.map((f, i) => btn(f.name + '  ×', () => { attached.splice(i, 1); drawFiles(); }, ''))); }
async function addFiles(list) { for (const f of list) { if (f.size > 200000) { toast(`${f.name} is te groot. Maximaal 200 KB, want de iPhone moet alles lezen.`); continue; } const t = await f.text(); if (t.includes('\0')) { toast(`${f.name} is geen tekstbestand.`); continue; } attached.push({ name: f.name, text: t }); } drawFiles(); }

async function send(e) {
  e.preventDefault(); const t = $('in').value.trim(), model = $('model').value; if (!t || stopper) return;
  if (!model) return toast('Zet eerst een model op de iPhone, bij Modellen.');
  const files = attached.splice(0); drawFiles();
  const m = { role: 'user', content: files.map(f => `Bestand ${f.name}:\n\`\`\`\n${f.text}\n\`\`\`\n\n`).join('') + t }; if (files.length) { m.shown = t; m.files = files.map(f => f.name); }
  if (!chat.messages.length) { chat.title = t.slice(0, 60); $('log').replaceChildren(); }
  chat.messages.push(m); $('in').value = ''; grow(); $('log').append(drawMsg(m)); $('log').scrollTop = 1e9;
  const a = { role: 'assistant', content: '' }, mine = chat; let node = drawMsg(a), last = 0; $('log').append(node); mine.messages.push(a);
  stopper = new AbortController(); $('halt').hidden = false; $('send').hidden = true; $('meta').textContent = S.phone && S.phone.llm.state === 'klaar' && S.phone.llm.options.model === model ? 'Leest' : 'Laadt het model';
  const paint = force => { const now = Date.now(); if (!force && now - last < 60) return; last = now; const s = near(), n = drawMsg(a); node.replaceWith(n); node = n; if (s) $('log').scrollTop = 1e9; };
  try {
    const r = await fetch('/api/chat', { method: 'POST', signal: stopper.signal, headers: { 'X-Werkpaard': '1', 'Content-Type': 'application/json' }, body: JSON.stringify({ model, stream: true, timings_per_token: true, return_progress: true, temperature: mine.mode === 'code' ? 0.2 : 0.7, top_p: 0.9, messages: [{ role: 'system', content: SYS[mine.mode] }, ...mine.messages.slice(0, -1).filter(x => x.content).map(x => ({ role: x.role, content: x.content }))] }) });
    if (!r.ok) { const d = await r.json().catch(() => ({})); throw Error(typeof d.error === 'string' ? d.error : d.error?.message || 'Het model gaf een fout.'); }
    const rd = r.body.pipeThrough(new TextDecoderStream()).getReader(); let buf = '';
    for (;;) { const { done, value } = await rd.read(); if (done) break; buf += value; const lines = buf.split('\n'); buf = lines.pop();
      for (const l of lines) { if (!l.startsWith('data: ') || l === 'data: [DONE]') continue; const d = JSON.parse(l.slice(6)); if (d.error) throw Error(d.error.message || 'Het model gaf een fout.');
        if (d.prompt_progress) { const q = d.prompt_progress; $('meta').textContent = `Leest ${num(q.processed)} van ${num(q.total)} tokens`; }
        if (d.timings) $('meta').textContent = `${num(d.timings.predicted_per_second, 1)} tokens per seconde`;
        const x = d.choices?.[0]?.delta?.content; if (x) { a.content += x; paint(); } } }
  } catch (x) { if (x.name !== 'AbortError') a.error = x.message; else if (!a.content) a.error = 'Gestopt'; }
  stopper = null; $('halt').hidden = true; $('send').hidden = false; paint(true); if (mine === chat) keep(); refresh();
}
$('composer').onsubmit = send; $('halt').onclick = () => stopper && stopper.abort();
function grow() { const i = $('in'); i.style.height = 'auto'; i.style.height = i.scrollHeight + 'px'; }
$('in').oninput = grow; $('in').onkeydown = e => { if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) send(e); };
$('attach').onclick = () => $('pick').click(); $('pick').onchange = e => { addFiles([...e.target.files]); e.target.value = ''; };
addEventListener('dragover', e => e.preventDefault()); addEventListener('drop', e => { e.preventDefault(); if (view === 'chat' || view === 'code') addFiles([...e.dataTransfer.files]); });
$('fresh').onclick = () => { if (stopper) return toast('Wacht tot het antwoord klaar is.'); const m = view === 'code' ? 'code' : 'chat'; chat = newChat(m); show(m, true); loadChats(); };

function show(v, same) {
  if ((v === 'chat' || v === 'code') && !same) { if (stopper && v !== chat.mode) return toast('Wacht tot het antwoord klaar is.'); if (!chat || chat.mode !== v) chat = newChat(v); }
  view = v; for (const b of document.querySelectorAll('nav button')) b.setAttribute('aria-current', b.dataset.v === v);
  $('gesprek').hidden = v !== 'chat' && v !== 'code'; for (const id of ['beeld', 'modellen', 'afstellen']) $(id).hidden = id !== v;
  if (!$('gesprek').hidden) { if (!stopper) drawChat(); $('in').focus(); loadChats(); } if (v === 'beeld') loadImages();
}
document.querySelectorAll('nav button').forEach(b => b.onclick = () => show(b.dataset.v));
tips(); drawModels(); selects(); refresh().then(() => show(S.models && !phoneModels('taal').length ? 'modellen' : 'chat'));
setInterval(() => { if (!document.hidden) refresh(); }, 1500);
