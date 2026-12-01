const el = id => document.getElementById(id);
let book = null;
let running = false;
let polling = null;
let refreshQueued = false;
let failedPolls = 0;
let exiting = false;
const catalogPageSize = 200;
let catalogPage = 0;

async function api(endpoint, data) {
  const options = {
    headers: {'X-FanqieTXT': '1'},
    credentials: 'omit',
    redirect: 'error',
    mode: 'same-origin',
    signal: AbortSignal.timeout(endpoint === 'book' || endpoint === 'browser' ? 45000 : 10000)
  };
  if (data !== undefined) {
    options.method = 'POST';
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify(data);
  }
  const response = await fetch('api/' + endpoint, options);
  const result = await response.json();
  if (!response.ok) throw new Error(result.error || '本地程序返回错误');
  return result;
}

function message(id, text) {
  el(id).textContent = text;
  el(id).hidden = !text;
}

function rangeInfo() {
  if (!book) return;
  const first = el('first').valueAsNumber;
  const last = el('last').valueAsNumber;
  if (!Number.isInteger(first) || !Number.isInteger(last) || first < 1 ||
      last < first || last > book.chapters.length) {
    el('range-info').textContent = '请在目录编号范围内选择起止项。';
    return;
  }
  let paid = 0;
  let locked = 0;
  for (let i = first - 1; i < last; i++) {
    if (book.chapters[i].paid) paid++;
    else if (book.chapters[i].locked) locked++;
  }
  const mode = el('mode').value;
  el('key-settings').hidden = mode !== 'full';
  el('oi-settings').hidden = mode !== 'oi';
  el('browser-settings').hidden = mode !== 'browser';
  const out = ['已选 ' + (last - first + 1) + ' 项'];
  if (locked) out.push(locked + ' 项网页受限');
  if (paid) out.push(paid + ' 项标记为需购买');
  el('range-info').textContent = out.join(' · ');
}

function showBook(result) {
  book = result;
  el('book-title').textContent = book.title;
  el('author').textContent = book.author;
  const locked = book.chapters.filter(chapter => chapter.locked).length;
  el('chapter-count').textContent = book.chapters.length + ' 项' + (locked ? ' · ' + locked + ' 项带锁' : '');
  el('official').href = book.url;
  for (const id of ['first', 'last']) {
    const input = el(id);
    input.max = book.chapters.length;
    input.value = book.selected || (id === 'first' ? 1 : book.chapters.length);
  }
  const preview = book.preview || book.previewError;
  el('preview').textContent = preview || '';
  el('preview-box').hidden = !preview;
  el('preview-box').open = Boolean(preview);
  el('catalog-box').open = false;
  el('catalog').replaceChildren();
  catalogPage = book.selected ? Math.floor((book.selected - 1) / catalogPageSize) : 0;
  message('range-error', '');
  rangeInfo();
  el('book').hidden = false;
}

function renderCatalog() {
  if (!book || !el('catalog-box').open) return;
  const first = catalogPage * catalogPageSize;
  const end = Math.min(first + catalogPageSize, book.chapters.length);
  const rows = document.createDocumentFragment();
  for (let i = first; i < end; i++) {
    const chapter = book.chapters[i];
    const row = document.createElement('tr');
    if (book.selected === i + 1) row.className = 'selected';
    row.insertCell().textContent = i + 1;
    const link = document.createElement('a');
    link.href = 'https://fanqienovel.com/reader/' + chapter.id;
    link.target = '_blank';
    link.rel = 'noreferrer';
    link.textContent = chapter.title;
    row.insertCell().append(link);
    const status = row.insertCell();
    status.textContent = chapter.paid ? '需购买' : (chapter.locked ? '受限' : '可尝试');
    status.className = chapter.paid || chapter.locked ? 'state-locked' : 'state-open';
    rows.append(row);
  }
  el('catalog').replaceChildren(rows);
  el('catalog').closest('.catalog').scrollTop = 0;
  el('catalog-prev').disabled = first === 0;
  el('catalog-next').disabled = end === book.chapters.length;
  el('catalog-page').textContent = (first + 1) + '–' + end + ' / ' + book.chapters.length + ' 项';
  el('catalog-controls').hidden = book.chapters.length <= catalogPageSize;
}

el('catalog-box').addEventListener('toggle', renderCatalog);
el('catalog-prev').addEventListener('click', () => { catalogPage--; renderCatalog(); });
el('catalog-next').addEventListener('click', () => { catalogPage++; renderCatalog(); });

el('lookup').addEventListener('submit', async event => {
  event.preventDefault();
  if (running) return;
  const input = el('source');
  const button = el('load');
  button.disabled = true;
  input.disabled = true;
  el('book').hidden = true;
  button.textContent = '正在加载…';
  message('lookup-error', '');
  try {
    showBook(await api('book', {url:input.value}));
  } catch (error) {
    message('lookup-error', error.message);
  } finally {
    input.disabled = false;
    button.disabled = false;
    button.textContent = '加载目录';
  }
});

for (const id of ['first','last','mode']) el(id).addEventListener('input', rangeInfo);
el('select-all').addEventListener('click', () => {
  el('first').value = 1;
  el('last').value = book.chapters.length;
  rangeInfo();
});

