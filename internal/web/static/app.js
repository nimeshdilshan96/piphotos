// PiPhotos front end. Vanilla JS, no build step.
(() => {
  'use strict';

  const ALL = '_all';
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
    photos: [], source: [],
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

  function fmtSize(bytes) {
    if (bytes >= 1e9) return (bytes / 1e9).toFixed(1) + ' GB';
    if (bytes >= 1e6) return (bytes / 1e6).toFixed(1) + ' MB';
    if (bytes >= 1e3) return Math.round(bytes / 1e3) + ' KB';
    return bytes + ' B';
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

  let mapData={state:'loading'},mapAlbum,mapRequest=0,mapChecked=0
  const placeNames=new Map()
  let tagsData={state:'disabled',tags:[]},tagsAlbum,tagsRequest=0,tagsChecked=0
  const photoTags=new Map()
  let peopleData={state:'disabled',people:[]},peopleAlbum,peopleRequest=0,peopleChecked=0
  const personNames=new Map()
  let favoritesData={state:'disabled',photos:[]},favoritesAlbum,favoritesRequest=0,favoritesChecked=0,favoritesOnly=false
  const favoriteIds=new Set()
  const selectedIds=new Set()
  let lastSelectedIndex=-1
  let dupState='unknown',dupData={state:'disabled',groups:[]},dupAlbum,dupRequest=0
  function refreshAtlas(changed) {
    if(!changed&&Date.now()-mapChecked<REFRESH_MS-1000)return
    mapChecked=Date.now()
    const album=state.album,request=++mapRequest
    if(mapAlbum!==album){
      mapAlbum=album
      mapData={state:'loading'}
      placeNames.clear()
    }
    async function load(){
      let data
      try { data=await getJSON('/api/map?album='+encodeURIComponent(album)) }
      catch { data={state:'unavailable'} }
      if(request!==mapRequest||album!==state.album)return
      if(JSON.stringify(data)===JSON.stringify(mapData))return
      mapData=data
      placeNames.clear()
      for(const p of data.places||[])for(const id of p.photos)placeNames.set(id,p.label)
      if(search.value.trim())renderGallery()
      else updateAtlas(state.photos.map(p=>state.tiles.get(p.id)).filter(Boolean),data)
    }
    load()
  }

  function refreshTags(changed) {
    if(!changed&&Date.now()-tagsChecked<REFRESH_MS-1000)return
    tagsChecked=Date.now()
    const album=state.album,request=++tagsRequest
    if(tagsAlbum!==album){
      tagsAlbum=album
      photoTags.clear()
    }
    async function load(){
      let data
      try { data=await getJSON('/api/tags?album='+encodeURIComponent(album)) }
      catch { data={state:'unavailable',tags:[]} }
      if(request!==tagsRequest||album!==state.album)return
      const prevState=tagsData.state
      const same=JSON.stringify(data)===JSON.stringify(tagsData)
      tagsData=data
      if(data.state==='ready'&&!searchHints.includes('tags'))searchHints.push('tags')
      if(same)return
      photoTags.clear()
      for(const t of data.tags||[]){
        for(const id of t.photos||[]){
          let set=photoTags.get(id)
          if(!set){set=new Set();photoTags.set(id,set)}
          set.add(t.value)
        }
      }
      if(search.value.trim())renderGallery()
      if(prevState!==data.state)viewer.refreshTags?.()
    }
    load()
  }

  function refreshPeople(changed) {
    if(!changed&&Date.now()-peopleChecked<REFRESH_MS-1000)return
    peopleChecked=Date.now()
    const album=state.album,request=++peopleRequest
    if(peopleAlbum!==album){
      peopleAlbum=album
      personNames.clear()
    }
    async function load(){
      let data
      try { data=await getJSON('/api/people?album='+encodeURIComponent(album)) }
      catch { data={state:'unavailable',people:[]} }
      if(request!==peopleRequest||album!==state.album)return
      const navLink=$('people-nav')
      if(data.state==='ready'){
        navLink.removeAttribute('aria-disabled')
        if(!searchHints.includes('people'))searchHints.push('people')
      }else{
        navLink.setAttribute('aria-disabled','true')
      }
      const same=JSON.stringify(data)===JSON.stringify(peopleData)
      peopleData=data
      if(same)return
      personNames.clear()
      for(const pe of data.people||[]){
        if(!pe.name)continue
        for(const id of pe.photos||[]){
          let set=personNames.get(id)
          if(!set){set=new Set();personNames.set(id,set)}
          set.add(pe.name)
        }
      }
      if(search.value.trim())renderGallery()
    }
    load()
  }

  function syncFavoriteButtons() {
    for (const [id, t] of state.tiles) {
      const btn = t.querySelector('.tile-fav');
      if (!btn) continue;
      const fav = favoriteIds.has(id);
      btn.setAttribute('aria-pressed', fav ? 'true' : 'false');
      btn.setAttribute('aria-label', fav ? 'Remove from favorites' : 'Add to favorites');
    }
    viewer.refreshFavorite?.();
    syncSelectionUI();
  }

  function syncSelectionUI() {
    const count = selectedIds.size;
    gallery.classList.toggle('selecting', count > 0);
    for (const [id, t] of state.tiles) {
      const sel = selectedIds.has(id);
      t.classList.toggle('selected', sel);
      const btn = t.querySelector('.tile-select');
      if (btn) {
        btn.setAttribute('aria-pressed', sel ? 'true' : 'false');
        btn.setAttribute('aria-label', sel ? 'Deselect photo' : 'Select photo');
      }
    }
    const delBtn = $('select-delete');
    if (!delBtn) return;
    delBtn.hidden = count === 0;
    delBtn.setAttribute('aria-label', 'Move ' + count + (count === 1 ? ' photo' : ' photos') + ' to Trash');
    const countEl = $('select-count');
    if (countEl) countEl.textContent = String(count);
  }

  function toggleSelect(photoId, index, shiftKey) {
    if (!photoId) return;
    if (shiftKey && lastSelectedIndex >= 0 && index >= 0) {
      const lo = Math.min(lastSelectedIndex, index);
      const hi = Math.max(lastSelectedIndex, index);
      for (let i = lo; i <= hi; i++) {
        if (state.photos[i]) selectedIds.add(state.photos[i].id);
      }
    } else {
      if (selectedIds.has(photoId)) selectedIds.delete(photoId);
      else selectedIds.add(photoId);
    }
    lastSelectedIndex = selectedIds.size === 0 ? -1 : index;
    syncSelectionUI();
  }

  async function trashPhotoIDs(ids) {
    if (!ids.length) return false;
    try {
      const res = await fetch('/api/photos/trash', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ids }),
      });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        throw new Error(body.error || 'Could not move photos to Trash');
      }
      selectedIds.clear();
      lastSelectedIndex = -1;
      syncSelectionUI();
      await refresh();
      refreshTrashCount();
      return true;
    } catch (err) {
      alert(err.message || 'Could not move photos to Trash');
      return false;
    }
  }

  $('select-delete')?.addEventListener('click', () => {
    if (!selectedIds.size) return;
    trashPhotoIDs([...selectedIds]);
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && $('viewer')?.hidden && selectedIds.size > 0) {
      selectedIds.clear();
      lastSelectedIndex = -1;
      syncSelectionUI();
    }
  });

  function refreshFavorites(changed) {
    if (!changed && Date.now() - favoritesChecked < REFRESH_MS - 1000) return;
    favoritesChecked = Date.now();
    const album = state.album, request = ++favoritesRequest;
    if (favoritesAlbum !== album) {
      favoritesAlbum = album;
    }
    async function load() {
      let data;
      try { data = await getJSON('/api/favorites?album=' + encodeURIComponent(album)); }
      catch { data = { state: 'unavailable', photos: [] }; }
      if (request !== favoritesRequest || album !== state.album) return;
      const navLink = $('favorites-nav');
      if (data.state === 'ready') {
        navLink.removeAttribute('aria-disabled');
        gallery.dataset.favorites = 'ready';
      } else {
        navLink.setAttribute('aria-disabled', 'true');
        delete gallery.dataset.favorites;
        if (favoritesOnly) {
          favoritesOnly = false;
          updateNavCurrent();
        }
      }
      const same = JSON.stringify(data) === JSON.stringify(favoritesData);
      favoritesData = data;
      if (same) return;
      favoriteIds.clear();
      for (const id of data.photos || []) favoriteIds.add(id);
      syncFavoriteButtons();
      if (favoritesOnly) renderGallery();
    }
    load();
  }

  async function toggleFavorite(p) {
    if (!p || favoritesData.state !== 'ready') return;
    const prev = favoriteIds.has(p.id);
    const next = !prev;
    if (next) favoriteIds.add(p.id);
    else favoriteIds.delete(p.id);
    syncFavoriteButtons();
    if (favoritesOnly && !next) renderGallery();
    try {
      const res = await fetch('/api/photos/' + encodeURIComponent(p.id) + '/favorite', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ favorite: next }),
      });
      if (!res.ok) throw new Error('Favorite failed');
      favoritesData = {
        state: favoritesData.state,
        photos: [...favoriteIds],
      };
    } catch {
      if (prev) favoriteIds.add(p.id);
      else favoriteIds.delete(p.id);
      syncFavoriteButtons();
      if (favoritesOnly) renderGallery();
    }
  }

  function updateNavCurrent() {
    const photosLink = document.querySelector('header nav a[href="#products"]');
    const favLink = $('favorites-nav');
    if (favoritesOnly) {
      favLink.setAttribute('aria-current', 'page');
      photosLink?.removeAttribute('aria-current');
    } else {
      favLink.removeAttribute('aria-current');
      photosLink?.setAttribute('aria-current', 'page');
    }
  }

  $('favorites-nav')?.addEventListener('click', (e) => {
    e.preventDefault();
    const navLink = $('favorites-nav');
    if (navLink.getAttribute('aria-disabled') === 'true') return;
    favoritesOnly = !favoritesOnly;
    document.querySelector('header nav')?.classList.remove('open');
    updateNavCurrent();
    renderGallery();
    $('products')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
  });
  document.querySelector('header nav a[href="#products"]')?.addEventListener('click', () => {
    if (!favoritesOnly) return;
    favoritesOnly = false;
    updateNavCurrent();
    renderGallery();
  });

  async function refreshDuplicates(force) {
    if(dupState==='disabled')return
    const album=state.album
    if(!force&&dupAlbum===album&&dupState!=='unknown')return
    dupAlbum=album
    const request=++dupRequest
    try {
      const data=await getJSON('/api/duplicates?album='+encodeURIComponent(album))
      if(request!==dupRequest||album!==state.album)return
      dupData=data||{state:'unavailable',groups:[]}
      dupState=dupData.state||'unavailable'
    } catch {
      if(request!==dupRequest||album!==state.album)return
      dupData={state:'unavailable',groups:[]}
      dupState='unavailable'
    }
    const btn=$('duplicates-btn')
    if(dupState==='ready'){
      const count=(dupData.groups||[]).length
      btn.textContent='Duplicates ('+count.toLocaleString()+')'
      btn.hidden=false
    }else{
      btn.hidden=true
    }
  }

  async function loadPhotos() {
    clearTimeout(state.pollTimer);
    const gallery = $('gallery');
    try {
      const album = state.album;
      const data = await getJSON('/api/albums/' + encodeURIComponent(album));
      if (album !== state.album) return;
      const incoming = data.photos || [];
      const samePhotos = state.loaded && incoming.length === state.source.length &&
        incoming.every((p, i) => {
          const old = state.source[i];
          return old.id === p.id && old.thumb === p.thumb && old.taken === p.taken &&
            old.album === p.album && old.name === p.name && old.format === p.format;
        });
      refreshAtlas(!samePhotos);
      refreshTags(!samePhotos);
      refreshPeople(!samePhotos);
      refreshFavorites(!samePhotos);
      if (!samePhotos || dupState === 'unknown') refreshDuplicates(!samePhotos);
      if (samePhotos) {
        // Keep the grid mounted during polling. Filtered results share these objects.
        incoming.forEach((p, i) => {
          const old = state.source[i];
          if (old.thumbReady === p.thumbReady) return;
          old.thumbReady = p.thumbReady;
          const card = state.tiles.get(p.id);
          if (card) updateThumbnail(card, old);
        });
      } else {
        state.source = incoming;
        renderGallery();
      }
      state.loaded = true;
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

  // Background jobs are read-only on the LAN. Poll only while Settings is open.
  const preferences = $('preferences');
  const jobNames = {
    metadata: 'Photo metadata', exif: 'Photo metadata', preview: 'Previews',
    location: 'Locations', places: 'Locations', geocode: 'Locations',
    duplicates: 'Duplicate checks', hash: 'File hashes', fingerprint: 'Fingerprints',
    tags: 'Photo tags', faces: 'Faces', maintenance: 'Maintenance', backup: 'State backup',
  };
  const phases = { disabled: 'Off', daytime: 'Daytime', overnight: 'Overnight', manual: 'Manual run',
    maintenance: 'Maintenance', paused: 'Paused' };
  const jobTime = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' });
  const jobDate = value => {
    const d = new Date(value);
    return value && Number.isFinite(d.getTime()) ? fmtShortDate.format(d) + ', ' + jobTime.format(d) : 'Pending';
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
    function row(name, value) {
      const pair = el('div');
      pair.append(el('dt', null, name), el('dd', null, value));
      stats.append(pair);
    }
    if (status.windowStart && status.windowEnd) {
      row('Night window', jobTime.format(new Date(status.windowStart)) + ' – ' +
        jobTime.format(new Date(status.windowEnd)));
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
      const gb = bytes => (bytes / 1e9).toLocaleString(undefined, { maximumFractionDigits: 1 });
      row(disk.volume + ' space', gb(disk.freeBytes) + ' of ' + gb(disk.totalBytes) + ' GB free');
    }
    info.append(stats);
    const groups = new Map();
    for (const { type, status: state, count } of status.jobs || []) {
      if (!groups.has(type)) groups.set(type, []);
      groups.get(type).push(count.toLocaleString() + ' ' + state.replaceAll('_', ' '));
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
    if (document.hidden || !preferences.matches(':popover-open')) return;
    refreshDuplicates(true);
    refreshTrashCount();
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
  preferences.addEventListener('toggle', pollProcessing);
  document.addEventListener('visibilitychange', pollProcessing);

  // ---------- Albums ----------

  function renderAlbums() {
    const nav = $('albums');
    nav.replaceChildren(...state.albums.map((a) => {
      const b = el('button', 'pill');
      b.type = 'button';
      b.setAttribute('aria-pressed', String(a.key === state.album));
      b.append(document.createTextNode(a.name));
      const c = el('span', 'count', a.count.toLocaleString());
      c.setAttribute('aria-label', a.count + ' photos');
      b.append(c);
      b.addEventListener('click', () => selectAlbum(a.key));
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
  }


  const gallery=$('gallery'),updateAtlas=createAtlas()
  const dateLabel=new Intl.DateTimeFormat('en-GB',{day:'numeric',month:'long',year:'numeric'})
  const mobile=matchMedia('(max-width:760px)')
  const columns=$('columns')
  function syncColumns(){
    if(!gallery.style.getPropertyValue('--columns'))columns.value=mobile.matches?'3':'6'
  }
  syncColumns()
  mobile.addEventListener('change',syncColumns)
  columns.onchange=()=>{gallery.style.setProperty('--columns',columns.value);track()}
  $('order').onchange=renderGallery
  $('albums').onclick=()=>$('library').hidePopover()
  const nav=document.querySelector('nav')
  nav.addEventListener('click',()=>nav.classList.remove('open'))
  nav.querySelector('a').onclick=e=>{
    e.preventDefault()
    placeReturn=null
    search.value=''
    if(state.album!==ALL)selectAlbum(ALL)
    else renderGallery()
    window.scrollTo(0,0)
  }
  const pip=document.querySelector('#pip'),face=pip.querySelector('#face'),search=document.querySelector('input[type=search]')
  let placeReturn=null
const reduced=matchMedia('(prefers-reduced-motion: reduce)')
const searchHints=['photos','albums','names','dates']
let hintIndex=0
function updateSearchHint(){
 const hint=search.clientWidth<155?'Search':'Search '+searchHints[hintIndex]
 if(search.placeholder!==hint)search.placeholder=hint
}
new ResizeObserver(updateSearchHint).observe(search)
setInterval(()=>{
 if(document.hidden||search.value||document.activeElement===search||reduced.matches)return
 hintIndex=(hintIndex+1)%searchHints.length
 updateSearchHint()
},3000)
let reactionTimer,cursor,tracking=false
function mood(state){
 pip.dataset.mood=state
}
function look(x,y,r=pip.getBoundingClientRect()){
 const dx=x-r.left-r.width/2,dy=y-r.top-r.height/2
 const scale=6/Math.max(tracking?28:80,Math.hypot(dx,dy))
 face.style.transform='translate('+dx*scale+'px,'+dy*scale+'px)'
}
// Let Pip explore between interactions. One timer owns both the glance and return.
let glanceTimer,glancing=false,angle=Math.random()*Math.PI*2
function scheduleGlance(){
 clearTimeout(glanceTimer)
 if(glancing)face.style.transform=''
 glancing=false
 if(tracking||document.hidden||reduced.matches)return
 glanceTimer=setTimeout(()=>{
  angle+=1.4+Math.random()*3.4
  const x=Math.cos(angle)*5.5,y=Math.sin(angle)*3.5
  glancing=true
  face.style.transform='translate('+x+'px,'+y+'px)'
  glanceTimer=setTimeout(scheduleGlance,900+Math.random()*900)
 },2400+Math.random()*2200)
}
function trackCursor(){
 const r=pip.getBoundingClientRect()
 const nearby=!!cursor&&!reduced.matches&&!document.hidden&&
  Math.hypot(cursor.x-r.left-r.width/2,cursor.y-r.top-r.height/2)<=(tracking?240:220)
 if(nearby!==tracking){
  tracking=nearby
  face.style.transitionDuration=tracking?'90ms':''
  if(!tracking)face.style.transform=''
  scheduleGlance()
 }
 if(tracking)look(cursor.x,cursor.y,r)
}
function releaseCursor(){
 cursor=null
 trackCursor()
 scheduleGlance()
}
document.addEventListener('pointerleave',releaseCursor)
window.addEventListener('blur',releaseCursor)
document.addEventListener('visibilitychange',releaseCursor)
reduced.addEventListener('change',releaseCursor)
function react(state,target){
 trackCursor()
 scheduleGlance()
 clearTimeout(reactionTimer);mood(state)
 if(!tracking&&target){const r=target.getBoundingClientRect();look(r.left+r.width/2,r.top+r.height/2)}
 reactionTimer=setTimeout(()=>{mood('idle');if(!tracking)face.style.transform=''},1100)
}
let flight
function follow(event){
 const row=search.parentElement
 const docked=matchMedia('(max-width:760px)').matches ? scrollY>0 : document.querySelector('h1').getBoundingClientRect().top<=30
 if(pip.classList.contains('docked')!==docked){
  const from=pip.getBoundingClientRect()
  flight?.cancel()
  row.classList.toggle('docked',docked)
  pip.classList.toggle('docked',docked)
  if(event?.type==='scroll'&&!reduced.matches){
   const to=pip.getBoundingClientRect()
   const dx=from.x-to.x,dy=(docked?Math.max(from.y,108):from.y)-to.y
   const move=(x,y)=>'translate('+x+'px,'+y+'px)'
   flight=pip.animate([
    {transform:move(dx,dy),zIndex:8},
    {transform:move(dx*.5,dy*.5+Math.min(48,Math.abs(dx)*.09+12)),offset:.5,zIndex:8},
    {transform:move(0,0),zIndex:8}
   ],{duration:540,easing:'cubic-bezier(.35,0,.2,1)'})
   flight.onfinish=trackCursor
  }
 }
 react('idle',gallery.querySelector(".tile"))
}
window.addEventListener('pointermove',e=>{
 if(e.pointerType==='touch')return
 cursor={x:e.clientX,y:e.clientY}
 trackCursor()
},{passive:true})
window.addEventListener('scroll',follow,{passive:true})
window.addEventListener('resize',follow)
search.addEventListener('input',()=>react(!state.photos.length?'empty':search.value?'search':'happy',search))
search.addEventListener('focus',()=>react('search',search))
gallery.addEventListener('click',()=>react('happy',gallery.querySelector(".tile")))
gallery.addEventListener('keydown',()=>react('happy',gallery.querySelector(".tile")))
pip.onclick=()=>react('happy')
function blink(){
 if(!reduced.matches){pip.classList.add('blink');setTimeout(()=>pip.classList.remove('blink'),140)}
 setTimeout(blink,2600+Math.random()*3700)
}
setTimeout(blink,1800)
follow()
  search.addEventListener('input', () => {
    if (!search.value.trim() && placeReturn) {
      const ret = placeReturn;
      placeReturn = null;
      if (ret.query) search.value = ret.query;
      renderGallery();
      requestAnimationFrame(() => window.scrollTo(0, ret.scrollY));
      return;
    }
    if (placeReturn) placeReturn = null;
    renderGallery();
  });
  function track(){
    const grid=gallery.firstElementChild
    if(!grid?.classList.contains('grid'))return
    const stride=grid.firstChild.offsetHeight+parseFloat(getComputedStyle(grid).rowGap)
    const y=$('products').getBoundingClientRect().bottom-grid.getBoundingClientRect().top
    const row=Math.max(0,Math.floor((y+1)/stride))
    const max=document.documentElement.scrollHeight-innerHeight
    const i=max>0&&scrollY>=max-1?state.photos.length-1:Math.min(state.photos.length-1,row*Number(columns.value))
    $('products-date').textContent=grid.children[i].dataset.date
    $('products').style.setProperty('--position',100*scrollY/Math.max(1,max)+'%')
  }
  window.addEventListener('scroll',track,{passive:true})
  window.addEventListener('resize',track)
  function renderGallery(){
    const query=search.value.trim().toLowerCase()
    state.photos=state.source.filter(p=>(!favoritesOnly||favoriteIds.has(p.id))&&(!query||[p.album,p.name,p.taken,dateLabel.format(parseTaken(p.taken)),p.format,placeNames.get(p.id),!placeNames.has(p.id)&&(mapData.state==='ready'||mapData.state==='indexing')?'no location':'',...[...(photoTags.get(p.id)||[])],...[...(personNames.get(p.id)||[])]].join(' ').toLowerCase().includes(query)))
    if($('order').selectedIndex)state.photos.reverse()
    $('total').textContent=state.photos.length+(state.photos.length===1?' photo':' photos')
    $('collection').textContent=favoritesOnly?'FAVORITES':state.album===ALL?'LIBRARY':state.albums.find(a=>a.key===state.album)?.name||'Album'
    const grid=gallery.querySelector('.grid') || el('div','grid')
    const cards=state.photos.map((p,i)=>{
      const card=tile(p,i)
      card.dataset.date=dateLabel.format(parseTaken(p.taken))
      const current=grid.children[i]
      if(current!==card)grid.insertBefore(card,current||null)
      return card
    })
    const seen=new Set(state.photos.map(p=>p.id))
    for(const id of state.tiles.keys())if(!seen.has(id))state.tiles.delete(id)
    for(const id of [...selectedIds])if(!seen.has(id))selectedIds.delete(id)
    if(!selectedIds.size)lastSelectedIndex=-1
    while(grid.children.length>cards.length)grid.lastElementChild.remove()
    if(grid.parentNode!==gallery)gallery.replaceChildren(grid)
    syncSelectionUI()
    updateAtlas(cards,mapData)
    if(!cards.length){
      $('products-date').textContent=''
      if(favoritesOnly&&!query){
        showMessage('No favorite photos yet','Click the heart on any photo to add it to Favorites.')
        return
      }
      const emptyHint=tagsData.state==='ready'?'Try another name, album, tag or date.':'Try another name, album or date.'
      showMessage(query?'No matching photos':'No photos yet',query?emptyHint:'Upload photos to get started.')
      return
    }
    track()
  }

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
      const selBtn = el('button', 'tile-select');
      selBtn.type = 'button';
      selBtn.append(icon('check'));
      selBtn.addEventListener('click', (e) => {
        e.preventDefault();
        e.stopPropagation();
        toggleSelect(t.dataset.id, Number(t.dataset.index), e.shiftKey);
      });
      t.append(selBtn);
      const favBtn = el('button', 'tile-fav');
      favBtn.type = 'button';
      favBtn.append(icon('heart'));
      favBtn.addEventListener('click', (e) => {
        e.preventDefault();
        e.stopPropagation();
        const photo = state.source.find((x) => x.id === t.dataset.id);
        if (photo) toggleFavorite(photo);
      });
      t.append(favBtn);
      t.addEventListener('click', (e) => {
        if (e.metaKey || e.ctrlKey || e.button !== 0) return;
        if (selectedIds.size > 0) {
          e.preventDefault();
          toggleSelect(t.dataset.id, Number(t.dataset.index), e.shiftKey);
          return;
        }
        if (e.shiftKey) return;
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
    const sel = selectedIds.has(p.id);
    t.classList.toggle('selected', sel);
    const selBtn = t.querySelector('.tile-select');
    if (selBtn) {
      selBtn.setAttribute('aria-pressed', sel ? 'true' : 'false');
      selBtn.setAttribute('aria-label', sel ? 'Deselect photo' : 'Select photo');
    }
    const favBtn = t.querySelector('.tile-fav');
    if (favBtn) {
      const fav = favoriteIds.has(p.id);
      favBtn.setAttribute('aria-pressed', fav ? 'true' : 'false');
      favBtn.setAttribute('aria-label', fav ? 'Remove from favorites' : 'Add to favorites');
    }

    updateThumbnail(t, p);
    return t;
  }

  function updateThumbnail(t, p) {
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
  }

  // ---------- Viewer ----------

  const viewer = (() => {
    const root = $('viewer');
    const img = $('v-img');
    const loading = $('v-loading');
    const tagsBox = $('v-tags');
    let index = -1;
    let currentPhoto = null;
    let opener = null;
    let largeTimer = 0;
    let spinnerTimer = 0;
    let token = 0;
    let pushed = false;

    function clearTags() {
      tagsBox.hidden = true;
      tagsBox.replaceChildren();
    }

    function renderTags(list) {
      if (tagsData.state !== 'ready' || !list.length) {
        clearTags();
        return;
      }
      tagsBox.hidden = false;
      tagsBox.replaceChildren(...list.map((item) => el('span', 'v-tag', item.value)));
    }

    async function loadPhotoTags(p, t) {
      if (tagsData.state !== 'ready') {
        clearTags();
        return;
      }
      try {
        const data = await getJSON('/api/photos/' + encodeURIComponent(p.id) + '/tags');
        if (t !== token) return;
        renderTags(Array.isArray(data.tags) ? data.tags : []);
      } catch {
        if (t === token) clearTags();
      }
    }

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

    }

    function close(fromPopState) {
      if (root.hidden) return;
      root.hidden = true;
      clearTimeout(largeTimer);
      clearTimeout(spinnerTimer);
      loading.hidden = true;
      clearTags();
      token++;
      img.removeAttribute('src');
      document.body.classList.remove('viewer-open');
      $('app').removeAttribute('inert');
      if (pushed && !fromPopState) history.back();
      pushed = false;
      // Return focus to the tile that was opened, even if the grid was
      // re-rendered meanwhile.
      const p = currentPhoto || state.photos[index];
      const t = p && state.tiles.get(p.id);
      (t && t.isConnected ? t : opener)?.focus?.();
      index = -1;
      currentPhoto = null;
    }

    function show(i) {
      if (i < 0 || i >= state.photos.length) return;
      stage.classList.remove("enlarged");
      index = i;
      const p = state.photos[i];
      currentPhoto = p;
      $('v-name').textContent = p.name;
      $('v-name').dataset.id = p.id; // lets refresh() find it again
      const dl = $('v-download');
      dl.href = p.original + '?download=1';
      dl.setAttribute('download', p.name);
      dl.setAttribute('aria-label', 'Download original, ' + fmtSize(p.size));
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
      loadPhotoTags(p, t);
      refreshFavoriteView();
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
      const from = Math.max(0, Math.min(index - 5, state.photos.length - 10));
      const to = Math.min(state.photos.length, from + 10);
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
      items[index-from].focus({preventScroll:true});
    }

    // Keep the open photo in view when the list refreshes underneath.
    function refresh() {
      if (root.hidden || !currentPhoto) return;
      const id = $('v-name').dataset.id;
      const i = state.photos.findIndex((p) => p.id === id);
      if (i >= 0) index = i;
    }

    function refreshFavoriteView() {
      const btn = $('v-fav');
      if (!btn) return;
      if (root.hidden || !currentPhoto || favoritesData.state !== 'ready') {
        btn.hidden = true;
        return;
      }
      const fav = favoriteIds.has(currentPhoto.id);
      btn.hidden = false;
      btn.setAttribute('aria-pressed', fav ? 'true' : 'false');
      btn.textContent = fav ? 'Remove from favorites' : 'Add to favorites';
    }

    function refreshTagsView() {
      if (root.hidden || !currentPhoto) return;
      loadPhotoTags(currentPhoto, token);
    }

    const focusables = () => [...root.querySelectorAll('a[href], button:not(:disabled)')]
      .filter((e) => e.offsetParent !== null);

    root.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') { e.preventDefault(); close(); }
      else if (e.key === 'ArrowLeft') { e.preventDefault(); show(index - 1); }
      else if (e.key === 'ArrowRight') { e.preventDefault(); show(index + 1); }
      else if ((e.key === 'f' || e.key === 'F') && currentPhoto && favoritesData.state === 'ready') {
        e.preventDefault();
        toggleFavorite(currentPhoto);
      }
      else if (e.key === 'Tab') {
        const f = focusables();
        if (!f.length) return;
        const first = f[0], last = f[f.length - 1];
        if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
        else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
        else if (!root.contains(document.activeElement)) { e.preventDefault(); first.focus(); }
      }
    });

    $('v-fav')?.addEventListener('click', () => {
      if (currentPhoto) toggleFavorite(currentPhoto);
    });
    $('v-delete')?.addEventListener('click', async () => {
      if (!currentPhoto) return;
      const id = currentPhoto.id;
      const ok = await trashPhotoIDs([id]);
      if (ok) close();
    });
    $('v-close').addEventListener('click', () => close());
    window.addEventListener('popstate', () => close(true));

    // Swipe left/right on the image.
    let sx = 0, sy = 0, tracking = false;
    const stage = $('v-stage');
    root.addEventListener('click', e => {
      if (e.target === stage || e.target === root || e.target === $('v-strip')) close();
      if (e.target === img) stage.classList.toggle('enlarged');
    });
    stage.addEventListener('touchstart', (e) => {
      if (stage.classList.contains('enlarged') || e.touches.length !== 1) { tracking = false; return; }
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

    return { open, close, refresh, refreshTags: refreshTagsView, refreshFavorite: refreshFavoriteView };
  })();

  // ---------- Trash ----------

  let trashData = { items: [] };
  async function refreshTrashCount() {
    try {
      const data = await getJSON('/api/trash');
      trashData = data || { items: [] };
      const btn = $('trash-btn');
      if (btn) {
        const n = (trashData.items || []).length;
        btn.textContent = n ? 'Trash (' + n.toLocaleString() + ')' : 'Trash';
      }
      const emptyBtn = $('trash-empty');
      if (emptyBtn) emptyBtn.hidden = (trashData.items || []).length === 0;
    } catch { /* keep last count */ }
  }

  (() => {
    const dialog = $('trash-dialog');
    const btn = $('trash-btn');
    const list = $('trash-list');
    const emptyBtn = $('trash-empty');
    const closeBtn = $('trash-close');
    if (!dialog || !btn || !list) return;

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
            await Promise.all([refresh(), refreshTrashCount()]);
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
          el('span', 'dup-card-meta', it.album + ' · ' + fmtSize(it.size)),
          actions,
        );
        grid.append(card);
      }
      list.replaceChildren(grid);
    }

    btn.addEventListener('click', async () => {
      preferences.hidePopover?.();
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

  (() => {
    const dialog = $('duplicates-dialog');
    const btn = $('duplicates-btn');
    const list = $('dup-list');
    const closeBtn = $('dup-close');

    function render() {
      const groups = dupData.groups || [];
      if (!groups.length) {
        list.replaceChildren(el('p', 'dup-empty', 'No duplicate candidates found in this view.'));
        return;
      }
      const byId = new Map(state.source.map((p) => [p.id, p]));
      const sections = groups.map((g) => {
        const sec = el('div', 'dup-group');
        const badge = el('span', 'dup-badge', g.method === 'exact' ? 'Exact copy' : 'Similar');
        badge.dataset.method = g.method;
        const row = el('div', 'dup-row');
        for (const id of g.photos || []) {
          const p = byId.get(id);
          const card = el('button', 'dup-card');
          card.type = 'button';
          const im = el('img');
          im.alt = '';
          im.loading = 'lazy';
          im.src = p ? p.thumb : '/api/photos/' + encodeURIComponent(id) + '/thumb';
          const name = el('span', 'dup-card-name', p ? p.name : id);
          const metaText = p ? [p.album, p.width + '×' + p.height, fmtSize(p.size)].join(' · ') : '';
          const meta = el('span', 'dup-card-meta', metaText);
          card.append(im, name, meta);
          card.addEventListener('click', () => {
            dialog.close();
            let idx = state.photos.findIndex((item) => item.id === id);
            if (idx < 0 && byId.has(id)) {
              placeReturn = null;
              search.value = '';
              renderGallery();
              idx = state.photos.findIndex((item) => item.id === id);
            }
            if (idx >= 0) viewer.open(idx, state.tiles.get(id));
          });
          row.append(card);
        }
        sec.append(badge, row);
        return sec;
      });
      list.replaceChildren(...sections);
    }

    btn.addEventListener('click', async () => {
      if (preferences.matches(':popover-open')) preferences.hidePopover();
      await refreshDuplicates(true);
      if (dupState !== 'ready') return;
      render();
      if (!dialog.open) dialog.showModal();
    });
    closeBtn.addEventListener('click', () => dialog.close());
    dialog.addEventListener('click', (e) => {
      if (e.target === dialog) dialog.close();
    });
  })();


  // ---------- People (opt-in via PIPHOTOS_PEOPLE=true) ----------

  (() => {
    const dialog = $('people-dialog');
    const navLink = $('people-nav');
    const listBox = $('people-list');
    const detailBox = $('people-detail');
    const closeBtn = $('people-close');
    const purgeBtn = $('people-purge');
    let activePersonId = 0;

    async function postJSON(url, body) {
      const res = await fetch(url, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body || {}),
      });
      if (!res.ok) throw new Error('Request failed');
      return res.json();
    }

    async function reloadAll(showDetailId) {
      peopleChecked = 0;
      const data = await getJSON('/api/people?album=' + encodeURIComponent(state.album));
      peopleData = data || { state: 'unavailable', people: [] };
      personNames.clear();
      for (const pe of peopleData.people || []) {
        if (!pe.name) continue;
        for (const id of pe.photos || []) {
          let set = personNames.get(id);
          if (!set) { set = new Set(); personNames.set(id, set); }
          set.add(pe.name);
        }
      }
      renderGallery();
      if (showDetailId) await openDetail(showDetailId);
      else renderList();
    }

    function renderList() {
      activePersonId = 0;
      detailBox.hidden = true;
      detailBox.replaceChildren();
      listBox.hidden = false;
      const people = peopleData.people || [];
      if (!people.length) {
        listBox.replaceChildren(el('p', 'dup-empty', 'No people detected yet in this view.'));
        return;
      }
      const grid = el('div', 'people-grid');
      for (const pe of people) {
        const card = el('button', 'person-card');
        card.type = 'button';
        const im = el('img');
        im.alt = '';
        im.loading = 'lazy';
        im.src = '/api/faces/' + encodeURIComponent(pe.coverFace) + '/crop';
        card.append(
          im,
          el('span', 'person-name', pe.name || 'Unnamed'),
          el('span', 'person-count', pe.count + (pe.count === 1 ? ' photo' : ' photos')),
        );
        card.addEventListener('click', () => openDetail(pe.id));
        grid.append(card);
      }
      listBox.replaceChildren(grid);
    }

    async function openDetail(personId) {
      activePersonId = personId;
      let detail;
      try {
        detail = await getJSON('/api/people/' + encodeURIComponent(personId) + '?album=' + encodeURIComponent(state.album));
      } catch {
        renderList();
        return;
      }
      listBox.hidden = true;
      detailBox.hidden = false;

      const topBar = el('div', 'people-bar');
      const backBtn = el('button', null, '← All people');
      backBtn.type = 'button';
      backBtn.addEventListener('click', renderList);
      topBar.append(backBtn);

      if (detail.name) {
        const filterBtn = el('button', null, 'Show in Photos');
        filterBtn.type = 'button';
        filterBtn.addEventListener('click', () => {
          search.value = detail.name;
          dialog.close();
          renderGallery();
          window.scrollTo(0, 0);
        });
        topBar.append(filterBtn);
      }

      const renameForm = el('form', 'people-bar');
      const nameInput = el('input');
      nameInput.type = 'text';
      nameInput.maxLength = 64;
      nameInput.placeholder = 'Name this person';
      nameInput.value = detail.name || '';
      nameInput.setAttribute('aria-label', 'Person name');
      const saveBtn = el('button', null, 'Save name');
      saveBtn.type = 'submit';
      renameForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        await postJSON('/api/people/' + encodeURIComponent(personId), { action: 'rename', name: nameInput.value.trim() });
        await reloadAll(personId);
      });
      renameForm.append(nameInput, saveBtn);

      const actionBar = el('div', 'people-bar');
      const others = (peopleData.people || []).filter((p) => p.id !== personId);
      if (others.length) {
        const sel = el('select');
        sel.setAttribute('aria-label', 'Merge into person');
        for (const o of others) {
          const opt = el('option', null, (o.name || 'Unnamed') + ' (' + o.count + ')');
          opt.value = String(o.id);
          sel.append(opt);
        }
        const mergeBtn = el('button', null, 'Merge into');
        mergeBtn.type = 'button';
        mergeBtn.addEventListener('click', async () => {
          const targetId = Number(sel.value);
          if (!targetId) return;
          await postJSON('/api/people/' + encodeURIComponent(personId), { action: 'merge', targetId });
          await reloadAll(targetId);
        });
        actionBar.append(sel, mergeBtn);
      }
      const forgetBtn = el('button', 'people-danger', 'Forget person');
      forgetBtn.type = 'button';
      forgetBtn.addEventListener('click', async () => {
        await postJSON('/api/people/' + encodeURIComponent(personId), { action: 'forget' });
        await reloadAll(0);
      });
      actionBar.append(forgetBtn);

      const grid = el('div', 'people-faces');
      const byId = new Map(state.source.map((p) => [p.id, p]));
      for (const face of detail.faces || []) {
        const card = el('div', 'face-card');
        const im = el('img');
        im.alt = '';
        im.loading = 'lazy';
        im.src = '/api/faces/' + encodeURIComponent(face.id) + '/crop';
        im.addEventListener('click', () => {
          const p = byId.get(face.photo);
          if (!p) return;
          dialog.close();
          let idx = state.photos.findIndex((item) => item.id === face.photo);
          if (idx < 0) {
            placeReturn = null;
            search.value = '';
            renderGallery();
            idx = state.photos.findIndex((item) => item.id === face.photo);
          }
          if (idx >= 0) viewer.open(idx, state.tiles.get(face.photo));
        });
        const actions = el('div', 'face-actions');
        if (face.status !== 'confirmed') {
          const cBtn = el('button', null, '✓');
          cBtn.type = 'button';
          cBtn.setAttribute('aria-label', 'Confirm face');
          cBtn.addEventListener('click', async () => {
            await postJSON('/api/faces/' + encodeURIComponent(face.id), { action: 'confirm' });
            await reloadAll(personId);
          });
          actions.append(cBtn);
        }
        const rBtn = el('button', null, 'Reject');
        rBtn.type = 'button';
        rBtn.addEventListener('click', async () => {
          await postJSON('/api/faces/' + encodeURIComponent(face.id), { action: 'reject' });
          await reloadAll(personId);
        });
        const sBtn = el('button', null, 'Split');
        sBtn.type = 'button';
        sBtn.addEventListener('click', async () => {
          await postJSON('/api/faces/' + encodeURIComponent(face.id), { action: 'split' });
          await reloadAll(personId);
        });
        const eBtn = el('button', null, 'Exclude');
        eBtn.type = 'button';
        eBtn.addEventListener('click', async () => {
          await postJSON('/api/faces/' + encodeURIComponent(face.id), { action: 'exclude' });
          await reloadAll(personId);
        });
        actions.append(rBtn, sBtn, eBtn);
        card.append(im, actions);
        grid.append(card);
      }

      detailBox.replaceChildren(topBar, renameForm, actionBar, grid);
    }

    navLink.addEventListener('click', async (e) => {
      e.preventDefault();
      if (navLink.getAttribute('aria-disabled') === 'true') return;
      nav.classList.remove('open');
      try {
        await reloadAll(0);
        if (!dialog.open) dialog.showModal();
      } catch { /* ignore when unavailable */ }
    });
    closeBtn.addEventListener('click', () => dialog.close());
    purgeBtn.addEventListener('click', async () => {
      await postJSON('/api/people/purge', {});
      await reloadAll(0);
    });
    dialog.addEventListener('click', (e) => {
      if (e.target === dialog) dialog.close();
    });
  })();

  // ---------- Drive & Files (read-only) ----------

  (() => {
    const dialog = $('files-dialog');
    const navLink = $('files-nav');
    const rootBadge = $('files-root');
    const refreshBtn = $('files-refresh');
    const closeBtn = $('files-close');
    const summaryBox = $('files-summary');
    const barBox = $('files-bar');
    const mapBox = $('files-treemap');
    const treeBox = $('files-tree');
    const contentsBox = $('files-contents');
    if (!dialog || !navLink) return;

    const COLORS = ['#2a92fe', '#10b981', '#f59e0b', '#8b5cf6', '#06b6d4', '#ec4899', '#6366f1', '#14b8a6', '#f97316'];
    const SLATE = '#64748b';
    let treeData = null;
    let currentPath = '';
    let expanded = new Set(['']);
    let dirReq = 0;
    const nodeByPath = new Map();
    const parentByPath = new Map();

    function indexTree(node, parentPath) {
      nodeByPath.set(node.path, node);
      if (parentPath != null) parentByPath.set(node.path, parentPath);
      for (const c of node.children || []) indexTree(c, node.path);
    }

    function expandAncestors(p) {
      let cur = parentByPath.get(p);
      while (cur != null) {
        expanded.add(cur);
        cur = parentByPath.get(cur);
      }
    }

    function colorFor(name, idx) {
      if (name === 'photos') return '#2a92fe';
      return COLORS[idx % COLORS.length];
    }

    function renderSummary() {
      if (!treeData) {
        summaryBox.replaceChildren(el('p', 'fdir-note', 'Loading drive usage…'));
        return;
      }
      const disk = treeData.disk || { totalBytes: 0, usedBytes: 0, freeBytes: 0 };
      const root = treeData.root;
      const topDirs = (root?.children || []).filter((c) => c.size > 0);
      const total = disk.totalBytes || Math.max(1, root?.size || 0);
      const scannedBytes = root?.size || 0;
      const otherBytes = disk.usedBytes > scannedBytes ? disk.usedBytes - scannedBytes : 0;

      const meta = el('div', 'files-disk-meta');
      const pct = total > 0 ? Math.round((disk.usedBytes / total) * 100) : 0;
      meta.append(
        el('strong', null, fmtSize(disk.usedBytes) + ' used of ' + fmtSize(total) + ' (' + pct + '%)'),
        el('span', null, fmtSize(disk.freeBytes) + ' free · ' + (root?.files || 0).toLocaleString() + ' readable files'),
      );

      const bar = el('div', 'files-disk-bar');
      bar.setAttribute('role', 'img');
      bar.setAttribute('aria-label', 'Disk usage breakdown');
      const legend = el('div', 'files-legend');

      const addSeg = (label, bytes, color, cls) => {
        if (bytes <= 0) return;
        const widthPct = Math.max(0.4, (bytes / total) * 100);
        const seg = el('div', 'files-disk-seg' + (cls ? ' ' + cls : ''));
        seg.style.width = widthPct + '%';
        if (color) seg.style.background = color;
        seg.title = label + ': ' + fmtSize(bytes);
        bar.append(seg);

        const item = el('span', 'files-legend-item');
        const dot = el('span', 'files-dot');
        dot.style.background = color || (cls === 'free' ? '#ececea' : '#c5cbd3');
        item.append(dot, document.createTextNode(label + ' · ' + fmtSize(bytes)));
        legend.append(item);
      };

      topDirs.slice(0, 6).forEach((c, i) => addSeg(c.name, c.size, colorFor(c.name, i)));
      const restTop = topDirs.slice(6).reduce((s, c) => s + c.size, 0);
      if (restTop > 0) addSeg('Other folders', restTop, '#94a3b8');
      if (root?.directSize > 0) addSeg('Root files', root.directSize, SLATE);
      if (otherBytes > 0) addSeg('System / restricted', otherBytes, null, 'other');
      addSeg('Free', disk.freeBytes, null, 'free');

      summaryBox.replaceChildren(meta, bar, legend);
    }

    function openAlbumInGallery(albumKey) {
      dialog.close();
      placeReturn = null;
      search.value = '';
      if (favoritesOnly) {
        favoritesOnly = false;
        updateNavCurrent();
      }
      if (albumKey && albumKey !== state.album) selectAlbum(albumKey);
      else renderGallery();
      $('products')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }

    function renderBar(node) {
      if (!node) { barBox.hidden = true; return; }
      barBox.hidden = false;
      const crumbs = el('nav', 'files-crumbs');
      crumbs.setAttribute('aria-label', 'Folder path');
      const parts = node.path ? node.path.split('/') : [];

      const mkCrumb = (label, targetPath, isCurrent) => {
        const b = el('button', 'files-crumb', label);
        b.type = 'button';
        if (isCurrent) b.setAttribute('aria-current', 'location');
        else b.addEventListener('click', () => selectPath(targetPath));
        return b;
      };

      crumbs.append(mkCrumb(treeData.rootName || 'Drive', '', parts.length === 0));
      let acc = '';
      parts.forEach((seg, i) => {
        acc = acc ? acc + '/' + seg : seg;
        const target = acc;
        crumbs.append(el('span', 'files-crumb-sep', '/'));
        crumbs.append(mkCrumb(seg, target, i === parts.length - 1));
      });

      const right = el('div', 'files-bar-right');
      const summaryText = node.unreadable
        ? 'Restricted permissions'
        : node.files.toLocaleString() + (node.files === 1 ? ' file' : ' files') + ' · ' + fmtSize(node.size);
      right.append(el('span', null, summaryText));
      if (node.albumKey) {
        const btn = el('button', 'files-open-album', 'Open in Photos ↗');
        btn.type = 'button';
        btn.addEventListener('click', () => openAlbumInGallery(node.albumKey));
        right.append(btn);
      }

      barBox.replaceChildren(crumbs, right);
    }

    function splitTreemap(items, x, y, w, h, out) {
      if (!items.length || w <= 0 || h <= 0) return;
      if (items.length === 1) {
        out.push({ item: items[0], x, y, w, h });
        return;
      }
      const total = items.reduce((s, it) => s + it.size, 0);
      if (total <= 0) return;
      let half = 0;
      let split = 0;
      for (let i = 0; i < items.length - 1; i++) {
        half += items[i].size;
        split = i + 1;
        if (half >= total / 2) break;
      }
      const a = items.slice(0, split);
      const b = items.slice(split);
      const ratio = half / total;
      if (w >= h) {
        const aw = w * ratio;
        splitTreemap(a, x, y, aw, h, out);
        splitTreemap(b, x + aw, y, w - aw, h, out);
      } else {
        const ah = h * ratio;
        splitTreemap(a, x, y, w, ah, out);
        splitTreemap(b, x, y + ah, w, h - ah, out);
      }
    }

    function renderTreemap(node) {
      if (!node) { mapBox.replaceChildren(); return; }
      if (node.unreadable) {
        mapBox.replaceChildren(el('div', 'files-treemap-empty', 'Permission denied — the piphotos service account cannot read this folder.'));
        return;
      }
      const items = [];
      (node.children || []).forEach((c, i) => {
        if (c.size > 0) items.push({ label: c.name, path: c.path, size: c.size, files: c.files, color: colorFor(c.name, i), isDir: true });
      });
      if (node.directSize > 0) {
        items.push({ label: items.length ? 'Files here' : (node.name + ' (files)'), path: node.path, size: node.directSize, files: node.directFiles, color: SLATE, isDir: false });
      }
      items.sort((a, b) => b.size - a.size);
      if (!items.length) {
        mapBox.replaceChildren(el('div', 'files-treemap-empty', 'This folder is empty (or contains only restricted/zero-byte items).'));
        return;
      }

      const w = mapBox.clientWidth || 600;
      const h = mapBox.clientHeight || 208;
      const rects = [];
      splitTreemap(items, 0, 0, w, h, rects);
      const frag = document.createDocumentFragment();
      for (const r of rects) {
        const pctX = (r.x / w) * 100;
        const pctY = (r.y / h) * 100;
        const pctW = (r.w / w) * 100;
        const pctH = (r.h / h) * 100;
        const btn = el('button', 'files-block' + (r.isDir ? '' : ' static'));
        btn.type = 'button';
        btn.style.left = pctX + '%';
        btn.style.top = pctY + '%';
        btn.style.width = pctW + '%';
        btn.style.height = pctH + '%';
        const inner = el('div', 'files-block-inner');
        inner.style.background = r.color;
        if (r.w >= 46 && r.h >= 28) inner.append(el('span', 'files-block-name', r.label));
        if (r.w >= 64 && r.h >= 46) inner.append(el('span', 'files-block-size', fmtSize(r.size)));
        btn.title = r.label + ' · ' + fmtSize(r.size) + ' (' + r.files.toLocaleString() + (r.files === 1 ? ' file' : ' files') + ')';
        btn.append(inner);
        if (r.isDir) btn.addEventListener('click', () => selectPath(r.path));
        else btn.disabled = true;
        frag.append(btn);
      }
      mapBox.replaceChildren(frag);
    }

    function renderTreeNode(node, depth, maxSiblingSize, out) {
      const hasChildren = (node.children || []).length > 0;
      const isOpen = expanded.has(node.path);
      const row = el('div', 'ftree-row' + (node.path === currentPath ? ' active' : ''));
      row.setAttribute('role', 'treeitem');
      row.setAttribute('aria-selected', node.path === currentPath ? 'true' : 'false');
      if (hasChildren) row.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
      row.style.setProperty('--depth', String(depth));

      const toggle = el('button', 'ftree-toggle' + (hasChildren ? '' : ' spacer'), isOpen ? '▾' : '▸');
      toggle.type = 'button';
      toggle.tabIndex = hasChildren ? 0 : -1;
      toggle.setAttribute('aria-label', isOpen ? 'Collapse ' + node.name : 'Expand ' + node.name);
      toggle.addEventListener('click', (e) => {
        e.stopPropagation();
        if (expanded.has(node.path)) expanded.delete(node.path);
        else expanded.add(node.path);
        renderTree();
      });

      const ico = icon(node.unreadable ? 'lock' : 'folder', 'ftree-icon');
      const name = el('span', 'ftree-name', node.name);
      row.append(toggle, ico, name);

      if (node.unreadable) {
        row.append(el('span', 'ftree-lock', 'locked'));
      } else {
        if (depth > 0 && maxSiblingSize > 0) {
          const meter = el('span', 'ftree-meter');
          const fill = el('span', 'ftree-meter-fill');
          fill.style.width = Math.max(node.size > 0 ? 4 : 0, Math.round((node.size / maxSiblingSize) * 100)) + '%';
          meter.append(fill);
          row.append(meter);
        }
        row.append(el('span', 'ftree-size', fmtSize(node.size)));
      }
      row.addEventListener('click', () => selectPath(node.path));
      out.push(row);

      if (hasChildren && isOpen) {
        const sibMax = Math.max(1, ...node.children.map((c) => c.size));
        for (const c of node.children) renderTreeNode(c, depth + 1, sibMax, out);
      }
    }

    function renderTree() {
      if (!treeData?.root) { treeBox.replaceChildren(); return; }
      const out = [];
      renderTreeNode(treeData.root, 0, Math.max(1, treeData.root.size), out);
      treeBox.replaceChildren(...out);
    }

    function openPhotoById(id, albumKey) {
      let idx = state.photos.findIndex((item) => item.id === id);
      if (idx >= 0) {
        dialog.close();
        viewer.open(idx, state.tiles.get(id));
        return;
      }
      if (state.source.some((item) => item.id === id)) {
        dialog.close();
        placeReturn = null;
        search.value = '';
        if (favoritesOnly) { favoritesOnly = false; updateNavCurrent(); }
        renderGallery();
        idx = state.photos.findIndex((item) => item.id === id);
        if (idx >= 0) viewer.open(idx, state.tiles.get(id));
        return;
      }
      openAlbumInGallery(albumKey || ALL);
    }

    async function loadDir(p) {
      const req = ++dirReq;
      contentsBox.replaceChildren(el('p', 'fdir-note', 'Loading…'));
      let data;
      try {
        data = await getJSON('/api/storage/dir?path=' + encodeURIComponent(p));
      } catch (err) {
        if (req !== dirReq) return;
        const msg = err.status === 403
          ? 'Permission denied — this directory is restricted on the Pi.'
          : 'Could not load directory contents.';
        contentsBox.replaceChildren(el('p', 'fdir-note', msg));
        return;
      }
      if (req !== dirReq) return;
      const entries = data.entries || [];
      if (!entries.length) {
        contentsBox.replaceChildren(el('p', 'fdir-note', 'No items in this folder.'));
        return;
      }
      const frag = document.createDocumentFragment();
      for (const ent of entries) {
        if (ent.isDir) {
          const b = el('button', 'fdir-row');
          b.type = 'button';
          b.append(icon(ent.unreadable ? 'lock' : 'folder', 'fdir-icon'), el('span', 'fdir-name', ent.name));
          if (ent.unreadable) {
            b.append(el('span', 'fdir-badge', 'Restricted'));
          } else {
            const dn = nodeByPath.get(ent.path);
            if (dn) b.append(el('span', 'fdir-meta', fmtSize(dn.size)));
          }
          b.addEventListener('click', () => selectPath(ent.path));
          frag.append(b);
          continue;
        }
        const row = ent.photoId ? el('button', 'fdir-row') : el('div', 'fdir-row');
        if (ent.photoId) {
          row.type = 'button';
          const im = el('img', 'fdir-thumb');
          im.alt = '';
          im.loading = 'lazy';
          im.src = ent.thumb;
          row.append(im);
          row.addEventListener('click', () => openPhotoById(ent.photoId, data.albumKey));
        } else {
          row.append(icon('file', 'fdir-icon'));
        }
        row.append(el('span', 'fdir-name', ent.name), el('span', 'fdir-meta', fmtSize(ent.size)));
        frag.append(row);
      }
      if (data.truncated) {
        frag.append(el('p', 'fdir-note', 'Showing top 200 largest files out of ' + data.totalFiles.toLocaleString() + '.'));
      }
      contentsBox.replaceChildren(frag);
    }

    function selectPath(p) {
      currentPath = nodeByPath.has(p) ? p : '';
      expandAncestors(currentPath);
      const node = nodeByPath.get(currentPath);
      renderBar(node);
      renderTreemap(node);
      renderTree();
      loadDir(currentPath);
    }

    async function loadTree(force) {
      refreshBtn.disabled = true;
      if (!treeData) {
        summaryBox.replaceChildren(el('p', 'fdir-note', 'Scanning drive…'));
        mapBox.replaceChildren(el('div', 'files-treemap-empty', 'Scanning drive…'));
        treeBox.replaceChildren();
        contentsBox.replaceChildren();
      }
      try {
        const url = force ? '/api/storage?refresh=1' : '/api/storage';
        const data = await getJSON(url);
        treeData = data;
        nodeByPath.clear();
        parentByPath.clear();
        if (data.root) indexTree(data.root, null);
        rootBadge.textContent = data.rootName || '';
        rootBadge.hidden = !data.rootName;
        renderSummary();
        selectPath(currentPath);
      } catch {
        summaryBox.replaceChildren(el('p', 'fdir-note', 'Drive view is unavailable.'));
        mapBox.replaceChildren(el('div', 'files-treemap-empty', 'Could not scan storage.'));
      } finally {
        refreshBtn.disabled = false;
      }
    }

    function openFiles() {
      nav.classList.remove('open');
      if (!dialog.open) dialog.showModal();
      loadTree(false);
    }

    navLink.addEventListener('click', (e) => {
      e.preventDefault();
      openFiles();
    });
    refreshBtn?.addEventListener('click', () => loadTree(true));
    closeBtn?.addEventListener('click', () => dialog.close());
    dialog.addEventListener('click', (e) => {
      if (e.target === dialog) dialog.close();
    });
    new ResizeObserver(() => {
      if (dialog.open && treeData) renderTreemap(nodeByPath.get(currentPath));
    }).observe(mapBox);

    if (location.hash === '#files') {
      requestAnimationFrame(openFiles);
    }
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

// Resolve photo IDs against the current gallery. No original GPS is needed.
function createAtlas(){
const dialog=document.querySelector('#atlas'),$=s=>dialog.querySelector(s),canvas=$('canvas'),ctx=canvas.getContext('2d')
const points=[],groups=[],links=[],all=[]
const left=-1.5,right=1.5,top=-1.05,bottom=1.05
const place=p=>p.group.name
const crossCountry=(a,b)=>a.country!==b.country
// Relax once per data change. Keep neighbours close and leave room between countries.
function arrangePlaces(){
 if(groups.length<8)return
 const countries=new Map()
 for(const g of groups){
  if(!countries.has(g.country))countries.set(g.country,[])
  countries.get(g.country).push(g)
 }
 const spacing=Math.min(.36,1.08/Math.sqrt(groups.length))
 const edges=links.filter(([a,b])=>a.list&&b.list&&!crossCountry(a,b))
 for(let step=0;step<120;step++){
  for(const members of countries.values()){
   const cx=members.reduce((v,g)=>v+g.x,0)/members.length
   const cy=members.reduce((v,g)=>v+g.y,0)/members.length
   for(const g of members){
    g.x+=(cx-g.x)*.06-g.x*.012
    g.y+=(cy-g.y)*.06-g.y*.025
   }
  }
  function move(a,b,strength){
   const dx=(b.x-a.x)*strength,dy=(b.y-a.y)*strength
   a.x+=dx;a.y+=dy;b.x-=dx;b.y-=dy
  }
  for(const [a,b] of edges)move(a,b,.045)
  for(let i=0;i<groups.length;i++){
   const a=groups[i]
   for(let j=0;j<i;j++){
    const b=groups[j],d=Math.hypot(a.x-b.x,a.y-b.y)||.0001
    const gap=spacing*(crossCountry(a,b)?1.85:1)
    if(d<gap)move(a,b,.42*(1-gap/d))
   }
  }
 }
 const sx=.98/Math.max(.1,...groups.map(g=>Math.abs(g.x)))
 const sy=.66/Math.max(.1,...groups.map(g=>Math.abs(g.y)))
 for(const g of groups){
  for(const p of g.list.slice(1)){
   p.x=g.x*sx+(p.x-g.x)*.42
   p.y=g.y*sy+(p.y-g.y)*.42
  }
  g.x*=sx;g.y*=sy
 }
}
// Cover the first two columns and rows without reordering the gallery.
const spotlight=document.createElement('div')
spotlight.className='map-spotlight'
spotlight.setAttribute('aria-hidden','true')
let idleTimer,previewPoint
function resetSpotlight(){
 clearTimeout(idleTimer)
 spotlight.remove()
 previewPoint=null
 idleTimer=setTimeout(showSpotlight,5000)
}
function showSpotlight(){
 const point=points[cycle],grid=gallery.firstElementChild
 if(!point||!inView||document.hidden||still.matches||mobile.matches||scrollY>1||
    hover||drag||dialog.matches(':modal')||!document.getElementById('viewer').hidden||
    search.value||search===document.activeElement||gallery.contains(document.activeElement)||
    document.querySelector('#settings[aria-expanded=true]')||!grid?.classList.contains('grid'))return
 const end=grid.children[Number(columns.value)+1]
 if(!end||end.offsetTop===grid.firstChild.offsetTop||!point.img.src)return
 const start=grid.firstChild.getBoundingClientRect(),last=end.getBoundingClientRect()
 const img=new Image()
 previewPoint=point
 img.onload=()=>{
  if(previewPoint!==point||img.naturalWidth<=1)return
  spotlight.style.width=last.right-start.left+'px'
  spotlight.style.height=last.bottom-start.top+'px'
  spotlight.replaceChildren(img)
  gallery.append(spotlight)
  img.animate([{opacity:0},{opacity:1}],{duration:400})
 }
 img.src=point.img.src
}
for(const event of ['pointermove','pointerdown','keydown','wheel','scroll','resize','focusin','input']){
 window.addEventListener(event,resetSpotlight,{passive:true})
}
function update(cards,data){
 resetSpotlight()
 points.length=groups.length=links.length=all.length=0
 cycle=elapsed=0
 hover=selected=null
 $('.inspect').hidden=true
 const visible=new Map(cards.map(card=>[card.dataset.id,card]))
 const buckets=(data.places||[]).map(p=>({
  name:p.label,country:p.country,cards:p.photos.map(id=>visible.get(id)).filter(Boolean)
 })).filter(g=>g.cards.length).sort((a,b)=>b.cards.length-a.cards.length||a.name.localeCompare(b.name))
 const located=buckets.reduce((sum,g)=>sum+g.cards.length,0)
 const byPhoto=new Map()
 for(const group of buckets.slice(0,96)){
  const n=groups.length,angle=n*2.4+.55
  const radius=n?Math.min(1,.27+.77*Math.sqrt(n/Math.max(4,Math.min(96,buckets.length)-1))):0
  const card=group.cards[0]
  Object.assign(group,{group,card,img:card.firstChild,color:'#2A92FE',list:[group],
   x:Math.cos(angle)*radius,y:Math.sin(angle)*radius*.68,z:Math.sin(n*7)*.13})
  groups.push(group)
  points.push(group)
  for(const c of group.cards)byPhoto.set(c.dataset.id,group)
 }
 // A place gets one representative first. Share spare dots across visits.
 for(let j=1;points.length<96;j++){
  const before=points.length
  for(const group of groups){
   if(j>=group.cards.length||points.length>=96)break
   const card=group.cards[j],a=(j-1)*2.4+.68,r=.09+.044*Math.sqrt(j)
   const point={group,card,img:card.firstChild,country:group.country,color:group.color,
    x:group.x+Math.cos(a)*r,y:group.y+Math.sin(a)*r,z:Math.sin(points.length*7)*.13}
   group.list.push(point)
   points.push(point)
   links.push([group,point])
  }
  if(points.length===before)break
 }
 const pairs=new Set()
 for(const [from,to] of data.links||[]){
  const a=byPhoto.get(from),b=byPhoto.get(to)
  if(!a||!b||a===b)continue
  const key=[groups.indexOf(a),groups.indexOf(b)].sort().join(':')
  if(!pairs.has(key)){links.push([a,b]);pairs.add(key)}
 }
 arrangePlaces()
 all.push(...points)
 const empty={disabled:'Location sharing is off',unavailable:'Locations unavailable',indexing:'Indexing locations…',loading:'Loading locations…'}
 $('#stats').textContent=located?located+' of '+cards.length+' photos · '+buckets.length+(buckets.length===1?' place':' places'):empty[data.state]||'No matching locations'
 resize()
}
let seed=17
function rand(){seed=seed*16807%2147483647;return seed/2147483647}

const labelFont='400 13px '+getComputedStyle(document.body).fontFamily
let w,h,scale,scaleX,zoom=1,yaw=0,tilt=0,selected,hover,drag
// Scale particle density and padding with the current set of projected locations.
function buildDust(x0,x1,y0,y1){
 const pad=Math.max(.32,Math.min(x1-x0,y1-y0)*.24)
 const width=x1-x0+2*pad,height=y1-y0+2*pad
 return Array.from({length:Math.min(7000,Math.ceil(width*height*255))},()=>{
  const x=rand()*width,y=rand()*height,z=(rand()*2-1)*Math.min(width,height)*.36
  const fade=Math.min(1,Math.min(x,width-x,y,height-y)/pad)
  return {x:x0-pad+x,y:y0-pad+y,z,ink:'rgba(89,109,140,'+((.11+.18*rand())*fade)+')'}
 })
}
const dust=buildDust(left,right,top,bottom)
const backdrop=document.createElement('canvas'),dots=backdrop.getContext('2d')
backdrop.className='header-dots'
backdrop.setAttribute('aria-hidden','true')
dialog.parentElement.append(backdrop)
let bw=0,bh=0
function drawBackdrop(){
 dots.clearRect(0,0,bw,bh)
 const count=Math.ceil(bw*bh/340)
 for(let i=0;i<count;i++){
  const p=dust[i%dust.length]
  const x=(p.x*937+i*137.1+panX*.22+p.z*Math.sin(yaw)*46)%bw
  const y=(p.y*823+i*91.7+panY*.22-p.z*Math.sin(tilt)*46)%bh
  dots.fillStyle=p.ink
  dots.fillRect(x<0?x+bw:x,y<0?y+bh:y,1.3,1.3)
 }
}
function project(p){
 const zf=zoom*flyZoom
 const x=p.x-(left+right)/2,y=p.y-(top+bottom)/2,z=p.z*Math.cos(yaw)-x*Math.sin(yaw)
 p.u=w/2+scaleX*zf*(x*Math.cos(yaw)+p.z*Math.sin(yaw))
 p.v=h/2+scale*zf*(y*Math.cos(tilt)-z*Math.sin(tilt))
}
// Animate independently of the orbit so a hovered or selected dot still pulses.
const pulse=document.createElement('span')
pulse.className='node-pulse'
pulse.setAttribute('aria-hidden','true')
pulse.hidden=true
canvas.after(pulse)
let cycle=0,elapsed=0
let panX=0,panY=0
let flyT=1.7,flyFromX=0,flyFromY=0,flyZoom=1,flyFromPoint=null
const easeInOut=t=>t<.5?4*t*t*t:1-Math.pow(-2*t+2,3)/2
function draw(dt=0){
 ctx.clearRect(0,0,w,h)
 const compact=!dialog.matches(":modal")
 if(compact&&points.length&&!hover&&!drag&&flyT<1.7){
  flyT=still.matches?1.7:Math.min(1.7,flyT+dt/2.0)
  flyZoom=1
 }else if(!compact||flyT>=1.7){
  flyZoom=1
 }
 all.forEach(project)
 const focus=compact?(hover?.list?.[0]||hover||points[cycle]):selected
 if(compact&&points.length){
  const target=points[cycle]
  const smooth=still.matches?1:1-Math.exp(-4.2*dt)
  if(!hover&&!drag){
   const destX=(w/2-target.u)*.62+w*.15
   const destY=(h/2-target.v)*.85
   if(flyT<1){
    const e=easeInOut(flyT)
    panX=flyFromX+(destX-flyFromX)*e
    panY=flyFromY+(destY-flyFromY)*e
   }else{
    panX+=(destX-panX)*smooth
    panY+=(destY-panY)*smooth
   }
  }
  for(const p of all){p.u+=panX;p.v+=panY}
 }
 if(compact) drawBackdrop()
 else for(const p of dust){project(p);ctx.fillStyle=p.ink;ctx.fillRect(p.u,p.v,1.3,1.3)}
 const visible=p=>p&&p.u>9&&p.u<w-9&&p.v>9&&p.v<h-9
 pulse.hidden=!visible(focus)||(compact&&flyT<.92)
 if(!pulse.hidden)pulse.style.transform='translate3d('+focus.u+'px,'+focus.v+'px,0)'
 for(const [a,b] of links){
 ctx.strokeStyle='#2A92FE'
 const international=crossCountry(a,b)
 ctx.globalAlpha=international?.16:.34
 ctx.lineWidth=.95
 ctx.beginPath()
 ctx.moveTo(a.u,a.v)
 if(international){
  const dx=b.u-a.u,dy=b.v-a.v
  // Keep the arc on the same side throughout the rotation.
  const bend=(a.x<b.x?-1:1)*Math.min(.32,h*.32/Math.max(1,Math.hypot(dx,dy)))
  ctx.quadraticCurveTo((a.u+b.u)/2-dy*bend,(a.v+b.v)/2+dx*bend,b.u,b.v)
 }else ctx.lineTo(b.u,b.v)
 ctx.stroke()
 }
 if(compact&&flyT<1.7&&flyFromPoint&&focus&&flyFromPoint!==focus){
  const a=flyFromPoint,b=focus
  const dx=b.u-a.u,dy=b.v-a.v
  const bend=(a.x<b.x?-1:1)*Math.min(.26,h*.28/Math.max(1,Math.hypot(dx,dy)))
  const cx=(a.u+b.u)/2-dy*bend,cy=(a.v+b.v)/2+dx*bend
  const e=easeInOut(Math.min(1,flyT))
  const alpha=flyT<=1?1:Math.pow(Math.max(0,1-(flyT-1)/.7),1.5)
  const pt=s=>{const k=1-s;return [k*k*a.u+2*k*s*cx+s*s*b.u,k*k*a.v+2*k*s*cy+s*s*b.v]}
  ctx.save()
  ctx.strokeStyle='#2A92FE'
  ctx.globalAlpha=alpha
  ctx.lineWidth=2.2
  ctx.shadowColor='#2A92FE'
  ctx.shadowBlur=8
  ctx.beginPath()
  ctx.moveTo(a.u,a.v)
  for(let i=1;i<=24;i++){const [px,py]=pt(e*i/24);ctx.lineTo(px,py)}
  ctx.stroke()
  if(flyT<1){
   const [tx,ty]=pt(e)
   ctx.fillStyle='#2A92FE'
   ctx.beginPath();ctx.arc(tx,ty,4.2,0,Math.PI*2);ctx.fill()
   ctx.shadowBlur=0
   ctx.fillStyle='#ffffff'
   ctx.beginPath();ctx.arc(tx,ty,1.8,0,Math.PI*2);ctx.fill()
  }
  ctx.restore()
 }
 ctx.globalAlpha=1
 for(const p of all){
 const big=p===focus||(!compact&&p===hover),r=big?6:p.list?3.9:2.3
 ctx.shadowColor=p.color;ctx.shadowBlur=big?10:0
 ctx.fillStyle=p.color;ctx.beginPath();ctx.arc(p.u,p.v,r,0,Math.PI*2);ctx.fill();ctx.shadowBlur=0
 if(p.list){ctx.fillStyle='#ffffff';ctx.beginPath();ctx.arc(p.u,p.v,1.4,0,7);ctx.fill()}
 }
 ctx.font=labelFont
 const labels=[]
 // Give the active place first choice of space in the smaller header.
 const active=hover||focus
 const inset=compact?Math.min(335,w*.4):0
 const limit=compact?Math.max(3,Math.floor((w-inset)/120)):Infinity
 for(const g of new Set([active?.group,selected?.group,...groups])){
  if(labels.length>=limit)break
  if(!g)continue
  const anchor=compact&&active?.group===g?active:g
  const {u,v}=anchor
  if(compact&&(!visible(anchor)||u<inset))continue
  const text=g.name+' · '+g.cards.length
  const width=ctx.measureText(text).width
  let x=u>w*.62?u-width-13:u+13
  if(compact&&x<inset)x=u+13
  if(compact&&(x+width>w-5||v<24))continue
  if(labels.some(l=>Math.abs(l.y-v)<18&&x<l.end&&x+width>l.x))continue
  if(compact&&g!==active?.group&&all.some(p=>p.u>x-8&&p.u<x+width+8&&p.v>v-28&&p.v<v-2))continue
  labels.push({x:x-5,end:x+width+5,y:v})
  ctx.fillStyle='#f9f9f8df';ctx.fillRect(x-3,v-23,width+6,16)
  ctx.fillStyle=g.color;ctx.fillText(text,x,v-11)
 }
}
function resize(){
 if(!dialog.open||!canvas.clientWidth)return
 w=canvas.clientWidth;h=canvas.clientHeight
 const d=Math.min(2,devicePixelRatio)
 if(!dialog.matches(':modal')){
  bw=backdrop.clientWidth;bh=backdrop.clientHeight
  backdrop.width=bw*d;backdrop.height=bh*d;dots.setTransform(d,0,0,d,0,0)
 }
 canvas.width=w*d;canvas.height=h*d;ctx.setTransform(d,0,0,d,0,0)
 scale=dialog.matches(':modal')?Math.min((w-100)/(right-left),(h-220)/(bottom-top)):2.55*Math.min((w-32)/(right-left),(h-38)/(bottom-top))
 scaleX=dialog.matches(':modal')?scale:Math.max(scale,w*.46)
 draw()
}
function choose(p){
 selected=p?.list?p.list[0]:p
 $('.inspect').hidden=!selected
 if(selected){
 const {img,card}=selected
 $('.inspect img').hidden=!img.src; if(img) $('.inspect img').src=img.src
 $('.inspect span').textContent=card.dataset.date
 $('.inspect small').textContent=place(selected)
 }
 draw()
}
function hit(e){
 const r=canvas.getBoundingClientRect()
 const dist=p=>Math.hypot(p.u-e.clientX+r.left,p.v-e.clientY+r.top)
 return all.filter(p=>dist(p)<12).sort((a,b)=>dist(a)-dist(b))[0]
}
canvas.onpointerdown=e=>{drag={x:e.clientX,y:e.clientY,yaw,tilt};canvas.setPointerCapture(e.pointerId)}
canvas.onpointermove=e=>{
 if(drag){yaw=drag.yaw+(e.clientX-drag.x)*.006;tilt=drag.tilt-(e.clientY-drag.y)*.006;draw();return}
 const p=hit(e);if(p!==hover){hover=p;canvas.style.cursor=p?'pointer':'grab';draw()}
}
canvas.onpointerup=e=>{drag=null}
canvas.onclick=e=>{
 const p=hit(e)
 choose(p)
 if(p&&!dialog.matches(':modal'))$('#leave').click()
}
canvas.onpointercancel=()=>drag=null
function magnify(f){zoom=Math.max(.55,Math.min(3,zoom*f));draw()}
canvas.onwheel=e=>{e.preventDefault();magnify(Math.exp(-e.deltaY*.0015))}
canvas.onkeydown=e=>{
 if(!points.length)return
 if(e.key==='+'||e.key==='=')magnify(1.15)
 if(e.key==='-')magnify(.87)
 if(!dialog.matches(':modal')&&['ArrowRight','ArrowLeft'].includes(e.key)){flyFromPoint=points[cycle]||null;flyFromX=panX;flyFromY=panY;flyT=still.matches?1.7:0;cycle=(cycle+(e.key==='ArrowLeft'?-1:1)+points.length)%points.length;elapsed=0;hover=null;draw();return}
 if(e.key==='ArrowRight'||e.key==='ArrowLeft')choose(points[(points.indexOf(selected)+(e.key==='ArrowLeft'?-1:1)+points.length)%points.length])
}

$('#restore').onclick=()=>{yaw=tilt=0;zoom=1;hover=null;choose(null)}
function collapse(){
 if(dialog.matches(':modal')){dialog.close();dialog.open=true}
 $('#leave').textContent='Expand';yaw=tilt=phase=0;zoom=1;flyT=1.7;flyZoom=1;flyFromPoint=null;hover=null;autoplay()
 resize()
}
$('#leave').onclick=()=>{
 if(dialog.matches(':modal'))return collapse()
 dialog.close();dialog.showModal();autoplay();yaw=tilt=0;zoom=1;flyT=1.7;flyZoom=1;flyFromPoint=null;$('#leave').textContent='Close ×';resize();canvas.focus()
}
dialog.oncancel=e=>{e.preventDefault();collapse()}
let inView=false,frame=0,previous=0,phase=0,hold=0
const still=matchMedia('(prefers-reduced-motion: reduce)')
function orbit(t){
 frame=requestAnimationFrame(orbit)
 const dt=Math.min(60,t-previous)/1000
 previous=t
 if(drag||hover||t<hold)return
 elapsed+=dt
 if(points.length&&elapsed>=7){
  flyFromPoint=points[cycle]||null;flyFromX=panX;flyFromY=panY;flyT=still.matches?1.7:0
  cycle=(cycle+1)%points.length;elapsed=0
  if(previewPoint)showSpotlight()
 }
 const before=phase
 phase+=dt*.32
 yaw+=.38*(Math.sin(phase)-Math.sin(before))
 tilt+=.18*(Math.sin(phase*.8)-Math.sin(before*.8))
 draw(dt)
}
function autoplay(){
 resetSpotlight()
 cancelAnimationFrame(frame)
 if(inView&&!document.hidden&&!still.matches&&!dialog.matches(':modal'))frame=requestAnimationFrame(orbit)
}
for(const type of ['pointermove','pointerdown','wheel','keydown'])canvas.addEventListener(type,()=>{hold=performance.now()+1400},{passive:true})
canvas.addEventListener('pointerleave',()=>{hover=null;draw()})
new IntersectionObserver(([entry])=>{inView=entry.isIntersecting;autoplay()}).observe(canvas)
document.addEventListener('visibilitychange',autoplay)
still.addEventListener('change',autoplay)
new ResizeObserver(resize).observe(dialog)
resize()
$('.inspect [data-action="show"]').onclick=()=>{

 const card=selected.card
 collapse()
 card.scrollIntoView({block:'center'})
 card.focus({preventScroll:true})
}
$('.inspect [data-action="filter"]').onclick=()=>{
 if(!selected?.group?.name)return
 if(!placeReturn)placeReturn={query:search.value,scrollY}
 search.value=selected.group.name
 collapse()
 renderGallery()
 window.scrollTo(0,0)
}
window.addEventListener('resize',resize)
document.querySelector('nav a[href="#atlas"]').onclick=e=>{
 e.preventDefault();e.target.closest('nav').classList.remove('open');if(!dialog.matches(':modal'))$('#leave').click()
}
return update
}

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
