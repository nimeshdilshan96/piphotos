// PiPhotos standalone Settings page. Vanilla JS, no build step.
(() => {
  'use strict';

  const COL_KEY = 'piphotos.columns';
  const ORDER_KEY = 'piphotos.order';
  const VALID_COLS = new Set(['3', '4', '6', '8']);

  const $ = (id) => document.getElementById(id);
  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  };

  const parseTaken = (s) => new Date(s);
  const dayKey = (d) => d.getFullYear() * 10000 + (d.getMonth() + 1) * 100 + d.getDate();
  const fmtShortDate = new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short' });
  const fmtTime = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' });

  function fmtSize(bytes) {
    if (bytes >= 1e9) return (bytes / 1e9).toFixed(1) + ' GB';
    if (bytes >= 1e6) return (bytes / 1e6).toFixed(1) + ' MB';
    if (bytes >= 1e3) return Math.round(bytes / 1e3) + ' KB';
    return bytes + ' B';
  }

  async function getJSON(url) {
    const res = await fetch(url, { cache: 'no-store' });
    if (!res.ok) {
      const err = new Error(url + ': ' + res.status);
      err.status = res.status;
      throw err;
    }
    return res.json();
  }

  const nav = document.querySelector('header nav');
  nav?.addEventListener('click', () => nav.classList.remove('open'));

  // ---------- Display preferences (persisted in localStorage) ----------

  const columnsSel = $('columns');
  const orderSel = $('order');
  try {
    const savedCol = localStorage.getItem(COL_KEY) || '';
    columnsSel.value = VALID_COLS.has(savedCol) ? savedCol : '';
    const savedOrder = localStorage.getItem(ORDER_KEY) || 'newest';
    orderSel.value = savedOrder === 'oldest' ? 'oldest' : 'newest';
  } catch { /* storage disabled */ }

  columnsSel.addEventListener('change', () => {
    try {
      if (VALID_COLS.has(columnsSel.value)) localStorage.setItem(COL_KEY, columnsSel.value);
      else localStorage.removeItem(COL_KEY);
    } catch { /* ignore */ }
  });
  orderSel.addEventListener('change', () => {
    try {
      localStorage.setItem(ORDER_KEY, orderSel.value === 'oldest' ? 'oldest' : 'newest');
    } catch { /* ignore */ }
  });

  // ---------- Backup status ----------

  async function loadStatus() {
    try {
      const s = await getJSON('/api/status');
      const b = $('backup');
      if (!s.lastBackup) { b.hidden = true; return; }
      const d = parseTaken(s.lastBackup);
      const sameDay = dayKey(d) === dayKey(new Date());
      b.textContent = 'Last backup ' + (sameDay ? fmtTime.format(d) : fmtShortDate.format(d));
      b.hidden = false;
    } catch { /* label stays hidden */ }
  }

  // ---------- Background jobs ----------

  const jobNames = {
    metadata: 'Photo metadata', exif: 'Photo metadata', preview: 'Previews',
    location: 'Locations', places: 'Locations', geocode: 'Locations',
    duplicates: 'Duplicate checks', hash: 'File hashes', fingerprint: 'Fingerprints',
    tags: 'Photo tags', faces: 'Faces', maintenance: 'Maintenance', backup: 'State backup',
  };
  const phases = {
    disabled: 'Off', daytime: 'Daytime', overnight: 'Overnight',
    manual: 'Manual run', backfill: 'Backfill', maintenance: 'Maintenance', paused: 'Paused',
  };
  const jobDate = (value) => {
    const d = new Date(value);
    return value && Number.isFinite(d.getTime()) ? fmtShortDate.format(d) + ', ' + fmtTime.format(d) : 'Pending';
  };

  function showProcessing(status) {
    const phase = $('processing-phase');
    const info = $('processing-info');
    info.replaceChildren();
    phase.dataset.state = status?.degraded ? 'paused' : status?.phase || '';
    if (!status || status.degraded || !status.enabled) {
      phase.textContent = !status ? 'Unavailable' : status.degraded ? 'Needs attention' : 'Off';
      info.append(el('p', null, !status ? 'Could not load background job status.' :
        status.degraded ? 'Check the worker configuration and storage on the Pi.' :
        'Background processing is disabled on this server.'));
      return;
    }
    phase.textContent = phases[status.phase] || 'Active';
    if (status.pauseReason) info.append(el('p', null, status.pauseReason.replace(/[_-]/g, ' ')));
    const stats = el('dl');
    const row = (name, value) => {
      const pair = el('div');
      pair.append(el('dt', null, name), el('dd', null, value));
      stats.append(pair);
    };
    if (status.windowStart && status.windowEnd) {
      row('Night window', fmtTime.format(new Date(status.windowStart)) + ' – ' +
        fmtTime.format(new Date(status.windowEnd)));
    }
    row('Last scan', jobDate(status.lastSuccessfulScan));
    row('Indexed photos', status.activePhotos.toLocaleString());
    row('Jobs in last hour', status.processedLastHour.toLocaleString());
    if (status.oldestPendingAt) {
      const minutes = Math.max(0, Math.floor((Date.now() - Date.parse(status.oldestPendingAt)) / 60000));
      row('Oldest waiting job', minutes < 1 ? 'Just queued' :
        minutes < 60 ? minutes + ' min' : Math.floor(minutes / 60) + ' h ' + minutes % 60 + ' min');
    }
    const runs = Array.isArray(status.recentRuns) && status.recentRuns.length
      ? status.recentRuns.slice(0, 3)
      : (status.lastRun ? [status.lastRun] : []);
    for (const run of runs) {
      row(run.date, run.completed + ' completed · ' + run.failed + ' failed');
    }
    row('State backup', status.backupConfigured ? jobDate(status.backupAt) : 'Not configured');
    for (const disk of status.storage || []) {
      const gb = (bytes) => (bytes / 1e9).toLocaleString(undefined, { maximumFractionDigits: 1 });
      row(disk.volume + ' space', gb(disk.freeBytes) + ' of ' + gb(disk.totalBytes) + ' GB free');
    }
    info.append(stats);
    const groups = new Map();
    for (const { type, status: st, count } of status.jobs || []) {
      if (!groups.has(type)) groups.set(type, []);
      groups.get(type).push(count.toLocaleString() + ' ' + st.replaceAll('_', ' '));
    }
    if (!groups.size) {
      info.append(el('p', null, 'No jobs recorded yet.'));
      return;
    }
    const list = el('ul');
    for (const [type, counts] of groups) {
      const item = el('li', null, jobNames[type] || type.replaceAll('_', ' '));
      item.append(el('span', null, counts.join(' · ')));
      list.append(item);
    }
    info.append(list);
  }

  let processingTimer, processingRequest;
  function pollProcessing() {
    clearTimeout(processingTimer);
    processingRequest?.abort();
    if (document.hidden) return;
    const request = processingRequest = new AbortController();
    fetch('/api/processing/status', { cache: 'no-store', signal: request.signal })
      .then((res) => { if (!res.ok) throw new Error('Status unavailable'); return res.json(); })
      .then((status) => {
        if (!request.signal.aborted) showProcessing(status);
        if (!request.signal.aborted) processingTimer = setTimeout(pollProcessing, 15000);
      })
      .catch(() => {
        if (!request.signal.aborted) showProcessing(null);
        if (!request.signal.aborted) processingTimer = setTimeout(pollProcessing, 15000);
      });
  }
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) pollProcessing();
  });

  // ---------- Trash ----------

  let trashData = { items: [] };
  async function refreshTrashCount() {
    try {
      const data = await getJSON('/api/trash');
      trashData = data || { items: [] };
      const count = (trashData.items || []).length;
      const btn = $('trash-btn');
      if (btn) btn.textContent = count > 0 ? 'Trash (' + count + ')' : 'Trash';
    } catch { /* ignore */ }
  }

  (() => {
    const dialog = $('trash-dialog');
    const btn = $('trash-btn');
    const list = $('trash-list');
    const closeBtn = $('trash-close');
    const emptyBtn = $('trash-empty');

    function render() {
      const items = trashData.items || [];
      if (emptyBtn) emptyBtn.hidden = items.length === 0;
      if (!items.length) {
        list.replaceChildren(el('p', 'dup-empty', 'Trash is empty.'));
        return;
      }
      const grid = el('div', 'trash-grid');
      for (const it of items) {
        const card = el('div', 'trash-card');
        const im = el('img');
        im.alt = '';
        im.loading = 'lazy';
        im.src = it.thumb;
        const actions = el('div', 'trash-actions');
        const restoreBtn = el('button', null, 'Restore');
        restoreBtn.type = 'button';
        restoreBtn.addEventListener('click', async () => {
          restoreBtn.disabled = true;
          try {
            const res = await fetch('/api/trash/' + encodeURIComponent(it.id) + '/restore', { method: 'POST' });
            if (!res.ok) throw new Error('Restore failed');
            await refreshTrashCount();
            render();
          } catch (err) {
            alert(err.message || 'Could not restore photo');
            restoreBtn.disabled = false;
          }
        });
        const delBtn = el('button', 'trash-del', 'Delete');
        delBtn.type = 'button';
        delBtn.addEventListener('click', async () => {
          if (!confirm('Permanently delete "' + it.name + '"? This cannot be undone.')) return;
          delBtn.disabled = true;
          try {
            const res = await fetch('/api/trash/' + encodeURIComponent(it.id), { method: 'DELETE' });
            if (!res.ok) throw new Error('Delete failed');
            await refreshTrashCount();
            render();
          } catch (err) {
            alert(err.message || 'Could not delete photo');
            delBtn.disabled = false;
          }
        });
        actions.append(restoreBtn, delBtn);
        card.append(
          im,
          el('span', 'dup-card-name', it.name),
          el('span', 'dup-card-meta', fmtSize(it.size)),
          actions,
        );
        grid.append(card);
      }
      list.replaceChildren(grid);
    }

    btn.addEventListener('click', async () => {
      list.replaceChildren(el('p', 'dup-empty', 'Loading Trash…'));
      dialog.showModal();
      await refreshTrashCount();
      render();
    });
    emptyBtn?.addEventListener('click', async () => {
      const n = (trashData.items || []).length;
      if (!n) return;
      if (!confirm('Permanently delete all ' + n + (n === 1 ? ' item' : ' items') + ' in Trash? This cannot be undone.')) return;
      emptyBtn.disabled = true;
      try {
        const res = await fetch('/api/trash/empty', { method: 'POST' });
        if (!res.ok) throw new Error('Could not empty Trash');
        await refreshTrashCount();
        render();
      } catch (err) {
        alert(err.message || 'Could not empty Trash');
      } finally {
        emptyBtn.disabled = false;
      }
    });
    closeBtn?.addEventListener('click', () => dialog.close());
    dialog.addEventListener('click', (e) => {
      if (e.target === dialog) dialog.close();
    });
  })();

  // ---------- Duplicates (read-only) ----------

  let dupState = 'unknown';
  let dupData = { state: 'disabled', groups: [] };
  async function refreshDuplicates() {
    try {
      const data = await getJSON('/api/duplicates');
      dupData = data || { state: 'unavailable', groups: [] };
      dupState = dupData.state || 'unavailable';
    } catch {
      dupData = { state: 'unavailable', groups: [] };
      dupState = 'unavailable';
    }
    const btn = $('duplicates-btn');
    if (dupState === 'ready') {
      const count = (dupData.groups || []).length;
      btn.textContent = 'Duplicates (' + count.toLocaleString() + ')';
      btn.hidden = false;
    } else {
      btn.hidden = true;
    }
  }

  (() => {
    const dialog = $('duplicates-dialog');
    const btn = $('duplicates-btn');
    const list = $('dup-list');
    const closeBtn = $('dup-close');

    async function render() {
      const groups = dupData.groups || [];
      if (!groups.length) {
        list.replaceChildren(el('p', 'dup-empty', 'No duplicate candidates found.'));
        return;
      }
      let byId = new Map();
      try {
        const all = await getJSON('/api/photos');
        for (const p of all.photos || []) byId.set(p.id, p);
      } catch { /* fall back to photo IDs */ }
      const sections = groups.map((g) => {
        const sec = el('div', 'dup-group');
        const label = g.method === 'exact' ? 'Exact copy' : 'Similar';
        const badge = el('span', 'dup-badge', label + ' · ' + g.photos.length + ' photos');
        badge.dataset.method = g.method;
        const row = el('div', 'dup-row');
        for (const id of g.photos) {
          const p = byId.get(id);
          const card = el('a', 'dup-card');
          card.href = '/#photo=' + encodeURIComponent(id);
          const im = el('img');
          im.alt = '';
          im.loading = 'lazy';
          im.src = p ? p.thumb : '/api/photos/' + encodeURIComponent(id) + '/thumb';
          const name = el('span', 'dup-card-name', p ? p.name : id);
          const metaText = p ? [p.width + '×' + p.height, fmtSize(p.size)].join(' · ') : '';
          card.append(im, name, el('span', 'dup-card-meta', metaText));
          row.append(card);
        }
        sec.append(badge, row);
        return sec;
      });
      list.replaceChildren(...sections);
    }

    btn.addEventListener('click', async () => {
      await refreshDuplicates();
      if (dupState !== 'ready') return;
      dialog.showModal();
      list.replaceChildren(el('p', 'dup-empty', 'Loading…'));
      await render();
    });
    closeBtn.addEventListener('click', () => dialog.close());
    dialog.addEventListener('click', (e) => {
      if (e.target === dialog) dialog.close();
    });
  })();

  // ---------- Upload ----------

  (() => {
    const card = $('upload-card');
    const input = $('file-input');
    let busy = false;

    function send(file, onProgress) {
      return new Promise((resolve) => {
        const xhr = new XMLHttpRequest();
        const form = new FormData();
        form.append('file', file, file.name);
        xhr.open('POST', '/api/upload');
        xhr.responseType = 'json';
        xhr.upload.onprogress = (e) => { if (e.lengthComputable) onProgress(e.loaded / e.total); };
        xhr.onload = () => {
          const body = xhr.response || {};
          if (xhr.status >= 200 && xhr.status < 300) resolve({ ok: true });
          else if (xhr.status === 413) resolve({ ok: false, error: 'too large' });
          else if (xhr.status === 415) resolve({ ok: false, error: 'not a supported image' });
          else resolve({ ok: false, error: body.error || 'failed (' + xhr.status + ')' });
        };
        xhr.onerror = () => resolve({ ok: false, error: 'connection lost' });
        xhr.send(form);
      });
    }

    function setProgress(fraction) {
      const pct = Math.round(Math.max(0, Math.min(1, fraction)) * 100);
      $('uc-fill').style.width = pct + '%';
      $('uc-bar').setAttribute('aria-valuenow', String(pct));
    }

    async function run(files) {
      if (busy || !files.length) return;
      busy = true;
      const total = files.reduce((n, f) => n + f.size, 0) || 1;
      let done = 0;
      const failed = [];
      card.hidden = false;
      $('uc-dismiss').hidden = true;
      $('uc-hint').textContent = 'Thumbnails appear as the Pi finishes them. HEIC takes a few seconds each.';
      setProgress(0);

      for (let i = 0; i < files.length; i++) {
        const f = files[i];
        $('uc-title').textContent = 'Uploading ' + (i + 1) + ' of ' + files.length;
        $('uc-file').textContent = f.name + ' · ' + fmtSize(f.size);
        const res = await send(f, (frac) => setProgress((done + frac * f.size) / total));
        done += f.size;
        setProgress(done / total);
        if (!res.ok) failed.push(f.name + ': ' + res.error);
      }

      busy = false;
      input.value = '';
      if (failed.length) {
        const ok = files.length - failed.length;
        $('uc-title').textContent = ok + ' of ' + files.length + ' uploaded';
        $('uc-file').textContent = '';
        $('uc-hint').textContent = 'Not uploaded — ' + failed.join('; ');
        $('uc-dismiss').hidden = false;
      } else {
        $('uc-title').textContent = 'Uploaded ' + files.length + (files.length === 1 ? ' photo' : ' photos');
        $('uc-file').textContent = '';
        setTimeout(() => { if (!busy) card.hidden = true; }, 4000);
      }
      pollProcessing();
    }

    input.addEventListener('change', () => run([...input.files]));
    $('uc-dismiss').addEventListener('click', () => { card.hidden = true; });
  })();

  // ---------- Start ----------

  loadStatus();
  refreshTrashCount();
  refreshDuplicates();
  pollProcessing();
})();