function showStatus(job) {
  if (job.state === 'idle') return;
  running = job.state === 'running';
  for (const id of ['source','load','first','last','select-all','start','mode','key']) el(id).disabled = running;
  el('job').hidden = false;
  const total = job.end - job.start + 1;
  el('job-title').textContent = running ? '正在下载' : ({finished:'下载处理完成', stopped:'下载已停止', blocked:'下载已暂停'}[job.state]);
  el('counts').textContent = job.done + ' / ' + total + ' 项';
  el('progress').max = total;
  el('progress').value = job.done;
  const summary = job.title + ' · 已收录 ' + job.saved + ' 章' + (job.cached ? '（其中 ' + job.cached + ' 章来自缓存）' : '') +
    ' · 跳过 ' + job.locked + ' 项 · 失败 ' + job.failed + ' 项';
  if (el('summary').textContent !== summary) el('summary').textContent = summary;
  el('current').textContent = job.message || job.current || (running ? '准备下载…' : '');
  const issues = job.issues || [];
  el('issues-box').hidden = !issues.length;
  el('issues-title').textContent = '未收录 ' + (job.locked + job.failed) + ' 项' +
    (job.locked + job.failed > issues.length ? '（显示前 ' + issues.length + ' 项）' : '');
  if (el('issues').childElementCount !== issues.length || job.done === 0) {
    el('issues').replaceChildren();
    for (const issue of issues) {
      const entry = document.createElement('li');
      entry.value = issue.number;
      entry.textContent = issue.title + '（' + issue.reason + '）';
      el('issues').append(entry);
    }
  }
  el('stop').hidden = !running;
  el('download').hidden = running || !job.saved;
  el('download').textContent = job.wholeBook && job.saved === total ? '保存全书 TXT' : '保存 TXT';
  el('download-actions').hidden = el('stop').hidden && el('download').hidden;
}

async function refresh() {
  clearTimeout(polling);
  if (refreshQueued || exiting) return;
  refreshQueued = true;
  try {
    const status = await api('status');
    if (exiting) return;
    showStatus(status);
    failedPolls = 0;
    message('exit-note', '');
  } catch (_) {
    if (!exiting) {
      failedPolls++;
      message('exit-note', failedPolls < 3 ? '正在重连本地程序…' : '连接已断开。如需继续，请重新打开 FanqieTXT。');
    }
  } finally {
    refreshQueued = false;
    if (!exiting && failedPolls < 3) {
      const wait = failedPolls ? 2000 * failedPolls : running && !document.hidden ? 1100 : 30000;
      polling = setTimeout(refresh, wait);
    }
  }
}

document.addEventListener('visibilitychange', () => {
  if (!document.hidden && !exiting) {
    failedPolls = 0;
    refresh();
  }
});

el('range-form').addEventListener('submit', async event => {
  event.preventDefault();
  if (running || !book) return;
  message('range-error', '');
  el('start').disabled = true;
  try {
    const job = await api('start', {revision:book.revision,
      start:el('first').valueAsNumber, end:el('last').valueAsNumber,
      mode:el('mode').value, key:el('mode').value === 'full' ? el('key').value : ''});
    el('key').value = '';
    showStatus(job);
    el('job').scrollIntoView({block:'nearest', behavior:'smooth'});
    clearTimeout(polling);
    refresh();
  } catch (error) {
    el('start').disabled = false;
    message('range-error', error.message);
  }
});

el('stop').addEventListener('click', async () => {
  el('stop').disabled = true;
  try {
    showStatus(await api('stop', {}));
  } catch (error) {
    el('current').textContent = error.message;
  } finally {
    el('stop').disabled = false;
  }
});

el('browser-login').addEventListener('click', async () => {
  const button = el('browser-login');
  button.disabled = true;
  message('browser-note', '正在打开独立 Chrome 窗口…');
  try {
    await api('browser', {});
    message('browser-note', '请在独立窗口登录番茄。确认能够打开完整章节后，返回这里开始下载。');
  } catch (error) {
    message('browser-note', error.message);
  } finally {
    button.disabled = false;
  }
});

async function checkUpdate(manual) {
  const check = el('check-update');
  if (check.disabled || exiting) return;
  check.disabled = true;
  if (manual) message('update-note', '正在查询 GitHub 发布版本…');
  try {
    const update = await api('update');
    if (exiting) return;
    const upgrade = update.available;
    if (upgrade) {
      const link = el('update-link');
      link.href = update.url || update.page;
      link.textContent = update.url ? '下载新版' : '查看发布页';
      link.hidden = false;
      message('update-note', '发现新版 v' + update.latest);
    } else if (manual) {
      message('update-note', update.latest ? '当前已是最新版本。' : 'GitHub 暂无正式发布。');
    }
  } catch (error) {
    if (manual && !exiting) message('update-note', error.message);
  } finally {
    check.disabled = false;
  }
}

el('check-update').addEventListener('click', () => checkUpdate(true));
el('quit').addEventListener('click', async () => {
  if (exiting || (running && !window.confirm('退出会停止当前下载，已取得的章节会保留。继续退出？'))) return;
  exiting = true;
  el('quit').disabled = true;
  clearTimeout(polling);
  try {
    await api('quit', {});
    el('key').value = '';
    for (const section of document.querySelectorAll('main section')) section.hidden = true;
    el('exit-controls').hidden = true;
    message('update-note', '');
    message('exit-note', '本地程序正在退出，可以关闭这个标签页。');
  } catch (error) {
    exiting = false;
    el('quit').disabled = false;
    message('exit-note', error.message);
    polling = setTimeout(refresh, 2000);
  }
});

refresh();
setTimeout(() => checkUpdate(false), 1500);
