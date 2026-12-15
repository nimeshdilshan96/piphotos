// PiPhotos front end. Vanilla JS, no build step.
(() => {
  'use strict';

  const ALL = '_all';
  const mobileLayout = matchMedia('(max-width: 600px)');
  const POLL_PENDING_MS = 3000;  // while any thumbnail is still being made
  const REFRESH_MS = 60000;      // pick up photos copied in over SSH
  const LARGE_RETRY_MS = 500;
  const SPINNER_DELAY_MS = 150;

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

  const state = {
    albums: [],
    album: readAlbumFromHash() || ALL,
    photos: [],
    tiles: new Map(), // photo id -> tile element, reused across refreshes
    pollTimer: 0,
    loaded: false,
  };

  // ---------- Formatting ----------

  // The server sends wall-clock times without a zone ("2026-11-14T09:42:00"),
  // which Date parses as local time.
  const parseTaken = (s) => new Date(s);
  const dayKey = (d) => d.getFullYear() * 10000 + (d.getMonth() + 1) * 100 + d.getDate();
  const fmtDate = new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short', year: 'numeric' });
  const fmtShortDate = new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short' });
  const fmtTime = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' });
  const fmtMonth = new Intl.DateTimeFormat(undefined, { month: 'long', year: 'numeric' });

  function fmtSize(bytes) {
    if (bytes >= 1e6) return (bytes / 1e6).toFixed(1) + ' MB';
    if (bytes >= 1e3) return Math.round(bytes / 1e3) + ' KB';
    return bytes + ' B';
  }

  function sectionLabel(d, today) {
    const k = dayKey(d);
    if (k === dayKey(today)) return 'Today';
    const y = new Date(today);
    y.setDate(y.getDate() - 1);
    if (k === dayKey(y)) return 'Yesterday';
    return fmtMonth.format(d);
  }

  // ---------- Data ----------

  async function getJSON(url) {
    const res = await fetch(url, { cache: 'no-store' });
    if (!res.ok) {
      const err = new Error(url + ': ' + res.status);
      err.status = res.status;
      throw err;
    }
    return res.json();
  }

  function readAlbumFromHash() {
    const m = /^#album=(.+)$/.exec(location.hash);
    return m ? decodeURIComponent(m[1]) : null;
  }

  async function loadAlbums() {
    state.albums = await getJSON('/api/albums');
    if (!state.albums.some((a) => a.key === state.album)) state.album = ALL;
    renderAlbums();
  }

  async function loadPhotos() {
    clearTimeout(state.pollTimer);
    const gallery = $('gallery');
    try {
      const data = await getJSON('/api/albums/' + encodeURIComponent(state.album));
      state.photos = data.photos;
      state.loaded = true;
      renderGallery();
      viewer.refresh();
    } catch (err) {
      if (err.status === 404 && state.album !== ALL) {
        selectAlbum(ALL);
        return;
      }
      if (!state.loaded) showMessage('Can’t reach the Pi', 'Check it is switched on and on this network, then reload.');
    } finally {
      gallery.setAttribute('aria-busy', 'false');
    }
    const pending = state.photos.some((p) => !p.thumbReady);
    state.pollTimer = setTimeout(refresh, pending ? POLL_PENDING_MS : REFRESH_MS);
  }

  async function refresh() {
    if (document.hidden) {
      // Don't poll a backgrounded tab; resume on visibilitychange.
      return;
    }
    try { await loadAlbums(); } catch (_) { /* loadPhotos reports it */ }
    await loadPhotos();
  }

  async function loadStatus() {
    try {
      const s = await getJSON('/api/status');
      const b = $('backup');
      if (!s.lastBackup) { b.hidden = true; return; }
      const d = parseTaken(s.lastBackup);
      const sameDay = dayKey(d) === dayKey(new Date());
      b.textContent = 'Last backup ' + (sameDay ? fmtTime.format(d) : fmtShortDate.format(d));
      b.hidden = false;
    } catch (_) { /* label stays hidden */ }
  }

  // ---------- Albums ----------

  function renderAlbums() {
    const nav = $('albums');
    nav.replaceChildren(...state.albums.map((a) => {
      const b = el('button', 'pill');
      b.type = 'button';
      b.dataset.album = a.key;
      b.setAttribute('aria-pressed', String(a.key === state.album));
      b.append(document.createTextNode(a.name));
      const c = el('span', 'count', a.count.toLocaleString());
      c.setAttribute('aria-label', a.count + ' photos');
      b.append(c);
      b.addEventListener('click', () => {
        const clearFilter = a.key === state.album && mobileLayout.matches;
        selectAlbum(clearFilter ? ALL : a.key);
      });
      return b;
    }));
  }

  function selectAlbum(key) {
    if (key === state.album && state.loaded) return;
    state.album = key;
    history.replaceState(null, '', key === ALL ? location.pathname : '#album=' + encodeURIComponent(key));
    state.loaded = false;
    renderAlbums();
    loadPhotos();
  }

  // ---------- Gallery ----------

  function showMessage(title, body) {
    const box = el('div', 'empty');
    box.append(el('h2', null, title), el('p', null, body));
    $('gallery').replaceChildren(box);
    $('gallery-date').hidden = true;
  }

  function renderGallery() {
    const gallery = $('gallery');
    if (state.photos.length === 0) {
      showMessage('No photos yet', state.album === ALL
        ? 'Upload some from this device, or copy them into the photos folder on the Pi.'
        : 'This album is empty.');
      return;
    }
    const today = new Date();
    const sections = [];
    let current = null;
    state.photos.forEach((p, i) => {
      const label = sectionLabel(parseTaken(p.taken), today);
      if (!current || current.label !== label) {
        current = { label, items: [] };
        sections.push(current);
      }
      current.items.push([p, i]);
    });

    const seen = new Set();
    const nodes = sections.map((s) => {
      const sec = el('section', 'section');
      const h = el('h2', 'section-label', s.label);
      const grid = el('div', 'grid');
      for (const [p, i] of s.items) {
        grid.append(tile(p, i));
        seen.add(p.id);
      }
      sec.append(h, grid);
      return sec;
    });
    for (const id of state.tiles.keys()) if (!seen.has(id)) state.tiles.delete(id);
    gallery.replaceChildren(...nodes);
    updateGalleryDate();
  }

  function updateGalleryDate() {
    if (!mobileLayout.matches || !state.photos.length) return;

    // Rows are in photo order. Locate the first row below the sticky header
    // without measuring every tile in a large library on each scroll.
    const headerBottom = $('gallery-date').closest('header').getBoundingClientRect().bottom;
    let first = 0;
    let end = state.photos.length;
    while (first < end) {
      const mid = first + Math.floor((end - first) / 2);
      const tile = state.tiles.get(state.photos[mid].id);
      if (tile.getBoundingClientRect().bottom <= headerBottom) first = mid + 1;
      else end = mid;
    }

    const label = $('gallery-date');
    const photo = state.photos[Math.min(first, state.photos.length - 1)];
    const day = photo.taken.slice(0, 10);
    if (label.dateTime !== day) {
      label.dateTime = day;
      label.textContent = fmtDate.format(parseTaken(photo.taken));
    }
    label.hidden = false;
  }

  let galleryDateFrame = 0;
  function scheduleGalleryDate() {
    if (!mobileLayout.matches || galleryDateFrame) return;
    galleryDateFrame = requestAnimationFrame(() => {
      galleryDateFrame = 0;
      updateGalleryDate();
    });
  }

  window.addEventListener('scroll', scheduleGalleryDate, { passive: true });
  window.addEventListener('resize', scheduleGalleryDate);

  // tile returns the element for a photo, reusing the existing one so loaded
  // images don't flash on every poll.
  function tile(p, index) {
    let t = state.tiles.get(p.id);
    if (!t || t.dataset.thumb !== p.thumb) {
      t = el('a', 'tile');
      t.href = p.original;
      t.dataset.thumb = p.thumb;
      const img = el('img');
      img.alt = '';
      img.loading = 'lazy';
      img.decoding = 'async';
      t.append(img);
      const ov = el('span', 'pending-overlay');
      ov.append(icon('loader', 'spinner'));
      t.append(ov);
      t.addEventListener('click', (e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
        e.preventDefault();
        viewer.open(Number(t.dataset.index), t);
      });
      t._attempt = 0;
      state.tiles.set(p.id, t);
    }
    t.dataset.index = index;
    t.dataset.id = p.id;
    const d = parseTaken(p.taken);
    t.setAttribute('aria-label', 'Open ' + p.name + ', ' + fmtDate.format(d));

    const img = t.firstChild;
    if (p.thumbReady) {
      t.classList.remove('pending');
      if (img.getAttribute('src') !== p.thumb) img.src = p.thumb;
    } else {
      // Asking for the thumbnail queues it on the Pi; the server answers
      // with the previous thumbnail or a transparent pixel meanwhile. A fresh
      // query string each poll avoids a cached placeholder.
      t.classList.add('pending');
      img.src = p.thumb + '&pending=' + (++t._attempt);
    }
    return t;
  }

  // ---------- Viewer ----------

  const viewer = (() => {
    const root = $('viewer');
    const img = $('v-img');
    const loading = $('v-loading');
    let index = -1;
    let opener = null;
    let largeTimer = 0;
    let spinnerTimer = 0;
    let token = 0;
    let pushed = false;

    function open(i, fromTile) {
      opener = fromTile || document.activeElement;
      root.hidden = false;
      document.body.classList.add('viewer-open');
      $('app').setAttribute('inert', '');
      if (!pushed) {
        history.pushState({ viewer: true }, '');
        pushed = true;
      }
      show(i);
      $('v-close').focus();
    }

    function close(fromPopState) {
      if (root.hidden) return;
      root.hidden = true;
      clearTimeout(largeTimer);
      clearTimeout(spinnerTimer);
      loading.hidden = true;
      token++;
      img.removeAttribute('src');
      document.body.classList.remove('viewer-open');
      $('app').removeAttribute('inert');
      if (pushed && !fromPopState) history.back();
      pushed = false;
      // Return focus to the tile that was opened, even if the grid was
      // re-rendered meanwhile.
      const p = state.photos[index];
      const t = p && state.tiles.get(p.id);
      (t && t.isConnected ? t : opener)?.focus?.();
      index = -1;
    }

    function show(i) {
      if (i < 0 || i >= state.photos.length) return;
      index = i;
      const p = state.photos[i];
      const d = parseTaken(p.taken);
      $('v-name').textContent = p.name;
      $('v-name').dataset.id = p.id; // lets refresh() find it again
      $('v-meta').textContent = fmtDate.format(d) + ' · ' + fmtTime.format(d) +
        (p.width ? ' · ' + p.width + ' × ' + p.height : '');
      $('v-format').textContent = p.format === 'jpeg' ? 'JPEG' : p.format.toUpperCase();
      const dl = $('v-download');
      dl.href = p.original + '?download=1';
      dl.setAttribute('download', p.name);
      $('v-download-label').textContent = 'Original · ' + fmtSize(p.size);
      dl.setAttribute('aria-label', 'Download original, ' + fmtSize(p.size));
      $('v-prev').disabled = i === 0;
      $('v-next').disabled = i === state.photos.length - 1;
      img.alt = p.name;

      // One image only: the large one. Until it arrives the stage is empty
      // with a spinner, rather than showing a blurry thumbnail that then
      // snaps to the sharp version. A cached image shows at once.
      const t = ++token;
      if (!loadLarge(p, t, 0)) {
        img.hidden = true;
        img.removeAttribute('src');
        // Fast loads would only flash the spinner; wait a moment first.
        clearTimeout(spinnerTimer);
        spinnerTimer = setTimeout(() => { if (t === token) loading.hidden = false; }, SPINNER_DELAY_MS);
      }
      strip();
      preload(i + 1);
      preload(i - 1);
    }

    function reveal(src) {
      clearTimeout(spinnerTimer);
      img.src = src;
      img.hidden = false;
      loading.hidden = true;
    }

    function loadLarge(p, t, attempt) {
      clearTimeout(largeTimer);
      const probe = new Image();
      probe.onload = () => {
        if (t !== token) return;
        if (probe.naturalWidth <= 1) {
          // Placeholder: the large size is still being generated.
          largeTimer = setTimeout(() => loadLarge(p, t, attempt + 1), LARGE_RETRY_MS);
          return;
        }
        // Decode before showing so the image appears in one step.
        probe.decode().catch(() => {}).then(() => { if (t === token) reveal(probe.src); });
      };
      probe.onerror = () => {
        if (t !== token) return;
        // Better a soft image than none.
        if (p.thumbReady) reveal(p.thumb);
        else loading.hidden = true;
      };
      // wait=1 asks the server to answer as soon as the large size exists
      // instead of sending a placeholder; it gives up after 10 s, and then
      // the retry below takes over.
      probe.src = largeURL(p) + (attempt ? '&pending=' + attempt : '');
      // A cached image is decoded synchronously. The pending placeholder is
      // never cached (no-store), so this only succeeds for the real image.
      if (probe.complete && probe.naturalWidth > 1) {
        reveal(probe.src);
        return true;
      }
      return false;
    }

    // The same URL everywhere, so a preloaded image is a cache hit.
    const largeURL = (p) => p.large + '&wait=1';

    function preload(i) {
      const p = state.photos[i];
      if (p) new Image().src = largeURL(p);
    }

    function strip() {
      const box = $('v-strip');
      const from = Math.max(0, Math.min(index - 3, state.photos.length - 7));
      const to = Math.min(state.photos.length, from + 7);
      const items = [];
      for (let i = from; i < to; i++) {
        const p = state.photos[i];
        const b = el('button');
        b.type = 'button';
        b.setAttribute('aria-label', p.name);
        if (i === index) b.setAttribute('aria-current', 'true');
        const im = el('img');
        im.alt = '';
        if (p.thumbReady) im.src = p.thumb;
        b.append(im);
        b.addEventListener('click', () => show(i));
        items.push(b);
      }
      box.replaceChildren(...items);
    }

    // Keep the open photo in view when the list refreshes underneath.
    function refresh() {
      if (root.hidden || index < 0) return;
      const id = $('v-name').dataset.id;
      const i = state.photos.findIndex((p) => p.id === id);
      if (i >= 0 && i !== index) index = i;
      $('v-prev').disabled = index <= 0;
      $('v-next').disabled = index >= state.photos.length - 1;
    }

    const focusables = () => [...root.querySelectorAll('a[href], button:not(:disabled)')]
      .filter((e) => e.offsetParent !== null);

    root.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') { e.preventDefault(); close(); }
      else if (e.key === 'ArrowLeft') { e.preventDefault(); show(index - 1); }
      else if (e.key === 'ArrowRight') { e.preventDefault(); show(index + 1); }
      else if (e.key === 'Tab') {
        const f = focusables();
        if (!f.length) return;
        const first = f[0], last = f[f.length - 1];
        if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
        else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
        else if (!root.contains(document.activeElement)) { e.preventDefault(); first.focus(); }
      }
    });

    $('v-close').addEventListener('click', () => close());
    $('v-prev').addEventListener('click', () => show(index - 1));
    $('v-next').addEventListener('click', () => show(index + 1));
    window.addEventListener('popstate', () => close(true));

    // Swipe left/right on the image.
    let sx = 0, sy = 0, tracking = false;
    const stage = $('v-stage');
    stage.addEventListener('touchstart', (e) => {
      if (e.touches.length !== 1) { tracking = false; return; }
      tracking = true;
      sx = e.touches[0].clientX;
      sy = e.touches[0].clientY;
    }, { passive: true });
    stage.addEventListener('touchend', (e) => {
      if (!tracking) return;
      tracking = false;
      const t = e.changedTouches[0];
      const dx = t.clientX - sx, dy = t.clientY - sy;
      if (Math.abs(dx) > 50 && Math.abs(dx) > Math.abs(dy) * 1.5) show(index + (dx < 0 ? 1 : -1));
    }, { passive: true });

    return { open, close, refresh };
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
      // Show uploads where they land.
      if (state.album !== ALL && state.album !== 'Uploads') selectAlbum(ALL);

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
        else refresh(); // new photo appears as soon as it is stored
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
      refresh();
    }

    input.addEventListener('change', () => run([...input.files]));
    $('uc-dismiss').addEventListener('click', () => { card.hidden = true; });
  })();

  // ---------- Start ----------

  document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(); });
  window.addEventListener('hashchange', () => {
    const a = readAlbumFromHash();
    if (a && a !== state.album) selectAlbum(a);
  });

  refresh();
  loadStatus();
  setInterval(loadStatus, REFRESH_MS);
})();
