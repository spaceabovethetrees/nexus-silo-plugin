function getEffectiveTMDBSettings() {
  const src = tmdbDraft || state.tmdb_settings || {};
  const intervalRaw = Number(src.slide_interval_sec);
  const fadeRaw = Number(src.fade_duration_sec);
  const interval = Number.isFinite(intervalRaw) && intervalRaw > 0 ? Math.max(5, Math.min(30, Math.round(intervalRaw))) : 15;
  const fade = Number.isFinite(fadeRaw) && fadeRaw > 0 ? Math.max(1, Math.min(10, Math.round(fadeRaw))) : 5;
  const kb = ["zoom_out", "zoom_in", "off"].includes(src.ken_burns_mode) ? src.ken_burns_mode : "zoom_out";
  return { slide_interval_sec: interval, fade_duration_sec: fade, ken_burns_mode: kb };
}

function preloadImageURL(url, timeoutMs = 4500) {
  return new Promise(resolve => {
    if (!url) {
      resolve(false);
      return;
    }
    let settled = false;
    const img = new Image();
    const timer = setTimeout(() => {
      if (!settled) {
        settled = true;
        resolve(false);
      }
    }, timeoutMs);
    img.onload = () => {
      if (!settled) {
        settled = true;
        clearTimeout(timer);
        preloadedHeroUrls.add(url);
        resolve(true);
      }
    };
    img.onerror = () => {
      if (!settled) {
        settled = true;
        clearTimeout(timer);
        resolve(false);
      }
    };
    img.src = url;
  });
}

function stopHeroSlideTimer() {
  if (heroSlideTimer) {
    clearTimeout(heroSlideTimer);
    heroSlideTimer = null;
  }
}

function startLayerKenBurns(layerEl, mode, durationSec) {
  if (!layerEl) return;
  layerEl.classList.remove("kb-zoom-out", "kb-zoom-in", "kb-off");
  void layerEl.offsetWidth;
  layerEl.style.animationDuration = `${durationSec}s`;
  if (mode === "zoom_in") {
    layerEl.classList.add("kb-zoom-in");
  } else if (mode === "off") {
    layerEl.classList.add("kb-off");
  } else {
    layerEl.classList.add("kb-zoom-out");
  }
}

function scheduleNextHeroSlide() {
  stopHeroSlideTimer();
  const list = Array.isArray(state.hero_backdrops) ? state.hero_backdrops : [];
  if (!isHeroBackdropActive() || list.length <= 1) return;
  const cfg = getEffectiveTMDBSettings();
  const intervalSec = cfg.slide_interval_sec;
  const effectiveFadeSec = Math.min(cfg.fade_duration_sec, Math.max(1, intervalSec - 1));
  const waitMs = Math.max(1000, (intervalSec - effectiveFadeSec) * 1000);
  const nextIdx = (heroIndex + 1) % list.length;
  const nextUrl = list[nextIdx]?.backdrop_url || "";
  if (nextUrl && !preloadedHeroUrls.has(nextUrl)) {
    const preDelay = Math.max(200, waitMs - 2000);
    setTimeout(() => {
      if (isHeroBackdropActive()) preloadImageURL(nextUrl, 5000);
    }, preDelay);
  }
  heroSlideTimer = setTimeout(() => {
    if (!isHeroBackdropActive() || document.hidden) {
      scheduleNextHeroSlide();
      return;
    }
    const curList = Array.isArray(state.hero_backdrops) ? state.hero_backdrops : [];
    if (curList.length <= 1) return;
    heroIndex = (heroIndex + 1) % curList.length;
    sessionHeroLockedUrl = curList[heroIndex]?.backdrop_url || "";
    transitionToHeroBackdrop(sessionHeroLockedUrl, null);
    renderUiBackdropControls();
  }, waitMs);
}

