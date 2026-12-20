// PiPhotos standalone Files page: available space + simple connector-line tree.
(() => {
  'use strict';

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

  const rootBadge = $('files-root');
  const refreshBtn = $('files-refresh');
  const spaceBox = $('files-space');
  const treeBox = $('files-tree');
  const nav = document.querySelector('header nav');

  nav?.addEventListener('click', () => nav.classList.remove('open'));

  let treeData = null;
  const expanded = new Set(['']);
  const dirCache = new Map(); // path -> { files, totalFiles, truncated, albumKey }
  const loadingDirs = new Set();

  function renderSpace() {
    if (!treeData?.disk) {
      spaceBox.replaceChildren();
      return;
    }
    const { totalBytes, usedBytes, freeBytes } = treeData.disk;
    const total = totalBytes || 1;
    const pct = Math.min(100, Math.round((usedBytes / total) * 100));

    const meta = el('div', 'files-space-meta');
    meta.append(
      el('strong', null, fmtSize(freeBytes) + ' available'),
      el('span', null, fmtSize(usedBytes) + ' used of ' + fmtSize(totalBytes) + ' (' + pct + '%)'),
    );
    const track = el('div', 'files-space-track');
    track.setAttribute('role', 'progressbar');
    track.setAttribute('aria-label', 'Disk space used');
    track.setAttribute('aria-valuemin', '0');
    track.setAttribute('aria-valuemax', '100');
    track.setAttribute('aria-valuenow', String(pct));
    const fill = el('div', 'files-space-fill');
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
        albumKey: data.albumKey || '',
      });
    } catch {
      dirCache.set(p, { files: [], totalFiles: 0, truncated: false, error: true });
    } finally {
      loadingDirs.delete(p);
      renderTree();
    }
  }

  function buildNode(node, isRoot) {
    const li = document.createElement('li');
    li.className = isRoot ? 'ftree-root' : 'ftree-item';
    li.setAttribute('role', 'treeitem');

    const isOpen = expanded.has(node.path);
    const canExpand = !node.unreadable && (((node.children || []).length > 0) || node.directFiles > 0);
    if (canExpand) li.setAttribute('aria-expanded', isOpen ? 'true' : 'false');

    const row = el('div', 'ftree-line');
    const btn = el('button', 'ftree-btn' + (isRoot ? ' root' : ''));
    btn.type = 'button';
    if (!isRoot) {
      btn.append(icon(node.unreadable ? 'lock' : 'folder', 'ftree-ico ' + (node.unreadable ? 'lock' : 'folder')));
    }
    btn.append(el('span', 'ftree-label', node.name));
    if (node.unreadable) {
      btn.append(el('span', 'ftree-note', 'restricted'));
    } else if (canExpand) {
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
    row.append(btn);

    if (node.albumKey) {
      const a = el('a', 'ftree-jump', '↗');
      a.href = node.albumKey === '_all' ? '/' : '/#album=' + encodeURIComponent(node.albumKey);
      a.title = 'Open in Photos';
      a.setAttribute('aria-label', 'Open ' + node.name + ' in Photos');
      row.append(a);
    }
    if (!node.unreadable) {
      row.append(el('span', 'ftree-size', fmtSize(node.size)));
    }
    li.append(row);

    if (isOpen && canExpand) {
      const ul = document.createElement('ul');
      ul.setAttribute('role', 'group');

      const children = [...(node.children || [])].sort((a, b) =>
        a.name.toLowerCase().localeCompare(b.name.toLowerCase())
      );
      for (const child of children) {
        ul.append(buildNode(child, false));
      }

      if (node.directFiles > 0) {
        const cached = dirCache.get(node.path);
        if (!cached) {
          const loadingLi = el('li', 'ftree-item ftree-meta-item', 'Loading files…');
          ul.append(loadingLi);
          if (!loadingDirs.has(node.path)) ensureDirLoaded(node.path);
        } else {
          const files = [...cached.files].sort((a, b) =>
            a.name.toLowerCase().localeCompare(b.name.toLowerCase())
          );
          for (const f of files) {
            const fli = el('li', 'ftree-item');
            fli.setAttribute('role', 'treeitem');
            const fline = el('div', 'ftree-line');
            const labelEl = f.photoId ? el('a', 'ftree-file-link') : el('span', 'ftree-file');
            if (f.photoId) labelEl.href = '/#photo=' + encodeURIComponent(f.photoId);
            labelEl.append(icon('file', 'ftree-ico file'), el('span', 'ftree-label', f.name));
            fline.append(labelEl, el('span', 'ftree-size', fmtSize(f.size)));
            fli.append(fline);
            ul.append(fli);
          }
          if (cached.truncated) {
            const extra = cached.totalFiles - cached.files.length;
            ul.append(el('li', 'ftree-item ftree-meta-item', '… and ' + extra.toLocaleString() + ' more files'));
          }
        }
      }

      li.append(ul);
    }

    return li;
  }

  function renderTree() {
    if (!treeData?.root) {
      treeBox.replaceChildren();
      return;
    }
    const ul = document.createElement('ul');
    ul.className = 'ftree-root-list';
    ul.append(buildNode(treeData.root, true));
    treeBox.replaceChildren(ul);
  }

  async function loadTree(force) {
    refreshBtn.disabled = true;
    if (force) dirCache.clear();
    if (!treeData) {
      treeBox.replaceChildren(el('p', 'ftree-empty', 'Loading file structure…'));
    }
    try {
      const url = force ? '/api/storage?refresh=1' : '/api/storage';
      treeData = await getJSON(url);
      rootBadge.textContent = treeData.rootName || '';
      rootBadge.hidden = !treeData.rootName;
      renderSpace();
      renderTree();
    } catch {
      spaceBox.replaceChildren();
      treeBox.replaceChildren(el('p', 'ftree-empty', 'Could not load storage information.'));
    } finally {
      refreshBtn.disabled = false;
    }
  }

  refreshBtn?.addEventListener('click', () => loadTree(true));
  loadTree(false);
})();
