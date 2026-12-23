// PiPhotos unified Settings hub (/settings). Vanilla JS, no build step.
(() => {
  'use strict';

  const COL_KEY = 'piphotos.columns';
  const ORDER_KEY = 'piphotos.order';
  const VALID_COLS = new Set(['3', '4', '6', '8']);
  const VALID_TABS = new Set(['general', 'files', 'people', 'trash', 'duplicates', 'jobs']);

  const $ = (id) => document.getElementById(id);
  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  };
  const icon = (name, cls) => {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('class', 'icon' + (cls ? ' ' + cls : ''));
    svg.setAttribute('aria-hidden', 'true');
    const use = document.createElementNS(ns, 'use');
    use.setAttribute('href', '#i-' + name);
    svg.appendChild(use);
    return svg;
  };

  const parseTaken = (s) => new Date(s);
  const dayKey = (d) => d.getFullYear() * 10000 + (d.getMonth() + 1) * 100 + d.getDate();
  const fmtShortDate = new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short' });
  const fmtTime = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' });

  function fmtSize(bytes) {
    if (bytes >= 1e12) return (bytes / 1e12).toFixed(2) + ' TB';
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

  async function postJSON(url, body) {
    const res = await fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {}),
    });
    if (!res.ok) throw new Error('Request failed');
    return res.json();
  }

  const topNav = document.querySelector('header nav');
  topNav?.addEventListener('click', () => topNav.classList.remove('open'));

  // ---------- Sidebar summary state ----------

  const summary = {
    host: 'PiPhotos library',
    photos: null,
    freeBytes: null,
    backup: '',
    backupDrive: null,
  };

  function renderSidebarSummary() {
    $('summary-host').textContent = summary.host;
    const parts = [];
    if (summary.photos != null) parts.push(summary.photos.toLocaleString() + (summary.photos === 1 ? ' photo' : ' photos'));
    if (summary.freeBytes != null) parts.push(fmtSize(summary.freeBytes) + ' free');
    $('summary-stats').textContent = parts.length ? parts.join(' · ') : 'Library ready';
    const b = $('summary-backup');
    if (summary.backup) {
      b.textContent = 'Last backup: ' + summary.backup;
      b.hidden = false;
    } else {
      b.hidden = true;
    }

    const bdCard = $('sidebar-backup');
    if (bdCard) {
      const bd = summary.backupDrive;
      if (!bd) {
        bdCard.hidden = true;
      } else {
        const m = bd.mirror || null;
        const running = m && m.status === 'running';
        $('backup-drive-name').textContent = bd.name;
        if (running) {
          $('backup-drive-stats').textContent = 'Syncing…' + (bd.freeBytes ? ' · ' + fmtSize(bd.freeBytes) + ' free' : '');
        } else if (bd.mounted) {
          $('backup-drive-stats').textContent = 'Mounted' + (bd.totalBytes ? ' · ' + fmtSize(bd.freeBytes || 0) + ' free' : '');
        } else {
          $('backup-drive-stats').textContent = 'Offline · Unmounted';
        }
        if (running) {
          $('backup-drive-mirror').textContent = 'Mirroring now…';
        } else if (m && m.status === 'ok') {
          $('backup-drive-mirror').textContent = 'Last mirror: ' + jobDate(m.completedAt);
        } else if (m && m.status === 'failed') {
          $('backup-drive-mirror').textContent = 'Last mirror failed';
        } else {
          $('backup-drive-mirror').textContent = 'Scheduled: 05:10 daily';
        }
        bdCard.hidden = false;
      }
    }
  }

  // ---------- Tabs (synced with URL hash) ----------

  let activeTab = 'general';
  function readTabFromHash() {
    const h = location.hash.replace(/^#/, '');
    return VALID_TABS.has(h) ? h : 'general';
  }

  function setTab(tab, updateHash) {
    if (!VALID_TABS.has(tab)) tab = 'general';
    activeTab = tab;
    if (updateHash) {
      history.replaceState(null, '', tab === 'general' ? location.pathname : '#' + tab);
    }
    for (const btn of document.querySelectorAll('.gs-side-link')) {
      btn.classList.toggle('active', btn.dataset.tab === tab);
      if (btn.dataset.tab === tab) btn.setAttribute('aria-current', 'true');
      else btn.removeAttribute('aria-current');
    }
    for (const pane of document.querySelectorAll('.gs-pane')) {
      pane.classList.toggle('active', pane.id === 'pane-' + tab);
    }
    if (tab === 'files' && !treeData) loadTree(false);
    if (tab === 'people') renderPeopleListOrActive();
    if (tab === 'trash') renderTrash();
    if (tab === 'duplicates') renderDuplicates();
    if (tab === 'jobs') pollProcessing();
  }

  for (const btn of document.querySelectorAll('.gs-side-link')) {
    btn.addEventListener('click', () => setTab(btn.dataset.tab, true));
  }
  window.addEventListener('hashchange', () => setTab(readTabFromHash(), false));

  // ---------- General: Chip selectors (localStorage) ----------

  function bindChips(containerId, initial, onSelect) {
    const group = $(containerId);
    if (!group) return;
    const buttons = [...group.querySelectorAll('.gs-chip')];
    const apply = (val) => {
      for (const b of buttons) {
        const active = b.dataset.value === val;
        b.setAttribute('role', 'radio');
        b.setAttribute('aria-checked', active ? 'true' : 'false');
        b.classList.toggle('active', active);
      }
    };
    apply(initial);
    for (const b of buttons) {
      b.addEventListener('click', () => {
        const val = b.dataset.value || '';
        apply(val);
        onSelect(val);
      });
    }
  }

  let savedCol = '';
  let savedOrder = 'newest';
  try {
    const rawCol = localStorage.getItem(COL_KEY) || '';
    savedCol = VALID_COLS.has(rawCol) ? rawCol : '';
    savedOrder = localStorage.getItem(ORDER_KEY) === 'oldest' ? 'oldest' : 'newest';
  } catch { /* storage disabled */ }

  bindChips('columns', savedCol, (val) => {
    try {
      if (VALID_COLS.has(val)) localStorage.setItem(COL_KEY, val);
      else localStorage.removeItem(COL_KEY);
    } catch { /* ignore */ }
  });
  bindChips('order', savedOrder, (val) => {
    try {
      localStorage.setItem(ORDER_KEY, val === 'oldest' ? 'oldest' : 'newest');
    } catch { /* ignore */ }
  });

  // ---------- General: Upload ----------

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
      loadStatus();
      pollProcessing();
      if (treeData) loadTree(true);
    }

    input.addEventListener('change', () => run([...input.files]));
    $('uc-dismiss').addEventListener('click', () => { card.hidden = true; });
  })();

  // ---------- Files: warm monochrome space card + connector-line tree ----------

  const spaceBox = $('files-space');
  const treeBox = $('files-tree');
  const filesRefreshBtn = $('files-refresh');
  const filesRootLabel = $('files-root-label');
  let treeData = null;
  const expanded = new Set(['']);
  const dirCache = new Map();
  const loadingDirs = new Set();

  function renderSpace() {
    if (!treeData?.disk) { spaceBox.replaceChildren(); return; }
    const { totalBytes, usedBytes, freeBytes } = treeData.disk;
    const total = totalBytes || 1;
    const pct = Math.min(100, Math.round((usedBytes / total) * 100));

    const meta = el('div', 'gs-space-meta');
    meta.append(
      el('strong', null, fmtSize(freeBytes) + ' available'),
      el('span', null, fmtSize(usedBytes) + ' used of ' + fmtSize(totalBytes) + ' (' + pct + '%)'),
    );
    const track = el('div', 'gs-space-track');
    track.setAttribute('role', 'progressbar');
    track.setAttribute('aria-label', 'Disk space used');
    track.setAttribute('aria-valuemin', '0');
    track.setAttribute('aria-valuemax', '100');
    track.setAttribute('aria-valuenow', String(pct));
    const fill = el('div', 'gs-space-fill');
    fill.style.width = Math.max(usedBytes > 0 ? 1 : 0, pct) + '%';
    track.append(fill);
    spaceBox.replaceChildren(meta, track);
  }

  async function ensureDirLoaded(p) {
    if (dirCache.has(p) || loadingDirs.has(p)) return;
    loadingDirs.add(p);
    try {
      const data = await getJSON('/api/storage/dir?path=' + encodeURIComponent(p));
      const files = (data.entries || []).filter((e) => !e.isDir);
      dirCache.set(p, {
        files,
        totalFiles: data.totalFiles || files.length,
        truncated: !!data.truncated,
      });
    } catch {
      dirCache.set(p, { files: [], totalFiles: 0, truncated: false, error: true });
    } finally {
      loadingDirs.delete(p);
      renderTree();
    }
  }

  function buildTreeNode(node, isRoot) {
    const li = document.createElement('li');
    li.className = isRoot ? 'gs-t-root' : 'gs-t-item';
    li.setAttribute('role', 'treeitem');

    const isOpen = expanded.has(node.path);
    const canExpand = !node.unreadable && (((node.children || []).length > 0) || node.directFiles > 0);
    if (canExpand) li.setAttribute('aria-expanded', isOpen ? 'true' : 'false');

    const line = el('div', 'gs-t-line');
    const btn = el('button', 'gs-t-btn' + (isRoot ? ' root' : ''));
    btn.type = 'button';
    if (!isRoot) {
      btn.append(icon(node.unreadable ? 'lock' : 'folder', 'gs-t-ico ' + (node.unreadable ? 'lock' : 'folder')));
    }
    btn.append(el('span', 'gs-t-label', node.name));
    if (canExpand) {
      btn.title = isOpen ? 'Collapse' : 'Expand';
      btn.addEventListener('click', () => {
        if (expanded.has(node.path)) {
          expanded.delete(node.path);
          renderTree();
        } else {
          expanded.add(node.path);
          renderTree();
          if (node.directFiles > 0) ensureDirLoaded(node.path);
        }
      });
    } else {
      btn.disabled = true;
    }
    line.append(btn);

    if (node.unreadable) {
      line.append(el('span', 'gs-t-lock', 'restricted'));
    } else {
      if (node.files > 0 && !isRoot) {
        line.append(el('span', 'gs-t-count', node.files.toLocaleString()));
      }
      line.append(el('span', 'gs-t-size', fmtSize(node.size)));
    }
    li.append(line);

    if (isOpen && canExpand) {
      const ul = document.createElement('ul');
      ul.setAttribute('role', 'group');

      const children = [...(node.children || [])].sort((a, b) =>
        a.name.toLowerCase().localeCompare(b.name.toLowerCase())
      );
      for (const child of children) ul.append(buildTreeNode(child, false));

      if (node.directFiles > 0) {
        const cached = dirCache.get(node.path);
        if (!cached) {
          ul.append(el('li', 'gs-t-item gs-t-meta-item', 'Loading files…'));
          if (!loadingDirs.has(node.path)) ensureDirLoaded(node.path);
        } else {
          const files = [...cached.files].sort((a, b) =>
            a.name.toLowerCase().localeCompare(b.name.toLowerCase())
          );
          for (const f of files) {
            const fli = el('li', 'gs-t-item');
            fli.setAttribute('role', 'treeitem');
            const fline = el('div', 'gs-t-line');
            const labelEl = f.photoId ? el('a', 'gs-t-file-link') : el('span', 'gs-t-file');
            if (f.photoId) labelEl.href = '/#photo=' + encodeURIComponent(f.photoId);
            labelEl.append(icon('file', 'gs-t-ico file'), el('span', 'gs-t-label', f.name));
            fline.append(labelEl, el('span', 'gs-t-size', fmtSize(f.size)));
            fli.append(fline);
            ul.append(fli);
          }
          if (cached.truncated) {
            const extra = cached.totalFiles - cached.files.length;
            ul.append(el('li', 'gs-t-item gs-t-meta-item', '… and ' + extra.toLocaleString() + ' more files'));
          }
        }
      }
      li.append(ul);
    }
    return li;
  }

  function renderTree() {
    if (!treeData?.root) { treeBox.replaceChildren(); return; }
    const ul = document.createElement('ul');
    ul.append(buildTreeNode(treeData.root, true));
    treeBox.replaceChildren(ul);
  }

  async function loadTree(force) {
    if (filesRefreshBtn) filesRefreshBtn.disabled = true;
    if (force) dirCache.clear();
    if (!treeData && activeTab === 'files') {
      treeBox.replaceChildren(el('p', 'gs-hint', 'Loading file structure…'));
    }
    try {
      treeData = await getJSON(force ? '/api/storage?refresh=1' : '/api/storage');
      if (treeData.rootName) {
        filesRootLabel.textContent = ' on ' + treeData.rootName;
        summary.host = treeData.rootName;
      }
      if (treeData.disk) {
        summary.freeBytes = treeData.disk.freeBytes;
        const badge = $('badge-files');
        badge.textContent = fmtSize(treeData.disk.freeBytes);
        badge.hidden = false;
      }
      renderSidebarSummary();
      renderSpace();
      renderTree();
    } catch {
      if (activeTab === 'files') {
        spaceBox.replaceChildren();
        treeBox.replaceChildren(el('p', 'gs-hint', 'Could not load storage information.'));
      }
    } finally {
      if (filesRefreshBtn) filesRefreshBtn.disabled = false;
    }
  }
  filesRefreshBtn?.addEventListener('click', () => loadTree(true));

  // ---------- People (opt-in via PIPHOTOS_PEOPLE=true) ----------

  let peopleData = { state: 'disabled', people: [] };
  let activePersonId = 0;

  async function refreshPeople(showDetailId) {
    try {
      const data = await getJSON('/api/people');
      peopleData = data || { state: 'unavailable', people: [] };
    } catch {
      peopleData = { state: 'unavailable', people: [] };
    }
    const sideBtn = $('side-people');
    const badge = $('badge-people');
    if (peopleData.state === 'ready') {
      sideBtn.hidden = false;
      const n = (peopleData.people || []).length;
      badge.textContent = n.toLocaleString();
      badge.hidden = false;
    } else {
      sideBtn.hidden = true;
      badge.hidden = true;
    }
    if (activeTab === 'people') {
      if (showDetailId) await openPersonDetail(showDetailId);
      else renderPeopleList();
    }
  }

  function renderPeopleListOrActive() {
    if (activePersonId) openPersonDetail(activePersonId);
    else renderPeopleList();
  }

  function renderPeopleList() {
    activePersonId = 0;
    const listBox = $('people-list');
    const detailBox = $('people-detail');
    detailBox.hidden = true;
    detailBox.replaceChildren();
    listBox.hidden = false;
    const people = peopleData.people || [];
    if (!people.length) {
      listBox.replaceChildren(el('p', 'gs-hint', 'No people detected yet.'));
      return;
    }
    const grid = el('div', 'gs-people-grid');
    for (const pe of people) {
      const card = el('button', 'gs-person-tile');
      card.type = 'button';
      const im = el('img', 'gs-avatar');
      im.alt = '';
      im.loading = 'lazy';
      im.src = '/api/faces/' + encodeURIComponent(pe.coverFace) + '/crop';
      card.append(
        im,
        el('span', 'gs-person-name', pe.name || 'Unnamed'),
        el('span', 'gs-person-count', pe.count + (pe.count === 1 ? ' photo' : ' photos')),
      );
      card.addEventListener('click', () => openPersonDetail(pe.id));
      grid.append(card);
    }
    listBox.replaceChildren(grid);
  }

  async function openPersonDetail(personId) {
    activePersonId = personId;
    const listBox = $('people-list');
    const detailBox = $('people-detail');
    let detail;
    try {
      detail = await getJSON('/api/people/' + encodeURIComponent(personId));
    } catch {
      renderPeopleList();
      return;
    }
    listBox.hidden = true;
    detailBox.hidden = false;

    const topBar = el('div', 'gs-btn-row');
    const backBtn = el('button', 'gs-btn-outline gs-btn-sm', '← All people');
    backBtn.type = 'button';
    backBtn.addEventListener('click', renderPeopleList);
    topBar.append(backBtn);

    if (detail.name) {
      const showLink = el('a', 'gs-btn-outline gs-btn-sm', 'Show in Photos');
      showLink.href = '/#search=' + encodeURIComponent(detail.name);
      topBar.append(showLink);
    }

    const forgetBtn = el('button', 'gs-btn-danger gs-btn-sm', 'Forget person');
    forgetBtn.type = 'button';
    forgetBtn.addEventListener('click', async () => {
      if (!confirm('Forget this person and unlink their faces?')) return;
      await postJSON('/api/people/' + encodeURIComponent(personId), { action: 'forget' });
      await refreshPeople(0);
    });
    topBar.append(forgetBtn);

    const renameForm = el('form', 'gs-people-controls');
    const nameInput = el('input', 'gs-input');
    nameInput.type = 'text';
    nameInput.value = detail.name || '';
    nameInput.placeholder = 'Name this person';
    nameInput.setAttribute('aria-label', 'Person name');
    const saveBtn = el('button', 'gs-btn-primary gs-btn-sm', 'Save');
    saveBtn.type = 'submit';
    renameForm.addEventListener('submit', async (e) => {
      e.preventDefault();
      await postJSON('/api/people/' + encodeURIComponent(personId), { action: 'rename', name: nameInput.value.trim() });
      await refreshPeople(personId);
    });
    renameForm.append(nameInput, saveBtn);

    const controls = [topBar, renameForm];
    const others = (peopleData.people || []).filter((p) => p.id !== personId);
    if (others.length) {
      const mergeRow = el('div', 'gs-people-controls');
      const sel = el('select', 'gs-select');
      sel.setAttribute('aria-label', 'Merge into person');
      for (const o of others) {
        const opt = el('option', null, (o.name || 'Unnamed') + ' (' + o.count + ')');
        opt.value = String(o.id);
        sel.append(opt);
      }
      const mergeBtn = el('button', 'gs-btn-outline gs-btn-sm', 'Merge into');
      mergeBtn.type = 'button';
      mergeBtn.addEventListener('click', async () => {
        const targetId = Number(sel.value);
        if (!targetId) return;
        await postJSON('/api/people/' + encodeURIComponent(personId), { action: 'merge', targetId });
        await refreshPeople(targetId);
      });
      mergeRow.append(sel, mergeBtn);
      controls.push(mergeRow);
    }

    const grid = el('div', 'gs-face-grid');
    for (const face of detail.faces || []) {
      const card = el('div', 'gs-face-tile');
      const link = el('a', 'gs-face-link');
      link.href = '/#photo=' + encodeURIComponent(face.photo);
      const im = el('img', 'gs-face-img');
      im.alt = '';
      im.loading = 'lazy';
      im.src = '/api/faces/' + encodeURIComponent(face.id) + '/crop';
      link.append(im);

      const actions = el('div', 'gs-face-btns');
      if (face.status !== 'confirmed') {
        const cBtn = el('button', null, '✓');
        cBtn.type = 'button';
        cBtn.setAttribute('aria-label', 'Confirm face');
        cBtn.addEventListener('click', async () => {
          await postJSON('/api/faces/' + encodeURIComponent(face.id), { action: 'confirm' });
          await refreshPeople(personId);
        });
        actions.append(cBtn);
      }
      for (const [label, action] of [['Reject', 'reject'], ['Split', 'split'], ['Exclude', 'exclude']]) {
        const b = el('button', null, label);
        b.type = 'button';
        b.addEventListener('click', async () => {
          await postJSON('/api/faces/' + encodeURIComponent(face.id), { action });
          await refreshPeople(personId);
        });
        actions.append(b);
      }
      card.append(link, actions);
      grid.append(card);
    }

    detailBox.replaceChildren(...controls, grid);
  }

  $('people-purge')?.addEventListener('click', async () => {
    if (!confirm('Purge all stored face data, links, and names? This cannot be undone.')) return;
    await postJSON('/api/people/purge', {});
    await refreshPeople(0);
  });

  // ---------- Trash ----------

  let trashData = { items: [] };
  async function refreshTrash() {
    try {
      const data = await getJSON('/api/trash');
      trashData = data || { items: [] };
    } catch { /* keep last */ }
    const count = (trashData.items || []).length;
    const badge = $('badge-trash');
    if (count > 0) {
      badge.textContent = count.toLocaleString();
      badge.hidden = false;
    } else {
      badge.hidden = true;
    }
    if (activeTab === 'trash') renderTrash();
  }

  function renderTrash() {
    const list = $('trash-list');
    const emptyBtn = $('trash-empty');
    const items = trashData.items || [];
    if (emptyBtn) emptyBtn.hidden = items.length === 0;
    if (!items.length) {
      list.replaceChildren(el('p', 'gs-hint', 'Trash is empty.'));
      return;
    }
    const grid = el('div', 'gs-media-grid');
    for (const it of items) {
      const card = el('div', 'gs-media-card');
      const im = el('img', 'gs-media-thumb');
      im.alt = '';
      im.loading = 'lazy';
      im.src = it.thumb;
      const actions = el('div', 'gs-card-actions');
      const restoreBtn = el('button', null, 'Restore');
      restoreBtn.type = 'button';
      restoreBtn.addEventListener('click', async () => {
        restoreBtn.disabled = true;
        try {
          const res = await fetch('/api/trash/' + encodeURIComponent(it.id) + '/restore', { method: 'POST' });
          if (!res.ok) throw new Error('Restore failed');
          await refreshTrash();
        } catch (err) {
          alert(err.message || 'Could not restore photo');
          restoreBtn.disabled = false;
        }
      });
      const delBtn = el('button', 'del', 'Delete');
      delBtn.type = 'button';
      delBtn.addEventListener('click', async () => {
        if (!confirm('Permanently delete "' + it.name + '"? This cannot be undone.')) return;
        delBtn.disabled = true;
        try {
          const res = await fetch('/api/trash/' + encodeURIComponent(it.id), { method: 'DELETE' });
          if (!res.ok) throw new Error('Delete failed');
          await refreshTrash();
        } catch (err) {
          alert(err.message || 'Could not delete photo');
          delBtn.disabled = false;
        }
      });
      actions.append(restoreBtn, delBtn);
      card.append(
        im,
        el('span', 'gs-card-title', it.name),
        el('span', 'gs-card-sub', fmtSize(it.size)),
        actions,
      );
      grid.append(card);
    }
    list.replaceChildren(grid);
  }

  $('trash-empty')?.addEventListener('click', async () => {
    const n = (trashData.items || []).length;
    if (!n) return;
    if (!confirm('Permanently delete all ' + n + (n === 1 ? ' item' : ' items') + ' in Trash? This cannot be undone.')) return;
    const btn = $('trash-empty');
    btn.disabled = true;
    try {
      const res = await fetch('/api/trash/empty', { method: 'POST' });
      if (!res.ok) throw new Error('Could not empty Trash');
      await refreshTrash();
    } catch (err) {
      alert(err.message || 'Could not empty Trash');
    } finally {
      btn.disabled = false;
    }
  });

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
    const sideBtn = $('side-duplicates');
    const badge = $('badge-duplicates');
    if (dupState === 'ready') {
      sideBtn.hidden = false;
      const n = (dupData.groups || []).length;
      badge.textContent = n.toLocaleString();
      badge.hidden = false;
    } else {
      sideBtn.hidden = true;
      badge.hidden = true;
    }
    if (activeTab === 'duplicates') renderDuplicates();
  }

  async function renderDuplicates() {
    const list = $('dup-list');
    const groups = dupData.groups || [];
    if (!groups.length) {
      list.replaceChildren(el('p', 'gs-hint', 'No duplicate candidates found.'));
      return;
    }
    list.replaceChildren(el('p', 'gs-hint', 'Loading…'));
    let byId = new Map();
    try {
      const all = await getJSON('/api/photos');
      for (const p of all.photos || []) byId.set(p.id, p);
    } catch { /* fall back to IDs */ }
    const sections = groups.map((g) => {
      const sec = el('div', 'gs-dup-group');
      const label = g.method === 'exact' ? 'Exact copy' : 'Similar';
      sec.append(el('span', 'gs-pill-tag', label + ' · ' + g.photos.length + ' photos'));
      const row = el('div', 'gs-media-grid');
      for (const id of g.photos) {
        const p = byId.get(id);
        const card = el('a', 'gs-media-card gs-link-card');
        card.href = '/#photo=' + encodeURIComponent(id);
        const im = el('img', 'gs-media-thumb');
        im.alt = '';
        im.loading = 'lazy';
        im.src = p ? p.thumb : '/api/photos/' + encodeURIComponent(id) + '/thumb';
        card.append(
          im,
          el('span', 'gs-card-title', p ? p.name : id),
          el('span', 'gs-card-sub', p ? [p.width + '×' + p.height, fmtSize(p.size)].join(' · ') : ''),
        );
        row.append(card);
      }
      sec.append(row);
      return sec;
    });
    list.replaceChildren(...sections);
  }

  // ---------- Status & Background jobs ----------

  const jobNames = {
    metadata: 'Photo metadata', exif: 'Photo metadata', preview: 'Previews',
    location: 'Locations', places: 'Locations', geocode: 'Locations',
    duplicates: 'Duplicate checks', hash: 'File hashes', fingerprint: 'Fingerprints',
    tags: 'Photo tags', faces: 'Faces', maintenance: 'Maintenance', backup: 'State backup',
  };
  const phases = {
    disabled: 'Off', daytime: 'Daytime', overnight: 'Night',
    manual: 'Manual', backfill: 'Backfill', maintenance: 'Maint.', paused: 'Paused',
  };
  const jobDate = (value) => {
    const d = new Date(value);
    return value && Number.isFinite(d.getTime()) ? fmtShortDate.format(d) + ', ' + fmtTime.format(d) : 'Pending';
  };

  async function loadStatus() {
    try {
      const s = await getJSON('/api/status');
      if (typeof s.photos === 'number') summary.photos = s.photos;
      const b = $('backup');
      if (s.lastBackup) {
        const d = parseTaken(s.lastBackup);
        const sameDay = dayKey(d) === dayKey(new Date());
        summary.backup = sameDay ? fmtTime.format(d) : fmtShortDate.format(d);
        b.textContent = 'Last backup ' + summary.backup;
        b.hidden = false;
      } else {
        b.hidden = true;
      }
      renderSidebarSummary();
    } catch { /* ignore */ }
  }

  let jobsDOM = null;
  let hasActiveJobs = false;

  function ensureJobsDOM(info) {
    if (jobsDOM && info.contains(jobsDOM.kv)) return jobsDOM;
    const pauseEl = el('p', 'gs-hint');
    pauseEl.hidden = true;
    const cardsEl = el('div', 'gs-job-cards');
    const emptyEl = el('p', 'gs-hint', 'No jobs recorded yet.');
    emptyEl.hidden = true;
    const backupEl = el('div', 'gs-backup-card');
    backupEl.hidden = true;
    const dividerEl = el('div', 'gs-divider');
    const kvEl = el('dl', 'gs-kv');
    info.replaceChildren(pauseEl, cardsEl, emptyEl, backupEl, dividerEl, kvEl);
    jobsDOM = { pause: pauseEl, cards: cardsEl, empty: emptyEl, backup: backupEl, divider: dividerEl, kv: kvEl, cardMap: new Map() };
    return jobsDOM;
  }

  function fmtDuration(sec) {
    const s = Math.max(0, Math.round(sec || 0));
    if (s < 60) return s + 's';
    const m = Math.floor(s / 60);
    const rem = s % 60;
    return rem ? m + 'm ' + rem + 's' : m + 'm';
  }

  function renderBackupDrive(box, bd) {
    if (!bd) {
      box.hidden = true;
      box.replaceChildren();
      return;
    }
    const mirror = bd.mirror || null;
    const isRunning = mirror && mirror.status === 'running';
    const head = el('div', 'gs-backup-head');
    head.append(el('span', 'gs-backup-title', 'Backup drive · ' + bd.name));
    const pillText = isRunning ? 'Syncing…' : bd.mounted ? 'Mounted' : 'Offline';
    const pill = el('span', 'gs-status-pill' + (isRunning ? ' is-live' : ''), pillText);
    head.append(pill);

    const children = [head];
    if (bd.mounted && bd.totalBytes > 0) {
      const used = Math.max(0, bd.totalBytes - (bd.freeBytes || 0));
      const pct = Math.min(100, Math.round((used / bd.totalBytes) * 100));
      const meta = el('div', 'gs-space-meta');
      meta.append(
        el('strong', null, fmtSize(bd.freeBytes || 0) + ' available'),
        el('span', null, fmtSize(used) + ' used of ' + fmtSize(bd.totalBytes) + ' (' + pct + '%)'),
      );
      const track = el('div', 'gs-space-track');
      track.setAttribute('role', 'progressbar');
      track.setAttribute('aria-label', bd.name + ' disk space used');
      track.setAttribute('aria-valuemin', '0');
      track.setAttribute('aria-valuemax', '100');
      track.setAttribute('aria-valuenow', String(pct));
      const fill = el('div', 'gs-space-fill');
      fill.style.width = Math.max(used > 0 ? 1 : 0, pct) + '%';
      track.append(fill);
      children.push(meta, track);
    }

    let subText = '';
    if (isRunning) {
      subText = mirror.startedAt
        ? 'Mirroring now (started ' + jobDate(mirror.startedAt) + ')…'
        : 'Mirroring now…';
    } else if (mirror && mirror.status === 'ok') {
      const parts = ['Last overnight mirror: ' + jobDate(mirror.completedAt)];
      if (mirror.filesTransferred > 0) {
        parts.push(
          mirror.filesTransferred.toLocaleString() +
          (mirror.filesTransferred === 1 ? ' file' : ' files') +
          ' (' + fmtSize(mirror.bytesTransferred || 0) + ')'
        );
      } else {
        parts.push('up to date');
      }
      if (typeof mirror.durationSec === 'number') parts.push('in ' + fmtDuration(mirror.durationSec));
      subText = parts.join(' · ');
    } else if (mirror && mirror.status === 'failed') {
      const when = mirror.completedAt ? ' (' + jobDate(mirror.completedAt) + ')' : '';
      subText = 'Last mirror failed' + when + ': ' + (mirror.error || 'unknown error');
    } else if (!bd.mounted) {
      subText = 'Drive is offline or unmounted. Overnight mirror resumes automatically when connected.';
    } else {
      subText = 'Overnight mirror scheduled daily at 05:10.';
    }
    children.push(el('div', 'gs-backup-sub', subText));
    box.replaceChildren(...children);
    box.hidden = false;
  }

  function showProcessing(status) {
    const phase = $('processing-phase');
    const info = $('processing-info');
    const badge = $('badge-jobs');
    if (!status || status.degraded || !status.enabled) {
      hasActiveJobs = false;
      jobsDOM = null;
      phase.classList.remove('is-live');
      if (!status || !status.enabled) {
        summary.backupDrive = null;
        renderSidebarSummary();
      }
      const text = !status ? 'Unavailable' : status.degraded ? 'Attention' : 'Off';
      phase.textContent = text;
      badge.textContent = text;
      badge.hidden = false;
      info.replaceChildren(el('p', 'gs-hint', !status ? 'Could not load background job status.' :
        status.degraded ? 'Check the worker configuration and storage on the Pi.' :
        'Background processing is disabled on this server.'));
      return;
    }
    const label = phases[status.phase] || 'Active';
    phase.textContent = label;
    badge.textContent = label;
    badge.hidden = false;
    if (typeof status.activePhotos === 'number') summary.photos = status.activePhotos;
    if (status.backupAt) summary.backup = jobDate(status.backupAt);
    summary.backupDrive = status.backupDrive || null;
    renderSidebarSummary();

    const groups = new Map();
    for (const { type, status: st, count } of status.jobs || []) {
      if (!groups.has(type)) {
        groups.set(type, { completed: 0, running: 0, queued: 0, retry: 0, blocked: 0, failed: 0, other: 0, total: 0 });
      }
      const g = groups.get(type);
      const n = Number(count) || 0;
      g.total += n;
      if (st === 'completed') g.completed += n;
      else if (st === 'running') g.running += n;
      else if (st === 'queued') g.queued += n;
      else if (st === 'retry') g.retry += n;
      else if (st === 'blocked') g.blocked += n;
      else if (st === 'failed') g.failed += n;
      else g.other += n;
    }

    let runningTotal = 0;
    let activeTotal = 0;
    for (const g of groups.values()) {
      runningTotal += g.running;
      activeTotal += g.running + g.queued + g.retry;
    }
    hasActiveJobs = activeTotal > 0;
    phase.classList.toggle('is-live', runningTotal > 0);

    const dom = ensureJobsDOM(info);
    if (status.pauseReason) {
      dom.pause.textContent = 'Paused: ' + status.pauseReason.replace(/[_-]/g, ' ');
      dom.pause.hidden = false;
    } else {
      dom.pause.hidden = true;
    }

    const sortedTypes = [...groups.keys()].sort((a, b) => {
      const la = jobNames[a] || a.replaceAll('_', ' ');
      const lb = jobNames[b] || b.replaceAll('_', ' ');
      return la.localeCompare(lb);
    });

    const seen = new Set();
    for (const type of sortedTypes) {
      seen.add(type);
      const g = groups.get(type);
      const name = jobNames[type] || type.replaceAll('_', ' ');
      const pct = g.total > 0
        ? (g.completed === g.total ? 100 : Math.min(99, Math.floor((g.completed / g.total) * 100)))
        : 0;

      let entry = dom.cardMap.get(type);
      if (!entry) {
        const card = el('div', 'gs-job-card');
        card.dataset.jobType = type;
        const top = el('div', 'gs-job-top');
        const title = el('div', 'gs-job-title');
        const dot = el('span', 'gs-live-dot');
        dot.setAttribute('aria-hidden', 'true');
        const titleText = el('span', null, name);
        title.append(dot, titleText);
        const pctEl = el('span', 'gs-job-pct');
        top.append(title, pctEl);

        const track = el('div', 'gs-job-track');
        track.setAttribute('role', 'progressbar');
        track.setAttribute('aria-valuemin', '0');
        track.setAttribute('aria-valuemax', '100');
        track.setAttribute('aria-label', name + ' progress');
        const fill = el('div', 'gs-job-fill');
        track.append(fill);

        const meta = el('div', 'gs-job-meta');
        card.append(top, track, meta);
        entry = { card, dot, titleText, pctEl, track, fill, meta };
        dom.cardMap.set(type, entry);
      }

      entry.titleText.textContent = name;
      entry.dot.hidden = g.running === 0;
      entry.pctEl.textContent = pct + '%';
      entry.track.setAttribute('aria-valuenow', String(pct));
      entry.fill.style.width = pct + '%';
      entry.fill.classList.toggle('has-progress', g.completed > 0);

      const parts = [g.completed.toLocaleString() + ' / ' + g.total.toLocaleString()];
      if (g.total > 0 && g.completed === g.total) {
        parts[0] += ' completed';
      } else {
        if (g.running > 0) parts.push(g.running.toLocaleString() + ' running');
        if (g.queued > 0) parts.push(g.queued.toLocaleString() + ' queued');
        if (g.retry > 0) parts.push(g.retry.toLocaleString() + ' retry');
        if (g.failed > 0) parts.push(g.failed.toLocaleString() + ' failed');
        if (g.blocked > 0) parts.push(g.blocked.toLocaleString() + ' blocked');
        if (g.other > 0) parts.push(g.other.toLocaleString() + ' pending');
      }
      entry.meta.textContent = parts.join(' · ');
      dom.cards.append(entry.card);
    }

    for (const [type, entry] of dom.cardMap) {
      if (!seen.has(type)) {
        entry.card.remove();
        dom.cardMap.delete(type);
      }
    }

    dom.cards.hidden = sortedTypes.length === 0;
    dom.empty.hidden = sortedTypes.length !== 0;
    renderBackupDrive(dom.backup, status.backupDrive || null);

    const kvRows = [];
    const row = (name, value) => {
      const pair = el('div');
      pair.append(el('dt', null, name), el('dd', null, value));
      kvRows.push(pair);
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
    dom.kv.replaceChildren(...kvRows);
  }

  function nextPollDelay() {
    if (activeTab === 'jobs') return hasActiveJobs ? 2000 : 5000;
    return 15000;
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
        if (!request.signal.aborted) processingTimer = setTimeout(pollProcessing, nextPollDelay());
      })
      .catch(() => {
        if (!request.signal.aborted) showProcessing(null);
        if (!request.signal.aborted) processingTimer = setTimeout(pollProcessing, nextPollDelay());
      });
  }
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) pollProcessing();
  });

  // ---------- Start ----------

  setTab(readTabFromHash(), false);
  loadStatus();
  loadTree(false);
  refreshPeople(0);
  refreshTrash();
  refreshDuplicates();
  pollProcessing();
})();