async function transitionToHeroBackdrop(targetUrl, overrideFadeSec) {
  const backdropEl = document.getElementById("heroBackdrop");
  const layerA = document.getElementById("heroBackdropLayerA");
  const layerB = document.getElementById("heroBackdropLayerB");
  if (!backdropEl || !layerA || !layerB || !targetUrl) return;

  const seq = ++heroTransitionSeq;
  if (!preloadedHeroUrls.has(targetUrl)) {
    await preloadImageURL(targetUrl, 5000);
  }
  if (seq !== heroTransitionSeq || !isHeroBackdropActive()) return;

  const cfg = getEffectiveTMDBSettings();
  const intervalSec = cfg.slide_interval_sec;
  const fadeSec = overrideFadeSec != null
    ? overrideFadeSec
    : Math.min(cfg.fade_duration_sec, Math.max(1, intervalSec - 1));

  const safeUrl = encodeURI(targetUrl).replace(/"/g, "%22");
  const isFirst = !renderedHeroUrl;
  const incoming = isFirst ? layerA : (heroActiveSlot === "A" ? layerB : layerA);
  const outgoing = isFirst ? layerB : (heroActiveSlot === "A" ? layerA : layerB);

  incoming.style.transition = "none";
  incoming.style.opacity = "0";
  incoming.style.backgroundImage = `url("${safeUrl}")`;
  incoming.style.zIndex = "1";
  outgoing.style.zIndex = "0";

  // Start Ken Burns immediately from t=0 of the incoming backdrop's lifecycle.
  startLayerKenBurns(incoming, cfg.ken_burns_mode, intervalSec);
  backdropEl.classList.add("active");

  requestAnimationFrame(() => {
    if (seq !== heroTransitionSeq || !isHeroBackdropActive()) return;
    const dur = isFirst ? 0.8 : fadeSec;
    incoming.style.transition = `opacity ${dur}s ease-in-out`;
    incoming.style.opacity = "var(--hero-opacity)";
    if (!isFirst) {
      outgoing.style.transition = `opacity ${dur}s ease-in-out`;
      outgoing.style.opacity = "0";
    }
  });

  heroActiveSlot = isFirst ? "A" : (heroActiveSlot === "A" ? "B" : "A");
  renderedHeroUrl = targetUrl;
  renderUiBackdropControls();
  scheduleNextHeroSlide();
}

function applyLiveHeroMotionConfig() {
  if (!isHeroBackdropActive() || !renderedHeroUrl) return;
  const activeEl = document.getElementById(heroActiveSlot === "A" ? "heroBackdropLayerA" : "heroBackdropLayerB");
  const cfg = getEffectiveTMDBSettings();
  startLayerKenBurns(activeEl, cfg.ken_burns_mode, cfg.slide_interval_sec);
  scheduleNextHeroSlide();
}

function getActiveHeroBackdropItem() {
  const list = Array.isArray(state.hero_backdrops) ? state.hero_backdrops : [];
  if (list.length === 0) return null;
  if (sessionHeroLockedUrl) {
    const matched = list.find(x => x && x.backdrop_url === sessionHeroLockedUrl);
    if (matched) return matched;
  }
  if (heroIndex >= 0 && heroIndex < list.length) {
    return list[heroIndex];
  }
  return list[0] || null;
}

function renderUiBackdropControls() {
  const modes = [
    ["gradient", "uiBackdropModeGradient"],
    ["clean", "uiBackdropModeClean"],
    ["off", "uiBackdropModeOff"]
  ];
  for (const [mode, btnId] of modes) {
    const el = document.getElementById(btnId);
    if (!el) continue;
    const isAct = heroMode === mode;
    el.classList.toggle("active", isAct);
    el.setAttribute("aria-checked", String(isAct));
  }

  const list = Array.isArray(state.hero_backdrops) ? state.hero_backdrops : [];
  const activeItem = getActiveHeroBackdropItem();
  const targetUrl = sessionHeroLockedUrl || (activeItem ? activeItem.backdrop_url : "");
  const safeUrl = targetUrl ? encodeURI(targetUrl).replace(/"/g, "%22") : "";

  for (const thumbId of ["uiBackdropThumbArtGradient", "uiBackdropThumbArtClean"]) {
    const thumbEl = document.getElementById(thumbId);
    if (!thumbEl) continue;
    if (safeUrl) {
      thumbEl.style.backgroundImage = `url("${safeUrl}")`;
      thumbEl.classList.add("has-art");
    } else {
      thumbEl.style.backgroundImage = "";
      thumbEl.classList.remove("has-art");
    }
  }

  const refreshBtn = document.getElementById("btnUiRefreshBackdrop");
  if (refreshBtn) {
    refreshBtn.disabled = list.length <= 1;
    refreshBtn.title = list.length <= 1 ? t("tmdbKeyRequiredHint") : "";
  }

  const statusEl = document.getElementById("uiBackdropActiveStatus");
  if (statusEl) {
    if (activeItem && activeItem.title) {
      const label = activeItem.year ? `${activeItem.title} (${activeItem.year})` : activeItem.title;
      statusEl.textContent = t("uiBackdropActivePrefix", { title: label });
    } else {
      statusEl.textContent = t("uiBackdropActiveNone");
    }
  }
}

function renderHeroBackdrop(forceRestart = false) {
  const backdropEl = document.getElementById("heroBackdrop");
  const gradEl = document.getElementById("heroBackdropGradient");
  const layerA = document.getElementById("heroBackdropLayerA");
  const layerB = document.getElementById("heroBackdropLayerB");
  if (!backdropEl || !layerA || !layerB) return;

  const list = Array.isArray(state.hero_backdrops) ? state.hero_backdrops : [];
  const sig = list.map(x => x && x.backdrop_url).slice(0, 5).join("|");
  if (forceRestart || (heroPoolSignature && sig && heroPoolSignature !== sig)) {
    sessionHeroLockedUrl = "";
    heroIndex = -1;
  }
  heroPoolSignature = sig;

  if (!sessionHeroLockedUrl && list.length > 0) {
    if (heroIndex < 0 || heroIndex >= list.length) {
      heroIndex = Math.floor(Math.random() * list.length);
    }
    sessionHeroLockedUrl = list[heroIndex]?.backdrop_url || "";
  }
  const activeItem = list.find(x => x && x.backdrop_url === sessionHeroLockedUrl) || (heroIndex >= 0 && heroIndex < list.length ? list[heroIndex] : null);
  const targetUrl = sessionHeroLockedUrl || (activeItem ? activeItem.backdrop_url : "");
  const active = isHeroBackdropActive();

  if (active && targetUrl) {
    backdropEl.classList.remove("hidden");
    backdropEl.classList.add("active");
    if (forceRestart || renderedHeroUrl !== targetUrl) {
      transitionToHeroBackdrop(targetUrl, forceRestart ? 0.8 : null);
    } else if (!heroSlideTimer && list.length > 1) {
      scheduleNextHeroSlide();
    }
  } else {
    stopHeroSlideTimer();
    backdropEl.classList.remove("active");
    backdropEl.classList.toggle("hidden", !active);
    if (!targetUrl) {
      renderedHeroUrl = "";
      sessionHeroLockedUrl = "";
      heroPoolSignature = "";
      layerA.style.backgroundImage = "";
      layerB.style.backgroundImage = "";
      layerA.style.opacity = "0";
      layerB.style.opacity = "0";
    }
  }

  if (gradEl) {
    gradEl.classList.toggle("hidden", heroMode !== "gradient" || !targetUrl);
  }

  renderUiBackdropControls();
}

function setHeroBackdropMode(mode) {
  const prevMode = heroMode;
  const nextMode = normalizeHeroMode(mode);
  heroMode = nextMode;
  localStorage.setItem(HERO_STORAGE_KEY, heroMode);
  if (heroMode === "off") {
    stopHeroSlideTimer();
  } else if (prevMode === "off" && renderedHeroUrl) {
    const activeEl = document.getElementById(heroActiveSlot === "A" ? "heroBackdropLayerA" : "heroBackdropLayerB");
    if (activeEl) {
      activeEl.style.transition = "opacity 0.5s ease";
      activeEl.style.opacity = "var(--hero-opacity)";
    }
    scheduleNextHeroSlide();
  }
  renderHeroBackdrop();
}

function cycleHeroBackdrop() {
  const list = Array.isArray(state.hero_backdrops) ? state.hero_backdrops : [];
  if (list.length <= 1) return;
  heroIndex = (heroIndex + 1) % list.length;
  sessionHeroLockedUrl = list[heroIndex]?.backdrop_url || "";
  if (isHeroBackdropActive()) {
    transitionToHeroBackdrop(sessionHeroLockedUrl, 0.85);
  }
  renderUiBackdropControls();
}


// --- Front-Page Search, Discover & Like Popover ---

function normalizeDiscoverMediaScope(mt) {
  const s = String(mt || "").trim().toLowerCase();
  if (s === "movie" || s === "movies") return "movie";
  if (s === "show" || s === "shows" || s === "tv" || s === "series") return "show";
  return "all";
}

function isOfficialDiscoverItem(item) {
  if (!item) return false;
  return item.category === "official" || item.user_name === "official";
}

function formatOfficialDisplayName(name, mediaScope) {
  const raw = String(name || "").trim();
  const scope = normalizeDiscoverMediaScope(mediaScope);
  if (!raw || (scope !== "movie" && scope !== "show")) return raw;
  const cleaned = raw.replace(/\s+movies\s*(?:&|and)\s*shows\b/i, "").replace(/\s{2,}/g, " ").trim();
  const base = cleaned || raw;
  const tag = scope === "movie" ? "Movies" : "TV Shows";
  return `${base} (${tag})`;
}

function isLocalFilterDiscoverMode(mode) {
  return mode === "top" || mode === "curated" || mode === "official";
}

function getDiscoverQueryParam() {
  if (isLocalFilterDiscoverMode(discoverMode)) return "";
  const rawQ = (document.getElementById("discoverQueryInput")?.value || "").trim();
  return rawQ.length >= 2 ? rawQ : "";
}

function getDiscoverLoadKey() {
  const qParam = getDiscoverQueryParam();
  return `${discoverMode}:${discoverMedia}:${qParam}`;
}

function isOfficialAddedForMedia(item, mediaScope) {
  const slug = String((item && item.slug) || "").trim().toLowerCase();
  if (!slug) return false;
  const scope = normalizeDiscoverMediaScope(mediaScope);
  return (state.lists || []).some(l =>
    l.category === "official" &&
    String(l.slug || "").trim().toLowerCase() === slug &&
    normalizeDiscoverMediaScope(l.mediatype) === scope
  );
}

function renderDiscoverControls() {
  const tabsEl = document.getElementById("discoverModeTabs");
  const mediaEl = document.getElementById("discoverMediaTabs");
  const inputEl = document.getElementById("discoverQueryInput");
  const clearBtn = document.getElementById("btnDiscoverClear");
  if (!tabsEl || !inputEl) return;

  const modes = [
    ["search", t("discoverModeSearch")],
    ["user", t("discoverModeUser")],
    ["top", t("discoverModeTop")],
    ["curated", t("discoverModeCurated")],
    ["official", t("discoverModeOfficial")],
    ["franchises", t("discoverModeFranchises")]
  ];
  tabsEl.innerHTML = modes.map(([k, lbl]) =>
    `<div class="tab ${discoverMode === k ? "active" : ""}" onclick="setDiscoverMode('${k}', event)">${escapeHtml(lbl)}</div>`
  ).join("");

  if (mediaEl) {
    const mediaOpts = [
      ["all", t("discoverMediaAll")],
      ["movie", t("discoverMediaMovies")],
      ["show", t("discoverMediaShows")]
    ];
    mediaEl.innerHTML = mediaOpts.map(([k, lbl]) =>
      `<div class="tab ${discoverMedia === k ? "active" : ""}" onclick="setDiscoverMedia('${k}', event)">${escapeHtml(lbl)}</div>`
    ).join("");
  }

  inputEl.placeholder = discoverMode === "user" ? t("discoverUserPlaceholder") : t("discoverSearchPlaceholder");
  if (clearBtn) {
    clearBtn.style.display = inputEl.value.length > 0 ? "inline-flex" : "none";
  }
}

function openDiscoverPopover() {
  const pop = document.getElementById("discoverPopover");
  if (!pop) return;
  discoverPopoverOpen = true;
  pop.style.display = "flex";
}

function closeDiscoverPopover() {
  const pop = document.getElementById("discoverPopover");
  if (pop) pop.style.display = "none";
  discoverPopoverOpen = false;
  hideDescTooltip();
}

function clearDiscoverInput(ev) {
  if (ev && ev.stopPropagation) ev.stopPropagation();
  const inputEl = document.getElementById("discoverQueryInput");
  if (!inputEl) return;
  inputEl.value = "";
  const clearBtn = document.getElementById("btnDiscoverClear");
  if (clearBtn) clearBtn.style.display = "none";
  if (discoverDebounceTimer) {
    clearTimeout(discoverDebounceTimer);
    discoverDebounceTimer = null;
  }
  openDiscoverPopover();
  if (isLocalFilterDiscoverMode(discoverMode) && discoverLoadedKey === getDiscoverLoadKey()) {
    renderDiscoverResults();
  } else {
    runDiscoverSearch();
  }
  inputEl.focus();
}

function onDiscoverFocus(ev) {
  if (ev && ev.stopPropagation) ev.stopPropagation();
  if (discoverPopoverOpen) return;
  openDiscoverPopover();
  const expectedKey = getDiscoverLoadKey();
  if (discoverLoadedKey === expectedKey && discoverResultsData.length > 0) {
    renderDiscoverResults();
  } else {
    runDiscoverSearch();
  }
}

function onDiscoverKeydown(ev) {
  if (ev.key === "Escape") {
    closeDiscoverPopover();
    return;
  }
  if (ev.key === "Enter") {
    ev.preventDefault();
    if (discoverDebounceTimer) {
      clearTimeout(discoverDebounceTimer);
      discoverDebounceTimer = null;
    }
    openDiscoverPopover();
    if (isLocalFilterDiscoverMode(discoverMode) && discoverLoadedKey === getDiscoverLoadKey()) {
      renderDiscoverResults();
    } else {
      runDiscoverSearch();
    }
  }
}

function onDiscoverInput() {
  const inputEl = document.getElementById("discoverQueryInput");
  const clearBtn = document.getElementById("btnDiscoverClear");
  const rawVal = inputEl ? inputEl.value : "";
  if (clearBtn) {
    clearBtn.style.display = rawVal.length > 0 ? "inline-flex" : "none";
  }

  openDiscoverPopover();
  if (isLocalFilterDiscoverMode(discoverMode)) {
    if (discoverLoadedKey === getDiscoverLoadKey() && discoverResultsData.length > 0) {
      renderDiscoverResults();
    } else {
      runDiscoverSearch();
    }
    return;
  }

  if (discoverDebounceTimer) {
    clearTimeout(discoverDebounceTimer);
    discoverDebounceTimer = null;
  }
  const q = rawVal.trim();
  if (q.length === 0) {
    runDiscoverSearch();
    return;
  }
  if (q.length < 2) {
    return;
  }
  discoverDebounceTimer = setTimeout(() => {
    discoverDebounceTimer = null;
    runDiscoverSearch();
  }, 320);
}

function setDiscoverMedia(media, ev) {
  if (ev && ev.stopPropagation) ev.stopPropagation();
  discoverMedia = media;
  renderDiscoverControls();
  openDiscoverPopover();
  runDiscoverSearch();
}

function setDiscoverMode(mode, ev) {
  if (ev && ev.stopPropagation) ev.stopPropagation();
  const switched = discoverMode !== mode;
  discoverMode = mode;
  if (discoverDebounceTimer) {
    clearTimeout(discoverDebounceTimer);
    discoverDebounceTimer = null;
  }
  const inputEl = document.getElementById("discoverQueryInput");
  if (switched && inputEl) {
    inputEl.value = "";
  }
  renderDiscoverControls();
  const statusEl = document.getElementById("discoverStatus");
  if (statusEl) statusEl.textContent = "";

  openDiscoverPopover();
  runDiscoverSearch();
}

function getAllCachedDiscoverLists() {
  const arrays = new Set([discoverResultsData]);
  for (const cached of discoverTabCache.values()) {
    arrays.add(cached);
  }
  return arrays;
}

function syncDiscoverLikeAcrossCache(listId, liked, likesVal) {
  for (const listArr of getAllCachedDiscoverLists()) {
    const entry = Array.isArray(listArr) ? listArr.find(x => x.id === listId) : null;
    if (entry) {
      entry.already_liked = liked;
      if (typeof likesVal === "number") {
        entry.likes = likesVal;
      }
    }
  }
}

function syncDiscoverPostersAcrossCache(resultEntry, posters) {
  if (!resultEntry) return;
  const isOfficial = isOfficialDiscoverItem(resultEntry);
  const slug = String(resultEntry.slug || "").trim().toLowerCase();
  const scope = isOfficial ? normalizeDiscoverMediaScope(resultEntry.mediatype) : "";

  const patchArray = (listArr) => {
    if (!Array.isArray(listArr)) return;
    const match = isOfficial && slug
      ? listArr.find(x => isOfficialDiscoverItem(x) && String(x.slug || "").trim().toLowerCase() === slug)
      : listArr.find(x => x.id === Number(resultEntry.id));
    if (match) {
      match.preview_posters = posters;
    }
  };

  patchArray(discoverResultsData);
  for (const [cacheKey, listArr] of discoverTabCache.entries()) {
    if (isOfficial) {
      const parts = String(cacheKey).split(":");
      const cacheScope = parts[1] || "all";
      if (cacheScope !== scope) continue;
    }
    patchArray(listArr);
  }
}

async function runDiscoverSearch() {
  const statusEl = document.getElementById("discoverStatus");
  const resEl = document.getElementById("discoverResults");
  const countEl = document.getElementById("discoverCountLabel");
  const queryParam = getDiscoverQueryParam();
  const loadKey = getDiscoverLoadKey();

  const reqSeq = ++discoverReqSeq;
  openDiscoverPopover();

  if (discoverTabCache.has(loadKey)) {
    discoverResultsData = discoverTabCache.get(loadKey);
    discoverLoadedKey = loadKey;
    if (statusEl) statusEl.textContent = "";
    renderDiscoverResults();
    return;
  }

  discoverResultsData = [];
  discoverLoadedKey = "";
  if (countEl) countEl.textContent = "";
  if (statusEl) statusEl.textContent = t("discoverLoading");
  if (resEl) resEl.innerHTML = "";

  try {
    const url = `api/mdblist/discover?mode=${encodeURIComponent(discoverMode)}&q=${encodeURIComponent(queryParam)}&media=${encodeURIComponent(discoverMedia)}`;
    const res = await apiFetch(url);
    if (reqSeq !== discoverReqSeq) return;
    if (!res.ok) {
      const errTxt = await res.text();
      if (statusEl) statusEl.textContent = t("discoverErr", { msg: errTxt });
      return;
    }
    const data = await res.json();
    if (reqSeq !== discoverReqSeq) return;
    discoverResultsData = (data && Array.isArray(data.results)) ? data.results : [];
    discoverTabCache.set(loadKey, discoverResultsData);
    discoverLoadedKey = loadKey;
    renderDiscoverResults();
  } catch (e) {
    if (reqSeq !== discoverReqSeq) return;
    if (statusEl) statusEl.textContent = t("discoverErr", { msg: e.message || String(e) });
  }
}

function truncateDesc(str, maxLen = 95) {
  const s = String(str || "").replace(/\s+/g, " ").trim();
  if (!s) return "";
  return s.length > maxLen ? s.slice(0, maxLen).trimEnd() + "…" : s;
}

function showDescTooltip(el) {
  const tip = document.getElementById("descTooltip");
  if (!tip || !el) return;
  const full = el.getAttribute("data-full-desc") || "";
  if (!full.trim()) return;
  tip.textContent = full;
  tip.style.display = "block";
  tip.setAttribute("aria-hidden", "false");

  const rect = el.getBoundingClientRect();
  const tipRect = tip.getBoundingClientRect();
  const pad = 12;
  let top = rect.bottom + 6;
  if (top + tipRect.height > window.innerHeight - pad && rect.top - 6 - tipRect.height >= pad) {
    top = rect.top - 6 - tipRect.height;
  }
  top = Math.max(pad, Math.min(top, window.innerHeight - tipRect.height - pad));
  let left = rect.left;
  left = Math.max(pad, Math.min(left, window.innerWidth - tipRect.width - pad));

  tip.style.top = `${Math.round(top)}px`;
  tip.style.left = `${Math.round(left)}px`;
}

function hideDescTooltip() {
  const tip = document.getElementById("descTooltip");
  if (!tip) return;
  tip.style.display = "none";
  tip.setAttribute("aria-hidden", "true");
}

function renderDiscoverResults() {
  const resEl = document.getElementById("discoverResults");
  const statusEl = document.getElementById("discoverStatus");
  const countEl = document.getElementById("discoverCountLabel");
  if (!resEl) return;

  const prevScrollTop = resEl.scrollTop;

  const filterQ = isLocalFilterDiscoverMode(discoverMode)
    ? (document.getElementById("discoverQueryInput")?.value || "").trim().toLowerCase()
    : "";

  const visible = filterQ
    ? discoverResultsData.filter(item =>
        (item.name || "").toLowerCase().includes(filterQ) ||
        (item.user_name || "").toLowerCase().includes(filterQ) ||
        (item.description || "").toLowerCase().includes(filterQ)
      )
    : discoverResultsData;

  if (countEl) {
    countEl.textContent = t("discoverResultsCount", { count: visible.length.toLocaleString(currentLang) });
  }

  if (visible.length === 0) {
    if (statusEl) statusEl.textContent = "";
    resEl.innerHTML = `<div class="discover-empty-state">${escapeHtml(t("discoverEmpty"))}</div>`;
    resEl.scrollTop = 0;
    return;
  }

  if (statusEl) statusEl.textContent = "";
  const likedIds = new Set((state.lists || []).filter(l => l.category === "liked").map(l => l.id));

  resEl.innerHTML = visible.map(item => {
    const isOfficial = discoverMode === "official" || isOfficialDiscoverItem(item);
    const isLiked = isOfficial
      ? isOfficialAddedForMedia(item, discoverMedia)
      : (typeof item.already_liked === "boolean" ? item.already_liked : likedIds.has(item.id));
    const pendingKey = isOfficial ? `official:${item.slug}:${discoverMedia}` : item.id;
    const pending = discoverPendingIds.has(pendingKey) || discoverPendingIds.has(item.id);
    const url = buildMDBListURL(item);
    const typeLabel = isOfficial ? t("badgeOfficial") : (item.type || "list").toUpperCase();
    const itemCount = isOfficial
      ? (discoverMedia === "movie" && Number(item.movies || 0) > 0
        ? Number(item.movies)
        : (discoverMedia === "show" && Number(item.shows || 0) > 0 ? Number(item.shows) : Number(item.items || 0)))
      : Number(item.items || 0);
    const likesNum = Number(item.likes || 0);
    const likesLabel = likesNum > 0 ? t("likedByCount", { count: likesNum.toLocaleString(currentLang) }) : "";
    const likesHtml = likesNum > 0
      ? `<span class="badge likes" title="${escapeHtml(likesLabel)}" aria-label="${escapeHtml(likesLabel)}">👍 ${likesNum.toLocaleString(currentLang)}</span>`
      : "";
    const fullDesc = String(item.description || "").replace(/\s+/g, " ").trim();
    const shortDesc = fullDesc ? truncateDesc(fullDesc, 95) : t("noDescription");
    const displayName = isOfficial ? formatOfficialDisplayName(item.name, discoverMedia) : item.name;
    const hasPosters = Array.isArray(item.preview_posters) && item.preview_posters.length > 0;
    const officialTokenAttr = (isOfficial && !hasPosters && item.slug)
      ? ` data-poster-token="${escapeHtml(`official:${item.slug}:${discoverMedia === "all" ? "" : discoverMedia}`)}"`
      : "";
    const actionBtn = isOfficial
      ? `<button type="button" class="sm ${isLiked ? "primary" : ""}" ${pending ? "disabled" : ""} onclick="toggleDiscoverOfficialAdd(event, '${escapeHtml(item.slug || "")}', ${isLiked})">${escapeHtml(isLiked ? t("discoverLikedBtn") : t("discoverLikeBtn"))}</button>`
      : `<button type="button" class="sm ${isLiked ? "primary" : ""}" ${pending ? "disabled" : ""} onclick="toggleDiscoverLike(event, ${Number(item.id)}, ${isLiked})">${escapeHtml(isLiked ? t("discoverLikedBtn") : t("discoverLikeBtn"))}</button>`;

    return `
      <div class="discover-item" data-list-id="${Number(item.id)}"${officialTokenAttr}>
        <div class="discover-item-left">
          ${renderCoverflow(item.preview_posters, "compact")}
          <div class="discover-item-main">
            <div class="discover-item-title">
              <span class="list-name">${escapeHtml(displayName)}</span>
              ${item.user_name && !isOfficial ? `<span class="profile-handle">@${escapeHtml(item.user_name)}</span>` : ""}
              ${likesHtml}
              <span class="badge type">${escapeHtml(typeLabel)}</span>
              <span class="badge">${itemCount.toLocaleString(currentLang)} ${escapeHtml(t("items"))}</span>
              <a class="ext-link" href="${escapeHtml(url)}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("openOnMdblist"))}</a>
            </div>
            <div class="discover-desc"${fullDesc ? ` data-full-desc="${escapeHtml(fullDesc)}" title="${escapeHtml(fullDesc)}" onmouseenter="showDescTooltip(this)" onmouseleave="hideDescTooltip()"` : ""}>${escapeHtml(shortDesc)}</div>
          </div>
        </div>
        <div class="discover-item-actions">
          ${actionBtn}
        </div>
      </div>
    `;
  }).join("");

  resEl.scrollTop = prevScrollTop;
  scheduleLazyDiscoverPosters(90);
}

function findVisibleMissingPosterTokens(batchCap) {
  const resEl = document.getElementById("discoverResults");
  if (!resEl || !discoverPopoverOpen) return [];
  const viewRect = resEl.getBoundingClientRect();
  if (viewRect.height <= 0) return [];

  const byId = new Map(discoverResultsData.map(item => [Number(item.id), item]));
  const bySlug = new Map(
    discoverResultsData
      .filter(item => isOfficialDiscoverItem(item) && item.slug)
      .map(item => [String(item.slug).trim().toLowerCase(), item])
  );
  const tokens = [];
  const seen = new Set();
  const rows = resEl.querySelectorAll(".discover-item");
  for (const row of rows) {
    const rect = row.getBoundingClientRect();
    if (rect.bottom < viewRect.top - 150 || rect.top > viewRect.bottom + 350) {
      continue;
    }
    const posterToken = (row.getAttribute("data-poster-token") || "").trim();
    if (posterToken.toLowerCase().startsWith("official:")) {
      const slug = posterToken.slice("official:".length).split(":")[0].trim().toLowerCase();
      if (!slug || seen.has(posterToken) || discoverPosterRequestedIds.has(posterToken)) continue;
      const item = bySlug.get(slug);
      if (!item || (Array.isArray(item.preview_posters) && item.preview_posters.length > 0)) continue;
      seen.add(posterToken);
      tokens.push(posterToken);
    } else {
      const id = Number(row.getAttribute("data-list-id"));
      if (!id || seen.has(id) || discoverPosterRequestedIds.has(id)) continue;
      const item = byId.get(id);
      if (!item || (Array.isArray(item.preview_posters) && item.preview_posters.length > 0)) continue;
      seen.add(id);
      tokens.push(id);
    }
    if (tokens.length >= batchCap) break;
  }
  return tokens;
}

function scheduleLazyDiscoverPosters(delay = 120) {
  if (discoverScrollTimer) {
    clearTimeout(discoverScrollTimer);
  }
  discoverScrollTimer = setTimeout(() => {
    discoverScrollTimer = null;
    fetchMissingVisibleDiscoverPosters();
  }, delay);
}

async function fetchMissingVisibleDiscoverPosters() {
  if (!discoverPopoverOpen || discoverPosterFetchInFlight) return;
  const batchCap = 20;
  const batch = findVisibleMissingPosterTokens(batchCap);
  if (batch.length === 0) return;

  for (const tok of batch) {
    discoverPosterRequestedIds.add(tok);
  }
  discoverPosterFetchInFlight = true;
  try {
    const res = await apiFetch(`api/mdblist/discover?mode=posters&query=${encodeURIComponent(batch.join(","))}`);
    if (!res.ok) return;
    const data = await res.json();
    const entries = (data && Array.isArray(data.results)) ? data.results : [];
    const resEl = document.getElementById("discoverResults");
    for (const r of entries) {
      if (!Array.isArray(r.preview_posters) || r.preview_posters.length === 0) continue;
      syncDiscoverPostersAcrossCache(r, r.preview_posters);
      if (resEl) {
        let rowEl = null;
        if (isOfficialDiscoverItem(r) && r.slug) {
          const scope = normalizeDiscoverMediaScope(r.mediatype);
          const tok = `official:${r.slug}:${scope === "all" ? "" : scope}`;
          const escTok = (typeof CSS !== "undefined" && CSS.escape) ? CSS.escape(tok) : tok.replace(/"/g, '\\"');
          rowEl = resEl.querySelector(`.discover-item[data-poster-token="${escTok}"]`);
        } else if (Number(r.id)) {
          rowEl = resEl.querySelector(`.discover-item[data-list-id="${Number(r.id)}"]`);
        }
        const stackEl = rowEl ? rowEl.querySelector(".coverflow-stack") : null;
        if (stackEl) {
          stackEl.outerHTML = renderCoverflow(r.preview_posters, "compact");
        }
      }
    }
  } catch (_) {
  } finally {
    discoverPosterFetchInFlight = false;
    if (findVisibleMissingPosterTokens(1).length > 0) {
      scheduleLazyDiscoverPosters(120);
    }
  }
}

async function toggleDiscoverOfficialAdd(ev, slug, currentlyAdded) {
  if (ev) {
    ev.preventDefault();
    ev.stopPropagation();
  }
  const normSlug = String(slug || "").trim().toLowerCase();
  const item = discoverResultsData.find(x => String(x.slug || "").trim().toLowerCase() === normSlug);
  if (!item) return;

  const mediaScope = discoverMedia;
  const pendingKey = `official:${slug}:${mediaScope}`;
  discoverPendingIds.add(pendingKey);
  const prevAdded = item.already_liked;
  item.already_liked = !currentlyAdded;
  renderDiscoverResults();

  try {
    let res;
    if (currentlyAdded) {
      const existing = (state.lists || []).find(l =>
        l.category === "official" &&
        String(l.slug || "").trim().toLowerCase() === normSlug &&
        normalizeDiscoverMediaScope(l.mediatype) === mediaScope
      );
      if (!existing) {
        discoverPendingIds.delete(pendingKey);
        renderDiscoverResults();
        return;
      }
      res = await apiFetch("api/mdblist/unlike", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ list_id: existing.id })
      });
    } else {
      res = await apiFetch("api/mdblist/like", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          list_id: Number(item.id || 0),
          category: "official",
          slug: item.slug,
          name: item.name,
          description: item.description || "",
          mediatype: mediaScope === "all" ? "" : mediaScope,
          items: Number(item.items || 0),
          movies: Number(item.movies || 0),
          shows: Number(item.shows || 0)
        })
      });
    }
    if (!res.ok) {
      item.already_liked = prevAdded;
      setActionStatus(await res.text(), "err", false);
      return;
    }
    const data = await res.json();
    if (data.lists) state.lists = data.lists;
    if (data.rules) state.rules = data.rules;
    renderKPIs();
    renderTabs();
    renderStatusFilter();
    render();
    const toastName = formatOfficialDisplayName(item.name, mediaScope);
    setActionStatus(`✓ ${t(currentlyAdded ? "unlikedToast" : "likedToast", { name: toastName })}`, "ok", false);
  } catch (e) {
    item.already_liked = prevAdded;
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    discoverPendingIds.delete(pendingKey);
    renderDiscoverResults();
  }
}

async function toggleDiscoverLike(ev, listId, currentlyLiked) {
  if (ev) {
    ev.preventDefault();
    ev.stopPropagation();
  }
  const item = discoverResultsData.find(x => x.id === listId);
  const prevLiked = item ? item.already_liked : currentlyLiked;
  const prevLikes = item ? Number(item.likes || 0) : 0;

  discoverPendingIds.add(listId);
  const optimisticLikes = Math.max(0, prevLikes + (currentlyLiked ? -1 : 1));
  syncDiscoverLikeAcrossCache(listId, !currentlyLiked, item ? optimisticLikes : undefined);
  renderDiscoverResults();

  const endpoint = currentlyLiked ? "api/mdblist/unlike" : "api/mdblist/like";
  try {
    const res = await apiFetch(endpoint, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ list_id: listId })
    });
    if (!res.ok) {
      syncDiscoverLikeAcrossCache(listId, prevLiked, item ? prevLikes : undefined);
      setActionStatus(await res.text(), "err", false);
      return;
    }
    const data = await res.json();
    if (data.lists) state.lists = data.lists;
    if (data.rules) state.rules = data.rules;
    renderKPIs();
    renderTabs();
    renderStatusFilter();
    render();
    setActionStatus(`✓ ${t(currentlyLiked ? "unlikedToast" : "likedToast", { name: item ? item.name : "#" + listId })}`, "ok", false);
  } catch (e) {
    syncDiscoverLikeAcrossCache(listId, prevLiked, item ? prevLikes : undefined);
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    discoverPendingIds.delete(listId);
    renderDiscoverResults();
  }
}

async function unlikeListFromCard(ev, listId) {
  if (ev) ev.stopPropagation();
  const meta = (state.lists || []).find(x => x.id === listId && (x.category === "liked" || x.category === "official"));
  const name = meta ? meta.name : `#${listId}`;
  const res = await apiFetch("api/mdblist/unlike", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ list_id: listId })
  });
  if (!res.ok) {
    setActionStatus(await res.text(), "err", false);
    return;
  }
  const data = await res.json();
  if (data.lists) state.lists = data.lists;
  if (data.rules) state.rules = data.rules;
  const item = discoverResultsData.find(x => x.id === listId);
  const nextLikes = item ? Math.max(0, Number(item.likes || 0) - 1) : undefined;
  syncDiscoverLikeAcrossCache(listId, false, nextLikes);
  renderKPIs();
  renderTabs();
  renderStatusFilter();
  render();
  if (discoverPopoverOpen) {
    renderDiscoverResults();
  }
  setActionStatus(`✓ ${t("unlikedToast", { name })}`, "ok", false);
}

