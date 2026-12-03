const STORAGE_KEY = "nexus_lang";
const HERO_STORAGE_KEY = "nexus_hero_bg";
const WATCHLIST_LIST_ID = -1;
let availableLocales = [{ tag: "en", name: "English", dir: "ltr" }];
let baseStrings = {};
let activeStrings = {};
let currentLang = "en";
const cardPosterVersion = new Map();
const listSaveQueues = new Map();
let globalPosterEpoch = 1;
let state = { plugin_version: "1.5.0-beta.3", lists: [], rules: {}, libraries: [], rate_limit: {}, scheduler: { enabled: true, interval_minutes: 60, next_run_at: "", automate_takeover: false }, next_scheduled_sync_at: "", radarr: { enabled: false, url: "", allow_insecure_ssl: false, has_api_key: false, default_quality_profile_id: 0, default_root_folder: "", global_daily_movie_limit: 10 }, sonarr: { enabled: false, url: "", allow_insecure_ssl: false, has_api_key: false, default_quality_profile_id: 0, default_root_folder: "", global_daily_show_limit: 10 }, automate_active_count: 0, automate_max_lists: 15, next_automate_id: 1, automate_quota_used: {}, automate_global_movie_quota_used: 0, automate_global_movie_quota_limit: 10, automate_global_show_quota_used: 0, automate_global_show_quota_limit: 10, automate_orders: [], automate_has_active_orders: false, automate_list_runtime: {}, automate_config: { pause_enabled: false, pause_start_local: "15:00", pause_end_local: "00:00", settle_minutes: 25, min_free_disk_gb: 100 }, automate_pacer: { current_list_id: 0 }, automate_watched: { mode: "admin_only", selected_profile_id: "", grace_period_hours: 24, grace_period_minutes: 1440 }, date_time_settings: { timezone: "auto", first_day_of_week: "monday", time_format: "24h", short_date_format: "DD/MM/YYYY", long_date_format: "dddd, D MMMM, YYYY", show_relative_dates: true }, automate_history: [], automate_silo_profiles: [], automate_quiet_hours_active: false, automate_quiet_hours_until: "", last_watchdog_report: null, lab_clock_offset_sec: 0, lab_virtual_now: "", is_prerelease: true, debug_and_simulate: false, automate_dry_run: false, disable_global_quota: false, sonarr_paused: true, last_automate_run: null, recent_automate_runs: [], job: {}, auto_sync_on_event: true, debug_logging: false, dry_run_mode: false, cache_epoch: 0, has_tmdb_key: false, credentials: [], credentials_checked_at: "", tmdb_settings: { slide_interval_sec: 15, fade_duration_sec: 5, ken_burns_mode: "zoom_out" }, poster_settings: null, builtin_poster_templates: [], poster_fonts: [], poster_emojis: [], silo_public_url: "", profile: null, stats: null, achievements: null, hero_backdrops: [], watchlist_id: WATCHLIST_LIST_ID };
let frontAutomatePollTimer = null;
let frontAutomateCountdownTimer = null;
let actionStatusHideTimer = null;

function isDebugSimulateEnabled() {
  return Boolean(state && state.debug_and_simulate);
}
let activeAutomateSubTab = "lists";
let activeAutomateHistoryFilter = "all";
let highlightedAutomateListId = null;
let automateRunInFlight = false;
let automateLivePollTimer = null;
let automateCountdownTimer = null;
let automateAutoProbeInFlight = false;
let betaDeleteCtx = { listId: null, movies: [], step: 1, deleting: false };
const arrLiveProbes = { radarr: null, sonarr: null };
const arrClearKeyFlags = { radarr: false, sonarr: false };
let stateLoadedOnce = false;
let credentialsValidating = false;
function normalizeHeroMode(raw) {
  if (raw === "clean") return "clean";
  if (raw === "off") return "off";
  return "gradient";
}
let heroMode = normalizeHeroMode(localStorage.getItem(HERO_STORAGE_KEY));
function isHeroBackdropActive() {
  return heroMode !== "off";
}
let heroIndex = -1;
let sessionHeroLockedUrl = "";
let renderedHeroUrl = "";
let heroRetryScheduled = false;
let heroActiveSlot = "A";
let heroSlideTimer = null;
let heroTransitionSeq = 0;
let heroPoolSignature = "";
const preloadedHeroUrls = new Set();
let activeTab = "all";
let initialActiveOrder = new Set();
let syncingListIds = new Set();
let logEntries = [];
let activeLogRunId = "";
let pendingSaves = new Map();
let pendingDeleteListId = null;
let discoverMode = "search";
let discoverMedia = "all";
let discoverResultsData = [];
let discoverLoadedKey = "";
let discoverTabCache = new Map();
let discoverPosterRequestedIds = new Set();
let discoverScrollTimer = null;
let discoverPosterFetchInFlight = false;
let discoverPendingIds = new Set();
let discoverDebounceTimer = null;
let discoverReqSeq = 0;
let discoverPopoverOpen = false;
let posterBackfillPollTimer = null;
let lastCacheEpoch = null;

function spinnerHTML() {
  const offset = -((performance.now() % 750) / 1000).toFixed(3);
  return `<span class="spinner" style="animation-delay:${offset}s"></span>`;
}

function escapeHtml(s) {
  return String(s ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

let lastSessionCheckAt = Date.now();
let lastTabHiddenAt = 0;
let sessionRedirecting = false;
let sessionLifecycleInitialized = false;

function isPluginProxyContext() {
  return window.location.pathname.includes("/plugin-content/");
}

function getPluginSessionManager() {
  if (window.__nexusSession) return window.__nexusSession;
  const fallback = {
    accessToken: null,
    expiresAt: Date.now() + 300 * 1000,
    refreshPromise: null,
    preflightPromise: null,
    markFresh(expiresSec) {
      fallback.expiresAt = Date.now() + Math.max(60, Number(expiresSec || 300)) * 1000;
    },
    readSiloStorage(key) {
      try {
        if ((key === "profile_id" || key === "profile_token") && sessionStorage.getItem("silo-profile-scope") === "tab") {
          const epoch = localStorage.getItem("silo-profile-epoch") || "";
          if ((sessionStorage.getItem("silo-tab-profile:epoch") || "") === epoch) {
            const val = sessionStorage.getItem("silo-tab-profile:" + key);
            if (val !== null) return val;
          }
        }
        return localStorage.getItem(key);
      } catch (_) {
        return null;
      }
    },
    buildAuthHeaders(accessToken) {
      const headers = {
        Accept: "application/json",
        Authorization: `Bearer ${accessToken}`,
        "X-Silo-Client-Family": "web"
      };
      const profileId = fallback.readSiloStorage("profile_id");
      if (profileId) headers["X-Profile-Id"] = profileId;
      const profileToken = fallback.readSiloStorage("profile_token");
      if (profileToken) headers["X-Profile-Token"] = profileToken;
      const deviceId = fallback.readSiloStorage("silo-device-id");
      if (deviceId) headers["X-Silo-Device-Id"] = deviceId;
      return headers;
    },
    async callPluginLaunch(accessToken) {
      if (!accessToken) return false;
      try {
        const res = await fetch("/api/v2/auth/plugin-launch", {
          method: "POST",
          credentials: "same-origin",
          cache: "no-store",
          headers: fallback.buildAuthHeaders(accessToken)
        });
        if (!res.ok) return false;
        const data = await res.json().catch(() => null);
        fallback.markFresh(data?.expires_in);
        return true;
      } catch (_) {
        return false;
      }
    },
    refreshSession() {
      if (!isPluginProxyContext()) return Promise.resolve(false);
      if (fallback.refreshPromise) return fallback.refreshPromise;
      fallback.refreshPromise = (async () => {
        if (fallback.accessToken) {
          const reused = await fallback.callPluginLaunch(fallback.accessToken);
          if (reused) return true;
          fallback.accessToken = null;
        }
        const refreshToken = fallback.readSiloStorage("refresh_token");
        if (!refreshToken) return false;
        try {
          const headers = {
            Accept: "application/json",
            "Content-Type": "application/json",
            "X-Silo-Client-Family": "web"
          };
          const deviceId = fallback.readSiloStorage("silo-device-id");
          if (deviceId) headers["X-Silo-Device-Id"] = deviceId;
          const refRes = await fetch("/api/v2/auth/refresh", {
            method: "POST",
            credentials: "same-origin",
            cache: "no-store",
            headers,
            body: JSON.stringify({ refresh_token: refreshToken })
          });
          if (!refRes.ok) return false;
          const refData = await refRes.json().catch(() => null);
          if (!refData || !refData.access_token) return false;
          fallback.accessToken = refData.access_token;
          if (refData.refresh_token) {
            try { localStorage.setItem("refresh_token", refData.refresh_token); } catch (_) {}
          }
          return await fallback.callPluginLaunch(fallback.accessToken);
        } catch (_) {
          return false;
        }
      })().finally(() => {
        fallback.refreshPromise = null;
      });
      return fallback.refreshPromise;
    },
    preflight() {
      return Promise.resolve(true);
    }
  };
  window.__nexusSession = fallback;
  return fallback;
}

async function refreshPluginSession() {
  if (!isPluginProxyContext()) return false;
  return await getPluginSessionManager().refreshSession();
}

function redirectToSiloPluginList() {
  if (sessionRedirecting) return;
  sessionRedirecting = true;
  setActionStatus(t("sessionExpired"), "err", true);
  const base = getSiloOrigin();
  setTimeout(() => {
    window.location.href = base ? `${base}/admin/plugins` : "/admin/plugins";
  }, 900);
}

async function validateAndRefreshPluginSession(fromTabReturn = false) {
  if (!isPluginProxyContext() || sessionRedirecting) return;
  const now = Date.now();
  if (!fromTabReturn && now - lastSessionCheckAt < 15000) return;
  if (fromTabReturn && now - lastSessionCheckAt < 2500) return;
  lastSessionCheckAt = now;

  const mgr = getPluginSessionManager();
  if (now >= mgr.expiresAt - 90000) {
    await refreshPluginSession();
  }
  try {
    const res = await apiFetch("api/ping");
    if (fromTabReturn && res && res.ok && stateLoadedOnce) {
      const awayMs = lastTabHiddenAt > 0 ? (now - lastTabHiddenAt) : 0;
      if (awayMs >= 20000) {
        loadState(false, { skipJobPollKick: true }).catch(() => {});
      }
    }
  } catch (_) {}
}

function initSafariSessionKeepAlive() {
  if (sessionLifecycleInitialized) return;
  sessionLifecycleInitialized = true;
  setInterval(() => {
    if (document.visibilityState === "visible") {
      validateAndRefreshPluginSession(false);
    }
  }, 25000);
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "hidden") {
      lastTabHiddenAt = Date.now();
    } else if (document.visibilityState === "visible") {
      validateAndRefreshPluginSession(true);
    }
  });
  window.addEventListener("focus", () => {
    if (document.visibilityState === "visible") {
      validateAndRefreshPluginSession(true);
    }
  });
  window.addEventListener("pageshow", ev => {
    if (ev.persisted) {
      validateAndRefreshPluginSession(true);
    }
  });
}

async function apiFetch(relPath, opts) {
  const p = window.location.pathname;
  const prefix = p.includes("/plugin-content/") ? (p.endsWith("/") ? p : p + "/") : "";
  const fetchOpts = Object.assign({ cache: "no-store", credentials: "same-origin" }, opts || {});
  let res = await fetch(prefix + relPath, fetchOpts);
  if (res.status === 401) {
    const recovered = await refreshPluginSession();
    if (recovered) {
      res = await fetch(prefix + relPath, fetchOpts);
    }
    if (res.status === 401) {
      redirectToSiloPluginList();
    }
  }
  return res;
}

function t(key, vars) {
  let s = activeStrings[key] || baseStrings[key] || key;
  if (vars) {
    for (const [k, v] of Object.entries(vars)) {
      s = s.replace(`{${k}}`, v);
    }
  }
  return s;
}

let dateTimeDraft = null;
let dateTimeDirty = false;

function normalizeDateTimeSettingsClient(raw) {
  const src = raw || {};
  const tz = String(src.timezone || "auto").trim() || "auto";
  const firstDay = String(src.first_day_of_week || "monday").toLowerCase() === "sunday" ? "sunday" : "monday";
  const timeFmt = String(src.time_format || "24h").toLowerCase() === "12h" ? "12h" : "24h";
  const shortAllowed = ["DD/MM/YYYY", "DD.MM.YYYY", "YYYY-MM-DD", "MM/DD/YYYY", "DD MMM YYYY", "MMM D YYYY"];
  const shortFmt = shortAllowed.includes(src.short_date_format) ? src.short_date_format : "DD/MM/YYYY";
  const longAllowed = ["dddd, D MMMM, YYYY", "dddd, MMMM D, YYYY"];
  const longFmt = longAllowed.includes(src.long_date_format) ? src.long_date_format : "dddd, D MMMM, YYYY";
  return {
    timezone: tz,
    first_day_of_week: firstDay,
    time_format: timeFmt,
    short_date_format: shortFmt,
    long_date_format: longFmt,
    show_relative_dates: src.show_relative_dates !== false
  };
}

function getEffectiveDateTimeSettings() {
  if (dateTimeDraft) return normalizeDateTimeSettingsClient(dateTimeDraft);
  return normalizeDateTimeSettingsClient(state?.date_time_settings);
}

function resolveEffectiveTimeZone(dt) {
  const tz = String(dt?.timezone || "auto").trim();
  if (!tz || tz.toLowerCase() === "auto") return undefined;
  try {
    new Intl.DateTimeFormat(currentLang || "en", { timeZone: tz }).format(new Date());
    return tz;
  } catch (_) {
    return undefined;
  }
}

function getCalendarPartsInZone(d, timeZone, locale) {
  const opts = {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23"
  };
  if (timeZone) opts.timeZone = timeZone;
  const parts = new Intl.DateTimeFormat("en-GB", opts).formatToParts(d);
  const map = {};
  for (const p of parts) map[p.type] = p.value;

  const loc = locale || currentLang || "en";
  const monthShort = new Intl.DateTimeFormat(loc, { month: "short", ...(timeZone ? { timeZone } : {}) }).format(d);
  const monthLong = new Intl.DateTimeFormat(loc, { month: "long", ...(timeZone ? { timeZone } : {}) }).format(d);
  const weekdayLong = new Intl.DateTimeFormat(loc, { weekday: "long", ...(timeZone ? { timeZone } : {}) }).format(d);

  return {
    yyyy: map.year,
    mm: map.month,
    dd: map.day,
    dNum: String(Number(map.day)),
    yearNum: Number(map.year),
    monthNum: Number(map.month),
    dayNum: Number(map.day),
    hourNum: Number(map.hour),
    minNum: Number(map.minute),
    monthShort,
    monthLong,
    weekdayLong
  };
}

function formatNexusTimeOnly(d, dt, timeZone) {
  const is12h = dt.time_format === "12h";
  const opts = {
    hour: is12h ? "numeric" : "2-digit",
    minute: "2-digit",
    hour12: is12h
  };
  if (!is12h) opts.hourCycle = "h23";
  if (timeZone) opts.timeZone = timeZone;
  return new Intl.DateTimeFormat(currentLang || "en", opts).format(d);
}

function formatNexusTimeHHMM(hhmm, overrideSettings = null) {
  const m = /^(\d{2}):(\d{2})$/.exec(String(hhmm || "").trim());
  if (!m) return hhmm || "";
  const dt = overrideSettings ? normalizeDateTimeSettingsClient(overrideSettings) : getEffectiveDateTimeSettings();
  const hh = Number(m[1]);
  const mm = Number(m[2]);
  const sample = new Date(Date.UTC(2026, 2, 25, hh, mm, 0));
  return formatNexusTimeOnly(sample, dt, "UTC");
}

function formatNexusDateTime(isoStr, options = {}) {
  if (!isoStr) return options.mode === "time" ? "" : "—";
  const d = new Date(isoStr);
  if (isNaN(d.getTime())) return options.mode === "time" ? "" : "—";

  const dt = options.settings ? normalizeDateTimeSettingsClient(options.settings) : getEffectiveDateTimeSettings();
  const tz = resolveEffectiveTimeZone(dt);
  const mode = options.mode || "datetime";

  if (mode === "time") {
    return formatNexusTimeOnly(d, dt, tz);
  }

  const p = getCalendarPartsInZone(d, tz, currentLang);
  const timeStr = formatNexusTimeOnly(d, dt, tz);

  let dateStr = "";
  const useRelative = options.showRelative !== undefined ? options.showRelative : dt.show_relative_dates;
  if (useRelative && mode !== "longdate") {
    const nowP = getCalendarPartsInZone(new Date(), tz, currentLang);
    const dUtc = Date.UTC(p.yearNum, p.monthNum - 1, p.dayNum);
    const nowUtc = Date.UTC(nowP.yearNum, nowP.monthNum - 1, nowP.dayNum);
    const dayDiff = Math.round((dUtc - nowUtc) / 86400000);
    if (dayDiff === 0) dateStr = t("dtRelativeToday");
    else if (dayDiff === -1) dateStr = t("dtRelativeYesterday");
    else if (dayDiff === 1) dateStr = t("dtRelativeTomorrow");
  }

  if (!dateStr) {
    if (mode === "longdate") {
      dateStr = dt.long_date_format === "dddd, MMMM D, YYYY"
        ? `${p.weekdayLong}, ${p.monthLong} ${p.dNum}, ${p.yyyy}`
        : `${p.weekdayLong}, ${p.dNum} ${p.monthLong}, ${p.yyyy}`;
    } else {
      switch (dt.short_date_format) {
        case "DD.MM.YYYY": dateStr = `${p.dd}.${p.mm}.${p.yyyy}`; break;
        case "YYYY-MM-DD": dateStr = `${p.yyyy}-${p.mm}-${p.dd}`; break;
        case "MM/DD/YYYY": dateStr = `${p.mm}/${p.dd}/${p.yyyy}`; break;
        case "DD MMM YYYY": dateStr = `${p.dd} ${p.monthShort} ${p.yyyy}`; break;
        case "MMM D YYYY": dateStr = `${p.monthShort} ${p.dNum} ${p.yyyy}`; break;
        default: dateStr = `${p.dd}/${p.mm}/${p.yyyy}`; break;
      }
    }
  }

  if (mode === "date" || mode === "longdate") return dateStr;
  return `${dateStr} ${timeStr}`;
}

function formatClock(isoStr) {
  return formatNexusDateTime(isoStr, { mode: "time" });
}

function formatDateTime(isoStr) {
  return formatNexusDateTime(isoStr, { mode: "datetime" });
}

function resolveSupportedTag(candidate) {
  if (!candidate) return null;
  const norm = candidate.replace(/_/g, "-").trim();
  const lower = norm.toLowerCase();
  const exact = availableLocales.find(l => l.tag.toLowerCase() === lower);
  if (exact) return exact.tag;
  if (lower.startsWith("zh-tw") || lower.startsWith("zh-hk") || lower.startsWith("zh-mo") || lower.includes("hant")) return "zh-Hant";
  if (lower.startsWith("zh")) return "zh-Hans";
  if (lower.startsWith("pt-br")) return "pt-BR";
  if (lower.startsWith("pt")) return "pt-PT";
  const baseLang = lower.split("-")[0] === "no" ? "nb" : lower.split("-")[0];
  const byBase = availableLocales.find(l => l.tag.toLowerCase().split("-")[0] === baseLang);
  return byBase ? byBase.tag : null;
}

async function loadLocaleBundle(tag) {
  const resolved = resolveSupportedTag(tag) || "en";
  currentLang = resolved;
  if (resolved === "en") {
    activeStrings = { ...baseStrings };
  } else {
    try {
      const res = await apiFetch(`locales/${resolved}.json`);
      activeStrings = res.ok ? { ...baseStrings, ...(await res.json()) } : { ...baseStrings };
    } catch (_) {
      activeStrings = { ...baseStrings };
    }
  }
  const meta = availableLocales.find(l => l.tag === currentLang) || { dir: "ltr" };
  document.documentElement.lang = currentLang;
  document.documentElement.dir = meta.dir || "ltr";
  const sel = document.getElementById("langSelect");
  if (sel) sel.value = currentLang;
}

async function onSelectLang(tag) {
  localStorage.setItem(STORAGE_KEY, tag);
  await loadLocaleBundle(tag);
  applyStaticTranslations();
  renderKPIs();
  renderTabs();
  renderStatusFilter();
  render();
  if (document.getElementById("masterSettingsModal")?.classList.contains("open")) {
    if (activeMasterTab === "datetime") renderDateTimePreview();
    if (activeMasterTab === "automate") renderAutomatePanel();
    if (activeMasterTab === "scheduler") renderSchedulerPanel();
    if (activeMasterTab === "status") renderStatusPanel();
  }
}

function applyStaticTranslations() {
  document.getElementById("backLink").textContent = t("back");
  const prevOpen = isIssueLogPreviewOpen();
  const btnPrev = document.getElementById("btnToggleLogPreview");
  if (btnPrev) btnPrev.textContent = t(prevOpen ? "btnHideLogPreview" : "btnShowLogPreview");

  setTextById("lblAutoEvent", t("generalAutoSyncTitle"));
  renderDryRunPill();
  document.getElementById("btnMasterSettings").textContent = t("settingsBtn");
  setTextById("btnRefresh", t("refresh"));
  setTextById("btnSyncAll", t("generalSyncNowBtn"));
  document.getElementById("setupNotice").innerHTML = t("setupNotice");
  applyPosterStudioTranslations();
  applyMasterSettingsTranslations();

  document.getElementById("lblKpiActive").textContent = t("kpiActive");
  document.getElementById("lblKpiMatched").textContent = t("kpiMatched");
  document.getElementById("lblKpiLastSync").textContent = t("kpiLastSync");
  document.getElementById("lblPlan").textContent = t("plan");
  document.getElementById("searchInput").placeholder = t("searchPlaceholder");

  document.getElementById("btnConfirmCancel").textContent = t("cancelBtn");
  document.getElementById("btnConfirmOk").textContent = t("confirmDeleteBtn");

  document.getElementById("lblLogTitle").textContent = t("logTitle");
  document.getElementById("lblLogSubtitle").textContent = t("logSubtitle");
  setTextById("lblLogDebugToggle", t("logDebugToggleLabel"));
  document.getElementById("btnLogRefresh").textContent = t("logRefresh");
  document.getElementById("btnLogExportLog").textContent = t("logExportLog");
  document.getElementById("btnLogExportJson").textContent = t("logExportJson");
  document.getElementById("btnLogClear").textContent = t("logClear");
  document.getElementById("logSearchInput").placeholder = t("logSearch");
  renderLogsHeaderDebugSwitch();
  updateLogRunFilterChip();

  document.getElementById("discoverTitle").textContent = t("discoverTitle");
  document.getElementById("discoverSubtitle").textContent = t("discoverSubtitle");
  document.getElementById("btnDiscoverPopClose").title = t("discoverClose");
  renderDiscoverControls();
  renderSupporterGate();
  renderPersonalOverview();
  renderFrontStatusSection();
  renderHeroBackdrop();
  renderFooter();

  renderStatusFilter();

  const sel = document.getElementById("privacyFilter");
  const prev = sel.value || "all";
  sel.innerHTML = `
    <option value="all">${escapeHtml(t("filterAll"))}</option>
    <option value="private">${escapeHtml(t("filterPrivate"))}</option>
    <option value="public">${escapeHtml(t("filterPublic"))}</option>
  `;
  sel.value = prev;

  const lsel = document.getElementById("logLevelFilter");
  const lprev = lsel.value || "ALL";
  lsel.innerHTML = `
    <option value="ALL">${escapeHtml(t("logFilterAll"))}</option>
    <option value="DEBUG">${escapeHtml(t("logFilterDebug"))}</option>
    <option value="INFO">${escapeHtml(t("logFilterInfo"))}</option>
    <option value="WARN">${escapeHtml(t("logFilterWarn"))}</option>
    <option value="ERROR">${escapeHtml(t("logFilterError"))}</option>
  `;
  lsel.value = lprev;
  populateLogModuleFilter();
}

function renderStatusFilter() {
  const lists = state.lists || [];
  const rules = state.rules || {};
  const activeCount = lists.filter(l => rules[l.id] && rules[l.id].enabled).length;
  const inactiveCount = Math.max(0, lists.length - activeCount);
  const sel = document.getElementById("statusFilter");
  const prev = sel.value || "all";
  sel.innerHTML = `
    <option value="all">${escapeHtml(t("statusFilterAll", { count: lists.length }))}</option>
    <option value="active">${escapeHtml(t("statusFilterActive", { count: activeCount }))}</option>
    <option value="inactive">${escapeHtml(t("statusFilterInactive", { count: inactiveCount }))}</option>
  `;
  sel.value = prev;
}

function getSiloOrigin() {
  let base = (state.silo_public_url || "").replace(/\/+$/, "");
  if (!base && document.referrer) {
    try { base = new URL(document.referrer).origin; } catch (_) {}
  }
  if (!base && window.location.pathname.includes("/plugin-content/")) {
    base = window.location.origin;
  }
  return base;
}

function updateBackLink() {
  const base = getSiloOrigin();
  document.getElementById("backLink").href = base ? `${base}/admin/plugins` : "/admin/plugins";
}

function renderAutoEventSwitch() {
  const on = state.auto_sync_on_event !== false;
  const sw = document.getElementById("swAutoEvent");
  if (sw) {
    sw.classList.toggle("on", on);
    sw.setAttribute("aria-checked", String(on));
  }
  const badge = document.getElementById("generalAutoEventBadge");
  if (badge) {
    badge.textContent = on ? t("generalAutoSyncOn") : t("generalAutoSyncOff");
    badge.classList.toggle("ok", on);
  }
}

function renderDryRunPill() {
  const pill = document.getElementById("dryRunTopbarPill");
  if (!pill) return;
  const active = Boolean(isDebugSimulateEnabled() && state && state.dry_run_mode);
  pill.textContent = t("dryRunTopbarPill");
  pill.title = t("dryRunTopbarTitle");
  pill.classList.toggle("hidden", !active);
}

function isLogsPanelOpen() {
  return Boolean(document.getElementById("masterSettingsModal")?.classList.contains("open") && activeMasterTab === "logs");
}

function renderLogsHeaderDebugSwitch() {
  const sw = document.getElementById("swLogDebugLogging");
  if (!sw) return;
  const on = Boolean(state && state.debug_logging);
  sw.classList.toggle("on", on);
  sw.setAttribute("aria-checked", String(on));
}

function renderGeneralPanel() {
  const debugSimOn = isDebugSimulateEnabled();
  const debugOn = Boolean(state && state.debug_logging);
  const dryRunOn = Boolean(state && state.dry_run_mode);

  const swSim = document.getElementById("swGeneralDebugSimulate");
  if (swSim) {
    swSim.classList.toggle("on", debugSimOn);
    swSim.setAttribute("aria-checked", String(debugSimOn));
  }
  const simBadge = document.getElementById("generalDebugSimulateBadge");
  if (simBadge) {
    simBadge.textContent = debugSimOn ? t("generalDebugSimulateOn") : t("generalDebugSimulateOff");
    simBadge.classList.toggle("warn", debugSimOn);
  }

  renderAutoEventSwitch();

  const swDbg = document.getElementById("swGeneralDebugLogging");
  if (swDbg) {
    swDbg.classList.toggle("on", debugOn);
    swDbg.setAttribute("aria-checked", String(debugOn));
  }
  const dbgBadge = document.getElementById("generalDebugBadge");
  if (dbgBadge) {
    dbgBadge.textContent = debugOn ? t("generalDebugOn") : t("generalDebugOff");
    dbgBadge.classList.toggle("ok", debugOn);
  }

  const dryCard = document.getElementById("generalDryRunCard");
  if (dryCard) {
    dryCard.classList.toggle("hidden", !debugSimOn);
  }
  const swDry = document.getElementById("swGeneralDryRunMode");
  if (swDry) {
    swDry.classList.toggle("on", dryRunOn);
    swDry.setAttribute("aria-checked", String(dryRunOn));
  }
  const dryBadge = document.getElementById("generalDryRunBadge");
  if (dryBadge) {
    dryBadge.textContent = dryRunOn ? t("generalDryRunOn") : t("generalDryRunOff");
    dryBadge.classList.toggle("warn", dryRunOn);
  }
}

function openMasterSettingsGeneral() {
  openMasterSettingsModal("general");
}

async function toggleDebugAndSimulate() {
  const prev = isDebugSimulateEnabled();
  const next = !prev;
  state.debug_and_simulate = next;
  renderGeneralPanel();
  renderDryRunPill();
  updateAutomateLabTabVisibility();
  try {
    const res = await apiFetch("api/settings/general", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ debug_and_simulate: next })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    await loadState(false, { skipJobPollKick: true, refreshArrConfig: true });
    renderGeneralPanel();
    renderDryRunPill();
    renderAutomatePanel();
    renderFrontStatusSection();
    if (isLogsPanelOpen()) {
      await loadLogs();
    }
  } catch (e) {
    state.debug_and_simulate = prev;
    renderGeneralPanel();
    renderDryRunPill();
    updateAutomateLabTabVisibility();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function toggleDebugLogging() {
  const prev = Boolean(state && state.debug_logging);
  const next = !prev;
  state.debug_logging = next;
  renderGeneralPanel();
  renderLogsHeaderDebugSwitch();
  try {
    const res = await apiFetch("api/settings/general", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ debug_logging: next })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    if (isLogsPanelOpen()) {
      await loadLogs();
    }
  } catch (e) {
    state.debug_logging = prev;
    renderGeneralPanel();
    renderLogsHeaderDebugSwitch();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function toggleDryRunMode() {
  if (!isDebugSimulateEnabled()) return;
  const prev = Boolean(state && state.dry_run_mode);
  const next = !prev;
  state.dry_run_mode = next;
  renderGeneralPanel();
  renderDryRunPill();
  try {
    const res = await apiFetch("api/settings/general", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ dry_run_mode: next })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    renderFrontStatusSection();
    if (isLogsPanelOpen()) {
      await loadLogs();
    }
  } catch (e) {
    state.dry_run_mode = prev;
    renderGeneralPanel();
    renderDryRunPill();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function toggleAutoEvent() {
  const next = !(state.auto_sync_on_event !== false);
  state.auto_sync_on_event = next;
  globalPosterEpoch++;
  renderAutoEventSwitch();
  renderFrontStatusSection();
  patchAllActiveCardPosters();
  const res = await apiFetch("api/settings/general", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ auto_sync_on_event: next })
  });
  if (res.ok) {
    startJobPolling();
  }
}

function setActionStatus(text, tone = "", spinning = false) {
  const el = document.getElementById("actionStatus");
  if (!el) return;
  if (actionStatusHideTimer) {
    clearTimeout(actionStatusHideTimer);
    actionStatusHideTimer = null;
  }
  if (!text) {
    el.innerHTML = "";
    el.className = "action-status toast-banner";
    return;
  }
  el.className = "action-status toast-banner visible" + (tone ? " " + tone : "");
  const safeText = escapeHtml(text);
  if (spinning) {
    const existingText = el.querySelector(".status-msg");
    if (existingText && el.querySelector(".spinner")) {
      existingText.textContent = text;
      return;
    }
    el.innerHTML = `${spinnerHTML()}<span class="status-msg">${safeText}</span>`;
  } else {
    el.textContent = text;
    actionStatusHideTimer = setTimeout(() => {
      actionStatusHideTimer = null;
      const node = document.getElementById("actionStatus");
      if (node) {
        node.innerHTML = "";
        node.className = "action-status toast-banner";
      }
    }, 4200);
  }
}

function applyJobUI() {
  const job = state.job || {};
  const btnRefresh = document.getElementById("btnRefresh");
  const btnSyncAll = document.getElementById("btnSyncAll");
  if (job.running) {
    if (btnRefresh) btnRefresh.disabled = true;
    if (btnSyncAll) btnSyncAll.disabled = true;
  } else {
    if (btnRefresh) btnRefresh.disabled = false;
    if (btnSyncAll) btnSyncAll.disabled = false;
    if (syncingListIds.size > 0) {
      syncingListIds.clear();
    }
  }
  renderFrontStatusSection();
}

let activePollToken = 0;
let isJobPollingActive = false;
function startJobPolling() {
  if (isJobPollingActive) return;
  isJobPollingActive = true;
  const token = ++activePollToken;
  (async () => {
    try {
      for (let i = 0; i < 500; i++) {
        await new Promise(r => setTimeout(r, i === 0 ? 350 : 600));
        if (token !== activePollToken) return;
        const prevSnap = captureCardLayoutSnapshot();
        try {
          await loadState(false, { skipJobPollKick: true });
        } catch (_) {}
        try { renderKPIs(); } catch (_) {}
        try { renderTabs(); } catch (_) {}
        try { renderStatusFilter(); } catch (_) {}
        try {
          if (shouldFullRenderAfterSync(prevSnap)) {
            render();
          } else {
            patchVisibleCardsFromState();
          }
        } catch (_) {}
        if (!state.job || !state.job.running) {
          // One final clean state pull so completed timestamp / clear detail settles cleanly.
          try { await loadState(false, { skipJobPollKick: true }); } catch (_) {}
          if (state.job) state.job.running = false;
          try { renderKPIs(); } catch (_) {}
          try { patchVisibleCardsFromState(); } catch (_) {}
          applyJobUI();
          return;
        }
        applyJobUI();
      }
    } finally {
      if (token === activePollToken) {
        isJobPollingActive = false;
      }
    }
  })();
}

async function updateSchedule(intervalMinutes) {
  try {
    const res = await apiFetch("api/schedule", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ interval_minutes: intervalMinutes })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    await loadState(false);
    renderKPIs();
    renderSchedulerPanel();
    setActionStatus(`✓ ${t("schedSaved")}`, "ok", false);
    setTimeout(() => applyJobUI(), 2500);
  } catch (e) {
    renderSchedulerPanel();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function triggerManualSyncFromScheduler() {
  if (state.scheduler && state.scheduler.automate_takeover) return;
  await syncNow(0);
  renderSchedulerPanel();
}

async function fetchAnonymizedLogText() {
  const res = await apiFetch("api/logs/anonymized");
  if (!res || !res.ok) return t("logFetchError");
  const data = await res.json();
  return (data && data.report) ? data.report : t("logEmptyPreview");
}

let issueLogPreviewDismissed = false;

function isIssueLogPreviewOpen() {
  const prev = document.getElementById("issueLogPreview");
  return Boolean(prev && !prev.classList.contains("hidden"));
}

async function loadIssueLogPreview() {
  const prev = document.getElementById("issueLogPreview");
  if (!prev) return;
  prev.textContent = t("logLoadingPreview");
  prev.textContent = await fetchAnonymizedLogText();
}

async function ensureIssueLogPreviewOpen() {
  const prev = document.getElementById("issueLogPreview");
  const btn = document.getElementById("btnToggleLogPreview");
  if (!prev) return;
  if (issueLogPreviewDismissed) {
    prev.classList.add("hidden");
    if (btn) btn.textContent = t("btnShowLogPreview");
    return;
  }
  prev.classList.remove("hidden");
  if (btn) btn.textContent = t("btnHideLogPreview");
  await loadIssueLogPreview();
}

async function toggleIssueLogPreview() {
  const prev = document.getElementById("issueLogPreview");
  const btn = document.getElementById("btnToggleLogPreview");
  if (!prev) return;
  if (isIssueLogPreviewOpen()) {
    issueLogPreviewDismissed = true;
    prev.classList.add("hidden");
    if (btn) btn.textContent = t("btnShowLogPreview");
    return;
  }
  issueLogPreviewDismissed = false;
  prev.classList.remove("hidden");
  if (btn) btn.textContent = t("btnHideLogPreview");
  await loadIssueLogPreview();
}

async function copyDiagnosticsReport() {
  const btn = document.getElementById("btnCopyDiagnostics");
  if (btn) btn.disabled = true;
  try {
    const anonLog = await fetchAnonymizedLogText();
    if (navigator.clipboard && navigator.clipboard.writeText) {
      await navigator.clipboard.writeText(anonLog);
    }
    setActionStatus(`✓ ${t("githubDiagCopiedToast")}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function getCredentialEntry(id) {
  const creds = Array.isArray(state && state.credentials) ? state.credentials : [];
  return creds.find(c => c && c.id === id) || null;
}

function getCredentialStatus(id) {
  const ent = getCredentialEntry(id);
  if (ent && ent.status) return ent.status;
  if (id === "mdblist") return state && state.has_mdblist_key ? "valid" : "not_configured";
  if (id === "silo") return state && state.has_silo_key ? "valid" : "not_configured";
  if (id === "tmdb") return state && state.has_tmdb_key ? "valid" : "not_configured";
  return "not_configured";
}

function isMDBListValid() {
  return getCredentialStatus("mdblist") === "valid";
}

function isTMDBValid() {
  return getCredentialStatus("tmdb") === "valid";
}

function areRequiredCredentialsValid() {
  const creds = Array.isArray(state && state.credentials) ? state.credentials : [];
  const reqs = creds.filter(c => c && c.tier === "required");
  if (reqs.length > 0) {
    return reqs.every(c => c.status === "valid");
  }
  return Boolean(state && state.has_mdblist_key && state.has_silo_key);
}

function getCredentialDisplayName(cred) {
  if (!cred) return "";
  if (cred.id === "mdblist") return t("credNameMdblist");
  if (cred.id === "silo") return t("credNameSilo");
  if (cred.id === "tmdb") return t("credNameTmdb");
  return cred.name || cred.id || "";
}

function getCredentialShortName(cred) {
  if (!cred) return "";
  if (cred.id === "mdblist") return "MDBList";
  if (cred.id === "silo") return "Silo";
  if (cred.id === "tmdb") return "TMDb";
  return cred.name || cred.id || "";
}

function statusIconSVG(kind) {
  if (kind === "valid") {
    return '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="m9 12 2 2 4-4"/></svg>';
  }
  if (kind === "invalid") {
    return '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3Z"/><path d="M12 9v4"/><path d="M12 17h.01"/></svg>';
  }
  return '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M8 12h8"/></svg>';
}

async function loadState(captureInitialOrder = false, opts = {}) {
  const res = await apiFetch("api/state?_t=" + Date.now());
  if (!res.ok) return;
  const prevTmdbValid = isTMDBValid();
  state = await res.json();
  stateLoadedOnce = true;
  if (typeof state.cache_epoch === "number") {
    if (lastCacheEpoch !== null && state.cache_epoch !== lastCacheEpoch) {
      discoverTabCache.clear();
      discoverPosterRequestedIds.clear();
      discoverPendingIds.clear();
      discoverLoadedKey = "";
      if (discoverPopoverOpen) {
        runDiscoverSearch();
      }
    }
    lastCacheEpoch = state.cache_epoch;
  }
  updateBackLink();
  renderAutoEventSwitch();
  renderDryRunPill();
  renderLogsHeaderDebugSwitch();
  renderStatusFilter();
  renderHeroBackdrop();
  renderSupporterGate();
  populateAboutPanel();
  if (prevTmdbValid !== isTMDBValid() || !isTMDBValid()) {
    populateArtworkSourceSelect("master");
    updateArtworkControlsAvailability("master");
    populateArtworkSourceSelect("studio");
    updateArtworkControlsAvailability("studio");
    populateTMDBSettingsUI();
  }
  if (activeMasterTab === "general") {
    renderGeneralPanel();
  }
  if (activeMasterTab === "scheduler") {
    renderSchedulerPanel();
  }
  if (activeMasterTab === "automate") {
    renderAutomateDryRunCard();
    updateAutomateLabTabVisibility();
    if (activeAutomateSubTab === "lists") {
      patchAutomateListsLiveUI();
    } else if (activeAutomateSubTab === "history") {
      renderAutomateHistoryTab();
    } else if (activeAutomateSubTab === "lab") {
      renderAutomateLabTab();
    } else if (opts.refreshArrConfig) {
      populateArrConfigUI();
    }
  }
  if (activeMasterTab === "status") {
    renderStatusPanel();
  }
  if ((isMDBListValid() || isTMDBValid()) && (!Array.isArray(state.hero_backdrops) || state.hero_backdrops.length === 0) && !heroRetryScheduled) {
    heroRetryScheduled = true;
    setTimeout(() => { loadState(false).catch(() => {}); }, 2500);
  }
  document.getElementById("setupNotice").style.display = "none";

  if (captureInitialOrder) {
    initialActiveOrder = new Set();
    Object.values(state.rules || {}).forEach(r => {
      if (r && r.enabled) initialActiveOrder.add(r.list_id);
    });
  }
  applyJobUI();
  renderFrontStatusSection();
  startFrontAutomatePollIfNeeded();
  if (!opts.skipJobPollKick && state.job && state.job.running) {
    startJobPolling();
  }
  scheduleBackfillPoll();
}

function scheduleBackfillPoll() {
  if (posterBackfillPollTimer) {
    clearTimeout(posterBackfillPollTimer);
    posterBackfillPollTimer = null;
  }
  if (!state || !state.poster_backfill_running || (state.job && state.job.running)) {
    return;
  }
  posterBackfillPollTimer = setTimeout(async () => {
    posterBackfillPollTimer = null;
    await loadState(false);
    renderKPIs();
    patchVisibleCardsFromState();
  }, 2200);
}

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

function renderRequiredCredentialsGate() {
  const overlay = document.getElementById("requiredCredentialsGateOverlay");
  const titleEl = document.getElementById("reqCredGateTitle");
  const bodyEl = document.getElementById("reqCredGateBody");
  const listEl = document.getElementById("reqCredGateList");
  const settingsBtn = document.getElementById("reqCredGateSettingsBtn");
  const recheckBtn = document.getElementById("reqCredGateRecheckBtn");

  if (titleEl) titleEl.textContent = t("reqCredGateTitle");
  if (bodyEl) bodyEl.textContent = t("reqCredGateBody");
  if (settingsBtn) {
    settingsBtn.textContent = t("reqCredGateSettingsBtn");
    const base = getSiloOrigin();
    settingsBtn.href = base ? `${base}/admin/plugins/community.nexus` : "/admin/plugins/community.nexus";
  }
  if (recheckBtn) {
    recheckBtn.disabled = credentialsValidating;
    recheckBtn.innerHTML = credentialsValidating
      ? `${spinnerHTML()} ${escapeHtml(t("statusValidating"))}`
      : escapeHtml(t("reqCredGateRecheckBtn"));
  }

  if (listEl) {
    const creds = Array.isArray(state && state.credentials) ? state.credentials : [];
    const reqs = creds.filter(c => c && c.tier === "required");
    const rows = reqs.length > 0 ? reqs : [
      { id: "mdblist", name: "MDBList API Key", tier: "required", status: getCredentialStatus("mdblist") },
      { id: "silo", name: "Silo Server API Key", tier: "required", status: getCredentialStatus("silo") }
    ];
    listEl.innerHTML = rows.map(c => {
      const st = c.status || "not_configured";
      const cls = st === "valid" ? "valid" : (st === "invalid" ? "invalid" : "missing");
      const badgeText = st === "valid"
        ? t("statusValidated")
        : (st === "invalid" ? t("statusInvalidShort") : t("statusMissingShort"));
      const detail = st === "invalid" && c.error_detail
        ? `<div class="req-cred-gate-detail">${escapeHtml(c.error_detail)}</div>`
        : "";
      return `
        <div class="req-cred-gate-row ${cls}">
          <div class="status-cred-left">
            <span class="status-cred-ico ${cls}">${statusIconSVG(cls)}</span>
            <div class="req-cred-gate-info">
              <div class="req-cred-gate-name">${escapeHtml(getCredentialDisplayName(c))}</div>
              ${detail}
            </div>
          </div>
          <span class="status-cred-badge ${cls}">${escapeHtml(badgeText)}</span>
        </div>
      `;
    }).join("");
  }

  const reqMissingOrInvalid = stateLoadedOnce && !areRequiredCredentialsValid();
  if (overlay) {
    overlay.classList.toggle("hidden", !reqMissingOrInvalid);
  }
  return reqMissingOrInvalid;
}

function renderSupporterGate() {
  const overlay = document.getElementById("supporterGateOverlay");
  const workspace = document.getElementById("mainWorkspace");
  if (!overlay) return;

  const titleEl = document.getElementById("supporterGateTitle");
  const bodyEl = document.getElementById("supporterGateBody");
  const ctaEl = document.getElementById("supporterGateCta");
  const discEl = document.getElementById("supporterGateDisclaimer");
  if (titleEl) titleEl.textContent = t("supporterGateTitle");
  if (bodyEl) bodyEl.textContent = t("supporterGateBody");
  if (ctaEl) ctaEl.textContent = t("supporterGateCta");
  if (discEl) discEl.textContent = t("supporterGateDisclaimer");

  const reqGated = renderRequiredCredentialsGate();
  if (reqGated) {
    overlay.classList.add("hidden");
    document.body.classList.remove("supporter-gated");
    document.body.classList.add("credentials-gated");
    if (workspace) {
      workspace.inert = true;
      workspace.setAttribute("aria-hidden", "true");
    }
    return;
  }

  document.body.classList.remove("credentials-gated");
  const profile = state.profile;
  const plan = profile ? String(profile.plan || "").trim().toLowerCase() : "";
  const isFree = Boolean(profile) && !profile.is_supporter && (!plan || plan === "free");

  overlay.classList.toggle("hidden", !isFree);
  document.body.classList.toggle("supporter-gated", isFree);
  if (workspace) {
    workspace.inert = isFree;
    if (isFree) workspace.setAttribute("aria-hidden", "true");
    else workspace.removeAttribute("aria-hidden");
  }
}

async function runLiveCredentialValidation() {
  if (credentialsValidating) return;
  credentialsValidating = true;
  const prevReqValid = areRequiredCredentialsValid();
  renderRequiredCredentialsGate();
  if (activeMasterTab === "status") renderStatusPanel();

  try {
    const res = await apiFetch("api/credentials/validate", { method: "POST" });
    if (res.ok) {
      const data = await res.json();
      if (Array.isArray(data && data.credentials)) {
        state.credentials = data.credentials;
      }
      if (data && data.credentials_checked_at) {
        state.credentials_checked_at = data.credentials_checked_at;
      }
    }
    await loadState(!prevReqValid && areRequiredCredentialsValid());
    renderKPIs();
    renderTabs();
    renderStatusFilter();
    render();
  } catch (_) {
  } finally {
    credentialsValidating = false;
    renderSupporterGate();
    if (activeMasterTab === "status") renderStatusPanel();
    if (activeMasterTab === "providers" && activeProviderSubTab === "tmdb") populateTMDBSettingsUI();
    populateArtworkSourceSelect("master");
    updateArtworkControlsAvailability("master");
    populateArtworkSourceSelect("studio");
    updateArtworkControlsAvailability("studio");
  }
}

function recheckCredentialsFromGate() {
  runLiveCredentialValidation();
}

function validateAllCredentialsFromStatus() {
  runLiveCredentialValidation();
}

function renderFooter() {
  const footer = document.getElementById("pluginFooter");
  if (!footer) return;
  const supporterUrl = "https://docs.mdblist.com/docs/supporter";
  footer.innerHTML = `
    <span>${escapeHtml(t("notAffiliatedNotice"))}</span>
    <span>·</span>
    <a href="${supporterUrl}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("supporterGateCta"))}</a>
  `;
}

function renderDonutSVG(segments, centerTop, centerSub = "", size = 56) {
  const r = 16;
  const C = 2 * Math.PI * r;
  const total = segments.reduce((acc, s) => acc + Math.max(0, Number(s.value || 0)), 0);
  let offset = 0;
  const arcs = total > 0
    ? segments.map(s => {
        const val = Math.max(0, Number(s.value || 0));
        if (val <= 0) return "";
        const dash = (val / total) * C;
        const el = `<circle cx="22" cy="22" r="${r}" fill="none" stroke="${s.color}" stroke-width="4.5" stroke-linecap="butt" stroke-dasharray="${dash.toFixed(2)} ${(C - dash).toFixed(2)}" stroke-dashoffset="${(-offset).toFixed(2)}" transform="rotate(-90 22 22)" />`;
        offset += dash;
        return el;
      }).join("")
    : "";
  const topY = centerSub ? "20.5" : "25";
  return `
    <svg class="donut-svg" width="${size}" height="${size}" viewBox="0 0 44 44" aria-hidden="true">
      <circle cx="22" cy="22" r="${r}" fill="none" stroke="var(--border)" stroke-opacity="0.7" stroke-width="4.5" />
      ${arcs}
      <text x="22" y="${topY}" text-anchor="middle" class="donut-center-top">${escapeHtml(centerTop)}</text>
      ${centerSub ? `<text x="22" y="28.5" text-anchor="middle" class="donut-center-sub">${escapeHtml(centerSub)}</text>` : ""}
    </svg>
  `;
}

const ACH_ICON_PATHS = {
  film: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 4v16M17 4v16M3 8h4M3 16h4M17 8h4M17 16h4M3 12h18"/>',
  tv: '<rect x="2" y="7" width="20" height="13" rx="2"/><path d="m17 3-5 4-5-4"/>',
  clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  "check-circle": '<circle cx="12" cy="12" r="9"/><path d="m9 12 2 2 4-4"/>',
  "check-square": '<rect x="3" y="3" width="18" height="18" rx="3"/><path d="m8.5 12 2.5 2.5 4.5-5"/>',
  play: '<polygon points="7 5 19 12 7 19 7 5"/>',
  flame: '<path d="M12 3c2 3 5 5.5 5 9.5a5 5 0 1 1-10 0c0-2.5 1.3-4.6 3-6.5.2 1.8 1.2 3 2.5 3.5-.3-2.2-.5-4.3-.5-6.5z"/>',
  compass: '<circle cx="12" cy="12" r="9"/><polygon points="15.5 8.5 13.5 13.5 8.5 15.5 10.5 10.5 15.5 8.5"/>',
  star: '<polygon points="12 3 14.9 8.9 21.4 9.8 16.7 14.4 17.8 20.8 12 17.8 6.2 20.8 7.3 14.4 2.6 9.8 9.1 8.9 12 3"/>',
  message: '<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/>',
  heart: '<path d="M12 20.5 4.9 13.4a4.8 4.8 0 0 1 6.8-6.8L12 7l.3-.4a4.8 4.8 0 0 1 6.8 6.8L12 20.5z"/>',
  users: '<circle cx="9" cy="8" r="3.5"/><path d="M2.5 20a6.5 6.5 0 0 1 13 0"/><circle cx="17" cy="9" r="2.5"/><path d="M16.5 14.5a5 5 0 0 1 5 5.5"/>',
  list: '<path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01"/>',
  "thumbs-up": '<path d="M7 11v9H4a1 1 0 0 1-1-1v-7a1 1 0 0 1 1-1h3zm3 9h7.3a2 2 0 0 0 2-1.6l1-6A2 2 0 0 0 18.3 10H14V6a2 2 0 0 0-2-2l-3 6v10z"/>',
  archive: '<rect x="3" y="4" width="18" height="4" rx="1"/><path d="M5 8v11a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8M10 12h4"/>',
  database: '<ellipse cx="12" cy="5.5" rx="8" ry="2.5"/><path d="M4 5.5v6c0 1.4 3.6 2.5 8 2.5s8-1.1 8-2.5v-6M4 11.5v6c0 1.4 3.6 2.5 8 2.5s8-1.1 8-2.5v-6"/>',
  layers: '<polygon points="12 3 21 8 12 13 3 8 12 3"/><path d="m3 12 9 5 9-5M3 16l9 5 9-5"/>',
  globe: '<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3a13 13 0 0 1 0 18M12 3a13 13 0 0 0 0 18"/>',
  history: '<path d="M3 12a9 9 0 1 0 3-6.7L3 8M3 3v5h5"/><path d="M12 7v5l3 2"/>',
  language: '<path d="M4 6h10M9 4v2m0 0c0 4.5-2 7.5-5 9.5M6.5 10c1.3 2 2.8 3.5 4.8 4.8M13.5 20l3.5-9 3.5 9M14.7 17.5h4.6"/>',
  gem: '<polygon points="6 4 18 4 22 9 12 20 2 9 6 4"/><path d="M2 9h20M12 4l-2 5 2 11 2-11-2-5"/>'
};

function achIconSVG(iconName, size = 14) {
  const inner = ACH_ICON_PATHS[String(iconName || "").toLowerCase()] || ACH_ICON_PATHS.star;
  return `<svg width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${inner}</svg>`;
}

let currentAchMap = new Map();

function showAchTooltip(el) {
  const tip = document.getElementById("achTooltip");
  if (!tip || !el) return;
  const code = el.getAttribute("data-ach-code") || "";
  const b = currentAchMap.get(code);
  if (!b) return;

  const tierTxt = String(b.tier_name || "").trim() || ({ 5: "diamond", 4: "platinum", 3: "gold", 2: "silver", 1: "bronze" }[Number(b.tier)] || "");
  const capTier = tierTxt ? tierTxt.charAt(0).toUpperCase() + tierTxt.slice(1) : "";
  const pinStar = b.pinned_order !== null && b.pinned_order !== undefined ? "★ " : "";
  const unlockedDate = b.unlocked_at ? formatDateTime(b.unlocked_at) : "";
  const rarityText = b.rarity_pct > 0 ? t("achRarityUsers", { pct: Number(b.rarity_pct).toFixed(1) }) : "";
  const footText = unlockedDate
    ? t("achUnlockedOn", { date: unlockedDate })
    : (b.threshold > 0 ? `${Number(b.progress || 0).toLocaleString(currentLang)} / ${Number(b.threshold || 0).toLocaleString(currentLang)}` : "");

  tip.innerHTML = `
    <div class="ach-tooltip-head">${pinStar}${escapeHtml(b.title)}${capTier ? ` · ${escapeHtml(capTier)}` : ""}</div>
    ${b.description ? `<div class="ach-tooltip-desc">${escapeHtml(b.description)}</div>` : ""}
    ${(rarityText || footText) ? `
      <div class="ach-tooltip-meta">
        <span>${rarityText ? escapeHtml(rarityText) : ""}</span>
        <span>${footText ? escapeHtml(footText) : ""}</span>
      </div>
    ` : ""}
  `;
  tip.style.display = "block";
  tip.setAttribute("aria-hidden", "false");

  const rect = el.getBoundingClientRect();
  const tipRect = tip.getBoundingClientRect();
  const pad = 12;
  let top = rect.bottom + 8;
  if (top + tipRect.height > window.innerHeight - pad && rect.top - 8 - tipRect.height >= pad) {
    top = rect.top - 8 - tipRect.height;
  }
  top = Math.max(pad, Math.min(top, window.innerHeight - tipRect.height - pad));
  let left = rect.left + (rect.width - tipRect.width) / 2;
  left = Math.max(12, Math.min(left, window.innerWidth - tipRect.width - 12));

  tip.style.top = `${Math.round(top)}px`;
  tip.style.left = `${Math.round(left)}px`;
}

function hideAchTooltip() {
  const tip = document.getElementById("achTooltip");
  if (!tip) return;
  tip.style.display = "none";
  tip.setAttribute("aria-hidden", "true");
}

function renderPersonalOverview() {
  const container = document.getElementById("personalOverview");
  if (!container) return;

  const profile = state.profile;
  const stats = state.stats;
  const ach = state.achievements;
  const myListsUrl = "https://mdblist.com/mylists/";
  const dashboardUrl = "https://mdblist.com/dashboard/";
  const ctaGroup = `
    <div class="profile-cta-group">
      <a class="mylists-cta" href="${myListsUrl}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("myListsBtn"))}</a>
      <a class="dashboard-cta" href="${dashboardUrl}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("dashboardBtn"))}</a>
    </div>
  `;

  if (!profile) {
    container.innerHTML = `
      <div class="card personal-profile-card">
        <div class="profile-identity">
          <div class="profile-avatar-fallback">MD</div>
          <div class="profile-meta">
            <div class="profile-name-row">
              <span class="profile-name">MDBList</span>
            </div>
            <div class="profile-sub-row">${escapeHtml(t("profileNotLoaded"))}</div>
          </div>
        </div>
        ${ctaGroup}
      </div>
    `;
    return;
  }

  const displayName = (profile.name || profile.username || "MDBList").trim();
  const initialChar = displayName.slice(0, 2).toUpperCase();
  const isSupporter = Boolean(profile.is_supporter) || Number(profile.reward_tier || 0) > 0;
  const avatarInner = profile.avatar_url
    ? `<img class="profile-avatar" src="${escapeHtml(profile.avatar_url)}" alt="" referrerpolicy="no-referrer" onerror="this.style.display='none';this.nextElementSibling.style.display='flex'" /><div class="profile-avatar-fallback" style="display:none">${escapeHtml(initialChar)}</div>`
    : `<div class="profile-avatar-fallback">${escapeHtml(initialChar)}</div>`;
  const avatarHtml = `<div class="profile-avatar-wrap${isSupporter ? " supporter-glow" : ""}">${avatarInner}</div>`;

  const joinedYear = profile.date_joined && String(profile.date_joined).length >= 4 ? String(profile.date_joined).slice(0, 4) : "";
  const limits = profile.limits || {};
  const quotaItems = [];
  if (limits.lists > 0 || profile.lists_used > 0) {
    quotaItems.push(`<span class="quota-pill">${escapeHtml(t("quotaLists"))}: ${Number(profile.lists_used || 0).toLocaleString(currentLang)}${limits.lists > 0 ? " / " + Number(limits.lists).toLocaleString(currentLang) : ""}</span>`);
  }
  if (limits.external_lists > 0 || profile.external_lists_used > 0) {
    quotaItems.push(`<span class="quota-pill">${escapeHtml(t("quotaExternal"))}: ${Number(profile.external_lists_used || 0).toLocaleString(currentLang)}${limits.external_lists > 0 ? " / " + Number(limits.external_lists).toLocaleString(currentLang) : ""}</span>`);
  }
  if (limits.ai_lists > 0 || profile.ai_lists_used > 0) {
    quotaItems.push(`<span class="quota-pill">${escapeHtml(t("quotaAi"))}: ${Number(profile.ai_lists_used || 0).toLocaleString(currentLang)}${limits.ai_lists > 0 ? " / " + Number(limits.ai_lists).toLocaleString(currentLang) : ""}</span>`);
  }
  const achPill = (ach && ach.total > 0)
    ? `<span class="badge matched">${escapeHtml(t("achUnlockedRatio", { unlocked: Number(ach.unlocked || 0).toLocaleString(currentLang), total: Number(ach.total || 0).toLocaleString(currentLang) }))}</span>`
    : "";

  const blockA = `
    <div class="card personal-profile-card">
      <div class="profile-identity">
        ${avatarHtml}
        <div class="profile-meta">
          <div class="profile-name-row">
            <span class="profile-name">${escapeHtml(displayName)}</span>
            ${profile.username ? `<span class="profile-handle">@${escapeHtml(profile.username)}</span>` : ""}
            ${isSupporter ? `<span class="supporter-pill">♥ ${escapeHtml(t("supporterBadge"))}</span>` : ""}
            ${profile.plan ? `<span class="badge">${escapeHtml(profile.plan)}</span>` : ""}
            ${achPill}
          </div>
          <div class="profile-sub-row">
            ${joinedYear ? `<span>${escapeHtml(t("memberSince", { year: joinedYear }))}</span>` : ""}
            ${quotaItems.length ? `<div class="quota-pills">${quotaItems.join("")}</div>` : ""}
          </div>
        </div>
      </div>
      ${ctaGroup}
    </div>
  `;

  let blockB = "";
  const rt = (stats && stats.runtime) || {};
  const mv = (stats && stats.movies) || {};
  const sh = (stats && stats.shows) || {};
  const ep = (stats && stats.episodes) || {};
  const hasStatsData = Boolean(stats) && (
    Number(rt.all_time_hours || 0) > 0 ||
    Number(mv.all_time || 0) > 0 ||
    Number(sh.all_time || 0) > 0 ||
    Number(ep.all_time || 0) > 0
  );

  if (hasStatsData) {
    const sm = stats.summary || {};
    const tg = sm.top_genre || {};
    const curYear = stats.current_year || new Date().getFullYear();
    const lastYear = stats.last_year || (curYear - 1);
    const fmtNum = v => Math.round(Number(v || 0)).toLocaleString(currentLang);
    const fmtDec = v => Number(v || 0).toFixed(1);

    // 1. Watch Time + Pace + Streak card
    const yearHrs = Number(rt.year_hours || sm.year_runtime_hours || 0);
    const prevHrs = Number(rt.last_year_hours || 0);
    let paceHtml = "";
    if (rt.pace && rt.pace.label) {
      const cls = rt.pace.direction === "down" ? "down" : "up";
      paceHtml = `<span class="stat-pill ${cls}">${escapeHtml(rt.pace.label)}</span>`;
    } else if (prevHrs > 0) {
      const diffPct = Math.round(((yearHrs - prevHrs) / prevHrs) * 100);
      const sign = diffPct >= 0 ? `+${diffPct}%` : `${diffPct}%`;
      paceHtml = `<span class="stat-pill ${diffPct >= 0 ? "up" : "down"}">${escapeHtml(t("statPaceVsLastYear", { delta: sign, year: lastYear }))}</span>`;
    }
    const actTot = (stats.watch_activity && stats.watch_activity.summary && stats.watch_activity.summary.total) || {};
    const streakHtml = (Number(actTot.current_streak || 0) > 0 || Number(actTot.active_days || 0) > 0)
      ? `<span class="stat-pill">${escapeHtml(t("statStreakActive", { streak: Number(actTot.current_streak || 0).toLocaleString(currentLang), active: Number(actTot.active_days || 0).toLocaleString(currentLang) }))}</span>`
      : "";

    // 2. Viewing Mix SVG Donut (Movies vs TV Shows)
    const movieHrs = Number(rt.movie_hours || mv.runtime_hours || 0);
    const showHrs = Number(rt.episode_hours || ep.runtime_hours || 0);
    const mixUseHours = (movieHrs + showHrs) > 0;
    const mixMovieVal = mixUseHours ? movieHrs : Number(mv.all_time || 0);
    const mixShowVal = mixUseHours ? showHrs : Number(sh.all_time || 0);
    const totalMixHours = Math.round(Number(rt.all_time_hours || (movieHrs + showHrs) || 0));
    const mixRing = renderDonutSVG(
      [
        { value: mixMovieVal, color: "var(--tier-diamond)" },
        { value: mixShowVal, color: "var(--supporter-accent)" }
      ],
      totalMixHours > 0 ? t("kpiHoursShort", { hours: totalMixHours.toLocaleString(currentLang) }) : fmtNum(Number(mv.all_time || 0) + Number(sh.all_time || 0)),
      "",
      58
    );

    // 3. Signature Genre + Stacked Distribution Bar
    const genrePalette = ["var(--tier-diamond)", "var(--supporter-accent)", "var(--tier-gold)", "var(--success)"];
    const genreList = (stats.genres && Array.isArray(stats.genres.items) && stats.genres.items.length > 0)
      ? stats.genres.items.slice(0, 4)
      : (tg.name ? [tg] : []);
    const genreBarSegs = genreList.map((g, idx) => {
      const w = Math.max(4, Number(g.pct || 0));
      return `<div class="genre-stack-seg" style="width:${w}%;background:${genrePalette[idx % genrePalette.length]};"></div>`;
    }).join("");
    const genreLegend = genreList.map((g, idx) => `
      <span class="stat-legend-item">
        <span class="legend-dot" style="background:${genrePalette[idx % genrePalette.length]};"></span>
        <span>${escapeHtml(g.name)} ${Math.round(Number(g.pct || 0))}%</span>
      </span>
    `).join("");

    // 4. TV Shows Progress SVG Donut
    const shComp = Number(sh.completed || 0);
    const shProg = Number(sh.in_progress || 0);
    const shAll = Number(sh.all_time || (shComp + shProg) || 0);
    const shDonePct = (shComp + shProg) > 0 ? Math.round((shComp / (shComp + shProg)) * 100) : 0;
    const showRing = renderDonutSVG(
      [
        { value: shComp, color: "var(--success)" },
        { value: shProg, color: "var(--warning)" }
      ],
      `${shDonePct}%`,
      "",
      58
    );

    blockB = `
      <div class="personal-stats-grid">
        <div class="card stat-card">
          <div class="stat-label">${escapeHtml(t("statWatchTime"))}</div>
          <div class="stat-val">${escapeHtml(t("statHoursDays", { hours: fmtNum(rt.all_time_hours), days: fmtNum(rt.all_time_days) }))}</div>
          <div class="stat-sub">${escapeHtml(t("statWatchTimeSub", { year: curYear, hours: fmtNum(yearHrs), days: fmtNum(rt.year_days) }))}</div>
          ${(paceHtml || streakHtml) ? `<div class="stat-pill-row">${paceHtml}${streakHtml}</div>` : ""}
        </div>
        <div class="card stat-card stat-card-ring">
          <div class="stat-card-body">
            <div class="stat-label">${escapeHtml(t("statViewingMix"))}</div>
            <div class="stat-val">${Number(mv.all_time || 0).toLocaleString(currentLang)} · ${Number(sh.all_time || 0).toLocaleString(currentLang)}</div>
            <div class="stat-legend">
              <div class="stat-legend-item"><span class="legend-dot" style="background:var(--tier-diamond);"></span><span>${escapeHtml(t("mediaMovie"))}: ${Number(mv.all_time || 0).toLocaleString(currentLang)} (★ ${fmtDec(mv.avg_rating)})</span></div>
              <div class="stat-legend-item"><span class="legend-dot" style="background:var(--supporter-accent);"></span><span>${escapeHtml(t("mediaShow"))}: ${Number(ep.all_time || 0).toLocaleString(currentLang)} ep (★ ${fmtDec(sh.avg_rating)})</span></div>
            </div>
          </div>
          ${mixRing}
        </div>
        <div class="card stat-card">
          <div class="stat-label">${escapeHtml(t("statTopGenre"))}</div>
          <div class="stat-val">${escapeHtml(tg.name || "—")}</div>
          <div class="stat-sub">${tg.name ? escapeHtml(t("statTopGenreSub", { pct: fmtDec(tg.pct), count: Number(tg.count || 0).toLocaleString(currentLang) })) : "—"}</div>
          ${genreBarSegs ? `<div class="genre-stack-bar">${genreBarSegs}</div><div class="genre-stack-legend">${genreLegend}</div>` : ""}
        </div>
        <div class="card stat-card stat-card-ring">
          <div class="stat-card-body">
            <div class="stat-label">${escapeHtml(t("statShowProgress"))}</div>
            <div class="stat-val">${shAll.toLocaleString(currentLang)} ${escapeHtml(t("mediaShow"))}</div>
            <div class="stat-legend">
              <div class="stat-legend-item"><span class="legend-dot" style="background:var(--success);"></span><span>${escapeHtml(t("statCompletedShows", { count: shComp.toLocaleString(currentLang) }))}</span></div>
              <div class="stat-legend-item"><span class="legend-dot" style="background:var(--warning);"></span><span>${escapeHtml(t("statInProgressShows", { count: shProg.toLocaleString(currentLang) }))}</span></div>
            </div>
          </div>
          ${showRing}
        </div>
      </div>
    `;
  } else {
    blockB = `<div class="card personal-empty-stats">${escapeHtml(t("statsEmptyHint"))}</div>`;
  }

  let blockC = "";
  currentAchMap = new Map();
  if (ach && (ach.total > 0 || (ach.badges && ach.badges.length > 0))) {
    const achPct = ach.total > 0 ? Math.min(100, Math.round((ach.unlocked / ach.total) * 100)) : 0;
    const badgesHtml = (ach.badges || []).map(b => {
      const code = String(b.code || b.title || "");
      currentAchMap.set(code, b);
      const tierStr = String(b.tier_name || "").toLowerCase() || ({ 5: "diamond", 4: "platinum", 3: "gold", 2: "silver", 1: "bronze" }[Number(b.tier)] || "");
      const tierClass = ["diamond", "platinum", "gold", "silver", "bronze"].includes(tierStr) ? `tier-${tierStr}` : "";
      const tierTxt = tierStr ? tierStr.charAt(0).toUpperCase() + tierStr.slice(1) : "";
      const ariaHead = tierTxt ? `${b.title} (${tierTxt})` : b.title;
      const ariaLabel = b.description ? `${ariaHead} — ${b.description}` : ariaHead;
      return `
        <button type="button"
          class="ach-medal ${tierClass}"
          data-ach-code="${escapeHtml(code)}"
          aria-label="${escapeHtml(ariaLabel)}"
          onmouseenter="showAchTooltip(this)"
          onmouseleave="hideAchTooltip()"
          onfocus="showAchTooltip(this)"
          onblur="hideAchTooltip()">
          ${achIconSVG(b.icon, 22)}
        </button>
      `;
    }).join("");

    const upNextHtml = (ach.up_next || []).map(u => {
      const code = String(u.code || u.title || "");
      currentAchMap.set(code, u);
      const pct = u.threshold > 0 ? Math.min(100, Math.round((u.progress / u.threshold) * 100)) : 0;
      return `
        <div class="ach-progress-item"
          data-ach-code="${escapeHtml(code)}"
          onmouseenter="showAchTooltip(this)"
          onmouseleave="hideAchTooltip()">
          <div class="ach-progress-top">
            <span>${achIconSVG(u.icon)} ${escapeHtml(u.title)}</span>
            <span class="ach-progress-pct">${pct}%</span>
          </div>
          ${u.description ? `<div class="ach-progress-desc">${escapeHtml(u.description)}</div>` : ""}
          <div class="bar"><div class="bar-fill" style="width:${pct}%"></div></div>
          <div class="ach-progress-foot">${Number(u.progress || 0).toLocaleString(currentLang)} / ${Number(u.threshold || 0).toLocaleString(currentLang)}</div>
        </div>
      `;
    }).join("");

    blockC = `
      <div class="card personal-achievements-card">
        <div class="ach-head">
          <div class="ach-head-left">
            <span class="ach-title">${escapeHtml(t("achTitle"))}</span>
            <span class="badge matched">${escapeHtml(t("achUnlockedRatio", { unlocked: Number(ach.unlocked || 0).toLocaleString(currentLang), total: Number(ach.total || 0).toLocaleString(currentLang) }))}</span>
          </div>
          <div class="ach-bar-wrap"><div class="bar"><div class="bar-fill" style="width:${achPct}%"></div></div></div>
        </div>
        ${badgesHtml ? `<div class="ach-badges-row">${badgesHtml}</div>` : ""}
        ${upNextHtml ? `
          <div class="ach-upnext-block">
            <div class="ach-upnext-label">${escapeHtml(t("achUpNext"))}</div>
            <div class="ach-upnext-grid">${upNextHtml}</div>
          </div>
        ` : ""}
      </div>
    `;
  }

  container.innerHTML = blockA + blockB + blockC;
}

function formatFrontRunTimeOnly(isoStr) {
  if (!isoStr) return "";
  const d = new Date(isoStr);
  if (Number.isNaN(d.getTime())) return "";
  const dt = getEffectiveDateTimeSettings();
  const tz = resolveEffectiveTimeZone(dt);
  return formatNexusTimeOnly(d, dt, tz);
}

function formatFrontRunTimeRange(startIso, endIso) {
  const startStr = formatFrontRunTimeOnly(startIso || endIso);
  const endStr = formatFrontRunTimeOnly(endIso || startIso);
  if (!startStr && !endStr) return "—";
  if (!endStr || startStr === endStr) return startStr;
  return `${startStr} – ${endStr}`;
}

function stopFrontAutomatePolling() {
  if (frontAutomatePollTimer) {
    clearInterval(frontAutomatePollTimer);
    frontAutomatePollTimer = null;
  }
  if (frontAutomateCountdownTimer) {
    clearInterval(frontAutomateCountdownTimer);
    frontAutomateCountdownTimer = null;
  }
}

function startFrontAutomatePollIfNeeded() {
  const debugSim = isDebugSimulateEnabled();
  const orders = Array.isArray(state?.automate_orders) ? state.automate_orders : [];
  const activeOrders = orders.filter(o => (debugSim || !o.simulated) && ["ordered", "searching", "downloading", "importing", "indexing"].includes(String(o.status || "").toLowerCase()));
  const jobAuto = Boolean(state?.job?.running && state?.job?.kind === "automate");

  if (!jobAuto && activeOrders.length === 0) {
    stopFrontAutomatePolling();
    return;
  }

  if (!frontAutomatePollTimer) {
    frontAutomatePollTimer = setInterval(async () => {
      try {
        await loadState(false, { skipJobPollKick: true });
      } catch (_) {}
    }, 3500);
  }
}

function renderFrontStatusSection() {
  setTextById("frontStatusTitle", t("frontStatusTitle"));
  const debugSim = isDebugSimulateEnabled();

  // --- Subsection 1: MDBList Sync ---
  const syncBox = document.getElementById("frontStatusSyncBox");
  if (syncBox) {
    const job = state?.job || {};
    const autoOn = state?.auto_sync_on_event !== false;
    const sc = state?.scheduler || {};
    const intervalMins = typeof sc.interval_minutes === "number" ? sc.interval_minutes : 60;
    const schedLabel = getScheduleIntervalLabel(intervalMins);
    const drySyncBadge = (debugSim && state?.dry_run_mode)
      ? `<span class="badge general-status-badge warn">${escapeHtml(t("dryRunTopbarPill"))}</span>`
      : "";

    const badgesHTML = `
      <div class="front-status-badges">
        ${drySyncBadge}
        <span class="badge ${autoOn ? "ok" : ""}">${escapeHtml(autoOn ? t("statusSyncAutoOnBadge") : t("statusSyncAutoOffBadge"))}</span>
        <span class="badge">${escapeHtml(schedLabel)}</span>
      </div>
    `;

    let syncBodyHTML = "";
    let syncStateCls = "";
    const isSyncJob = Boolean(job.running && job.kind !== "automate");
    if (isSyncJob) {
      syncStateCls = "is-running";
      const label = job.kind === "refresh"
        ? t("bgRefreshing")
        : (job.kind === "posters"
          ? (job.detail ? `${t("bgPosters")} (${job.detail})` : t("bgPosters"))
          : (job.detail ? `${t("bgSyncing")} (${job.detail})` : t("bgSyncing")));
      syncBodyHTML = `
        <div class="front-sync-line is-running">
          ${spinnerHTML()}
          <span class="front-sync-text">${escapeHtml(label)}</span>
        </div>
        <div class="front-sync-marquee"><div class="front-sync-marquee-bar"></div></div>
      `;
    } else if (job.last_error) {
      syncStateCls = "is-error";
      syncBodyHTML = `
        <div class="front-sync-line is-error">
          <span class="front-status-dot err" aria-hidden="true">⚠</span>
          <span class="front-sync-text">${escapeHtml(t("statusSyncErrorPrefix", { error: job.last_error }))}</span>
        </div>
      `;
    } else if (state?.last_full_sync) {
      syncStateCls = "is-ok";
      const enabledRules = Object.values(state?.rules || {}).filter(r => r && r.enabled);
      const totalMatched = enabledRules.reduce((sum, r) => sum + Number(r.last_matched_count || 0), 0);
      const timeStr = formatDateTime(state.last_full_sync);
      const msg = t("statusSyncIdleSummary", {
        lists: enabledRules.length.toLocaleString(currentLang),
        matched: totalMatched.toLocaleString(currentLang),
        time: timeStr
      });
      syncBodyHTML = `
        <div class="front-sync-line is-ok">
          <span class="front-status-dot ok" aria-hidden="true">✓</span>
          <span class="front-sync-text">${escapeHtml(msg)}</span>
        </div>
      `;
    } else {
      syncBodyHTML = `
        <div class="front-sync-line is-idle">
          <span class="front-sync-text">${escapeHtml(t("statusSyncNever"))}</span>
        </div>
      `;
    }

    syncBox.className = `front-status-subcard ${syncStateCls}`;
    syncBox.innerHTML = `
      <div class="front-subcard-head">
        <span class="front-subcard-title">${escapeHtml(t("statusMdblistSyncTitle"))}</span>
        ${badgesHTML}
      </div>
      <div class="front-subcard-body">${syncBodyHTML}</div>
    `;
  }

  // --- Subsection 2: MDBList Automate ---
  const autoBox = document.getElementById("frontStatusAutomateBox");
  if (autoBox) {
    const orders = Array.isArray(state?.automate_orders) ? state.automate_orders : [];
    const activeOrders = orders.filter(o =>
      (debugSim || !o.simulated) &&
      ["ordered", "searching", "downloading", "importing", "indexing"].includes(String(o.status || "").toLowerCase())
    );
    const jobRunningAutomate = Boolean(state?.job?.running && state?.job?.kind === "automate");

    const quietBadge = state?.automate_quiet_hours_active
      ? `<span class="badge automate-quiet-badge">${escapeHtml(state.automate_quiet_hours_until ? t("automateQuietActiveUntil", { time: formatDateTime(state.automate_quiet_hours_until) }) : t("automateQuietActive"))}</span>`
      : "";
    const globalDisabledBadge = (debugSim && state?.disable_global_quota)
      ? `<span class="badge automate-global-quota-badge beta-disabled">${escapeHtml(t("automateGlobalQuotaDisabledBeta"))}</span>`
      : "";

    let activeBannerHTML = "";
    if (jobRunningAutomate || activeOrders.length > 0) {
      if (activeOrders.length > 0) {
        const bannerOrd = pickPriorityBannerOrder(activeOrders);
        const statusMsg = bannerOrd ? (bannerOrd.status_detail || t("automateLiveStatusSearching")) : t("automateRunning");
        const timeSuffix = (bannerOrd && bannerOrd.status === "downloading" && bannerOrd.time_left) ? ` · ${bannerOrd.time_left}` : "";
        const pct = (bannerOrd && ["downloading", "importing", "indexing"].includes(bannerOrd.status))
          ? Math.max(0, Math.min(100, Number(bannerOrd.progress_pct || 0)))
          : null;
        const progressHTML = pct !== null
          ? `<div class="automate-live-progress"><div class="automate-live-progress-bar" style="width:${pct.toFixed(0)}%"></div></div>`
          : `<div class="front-sync-marquee"><div class="front-sync-marquee-bar"></div></div>`;
        const chipsHTML = `<div class="automate-order-chips">${activeOrders.map(formatOrderChipLabel).join("")}</div>`;
        activeBannerHTML = `
          <div class="automate-live-status-box is-active front-automate-active-banner">
            <div class="automate-live-status-top">
              <span class="automate-live-status-msg">${spinnerHTML()} ${escapeHtml(statusMsg + timeSuffix)}</span>
              <span class="badge automate-live-complete-pill">${escapeHtml(t("automateStatusActiveCount", { count: activeOrders.length }))}</span>
            </div>
            ${progressHTML}
            ${chipsHTML}
          </div>
        `;
      } else {
        activeBannerHTML = `
          <div class="automate-live-status-box is-active front-automate-active-banner">
            <div class="automate-live-status-top">
              <span class="automate-live-status-msg">${spinnerHTML()} ${escapeHtml(t("automateRunning"))}</span>
            </div>
            <div class="front-sync-marquee"><div class="front-sync-marquee-bar"></div></div>
          </div>
        `;
      }
    }

    let rawRuns = Array.isArray(state?.recent_automate_runs) ? state.recent_automate_runs : [];
    if (rawRuns.length === 0 && state?.last_automate_run && state.last_automate_run.timestamp) {
      rawRuns = [state.last_automate_run];
    }
    const visibleRuns = rawRuns.filter(run => {
      if (!run || !run.timestamp) return false;
      if (!debugSim && (run.simulated || run.dry_run || String(run.trigger || "").toLowerCase().startsWith("lab_"))) {
        return false;
      }
      return true;
    }).slice(0, 5);

    let runsHTML = "";
    if (visibleRuns.length === 0) {
      runsHTML = `<div class="front-automate-empty">${escapeHtml(t("statusAutomateNone"))}</div>`;
    } else {
      runsHTML = `<div class="front-automate-runs-list">${visibleRuns.map(run => {
        const tone = (run.status_tone === "error" || run.status_tone === "warning" || run.status_tone === "success")
          ? run.status_tone
          : (run.error ? "error" : ((Number(run.replacements_count || 0) + Number(run.unmatched_count || 0) + Number(run.failed_count || 0)) > 0 ? "warning" : "success"));
        const timeRange = formatFrontRunTimeRange(run.started_at || run.timestamp, run.ended_at || run.timestamp);

        const listResults = Array.isArray(run.list_results) ? run.list_results : [];
        let listLabel = "Automate";
        if (listResults.length === 1) {
          listLabel = listResults[0].list_name || `#${listResults[0].list_id || 0}`;
        } else if (listResults.length > 1) {
          const names = listResults.map(lr => lr.list_name || `#${lr.list_id || 0}`).filter(Boolean);
          listLabel = names.length <= 2 ? names.join(", ") : `${names.slice(0, 2).join(", ")} +${names.length - 2}`;
        }

        const parts = [timeRange, listLabel];
        const deletedCnt = Number(run.deleted_count || 0);
        if (deletedCnt > 0) {
          parts.push(t(deletedCnt === 1 ? "statusAutomateDeletedOne" : "statusAutomateDeletedMany", { count: deletedCnt }));
        }
        const orderedCnt = Number(run.total_ordered || 0);
        const deliveredCnt = Number(run.delivered_count || 0);
        if (run.dry_run) {
          parts.push(t("statusAutomateSimulatedCount", { count: orderedCnt }));
        } else if (orderedCnt > 0 && deliveredCnt > 0) {
          parts.push(t("statusAutomateDownloadedRatio", { done: deliveredCnt, total: orderedCnt }));
        } else if (orderedCnt > 0) {
          parts.push(t("statusAutomateOrderedCount", { count: orderedCnt }));
        }

        let outcomeText = t("statusAutomateOutcomeSuccess");
        if (run.error) {
          outcomeText = run.error;
        } else if (tone === "error") {
          outcomeText = t("statusAutomateOutcomeFailed");
        } else if (tone === "warning") {
          outcomeText = run.notice || t("statusAutomateOutcomeWarnings");
        }
        parts.push(outcomeText);

        const dryPill = (debugSim && run.dry_run)
          ? `<span class="badge automate-mode-dry">${escapeHtml(t("automateModeDryRun"))}</span>`
          : "";

        return `
          <div class="front-automate-run-row tone-${escapeHtml(tone)}">
            <span class="front-run-dot tone-${escapeHtml(tone)}" aria-hidden="true"></span>
            <span class="front-run-summary">${escapeHtml(parts.join(" · "))}</span>
            ${dryPill}
          </div>
        `;
      }).join("")}</div>`;
    }

    autoBox.className = "front-status-subcard";
    autoBox.innerHTML = `
      <div class="front-subcard-head">
        <span class="front-subcard-title">${escapeHtml(t("statusMdblistAutomateTitle"))}</span>
        <div class="front-status-badges">
          ${quietBadge}
          ${globalDisabledBadge}
        </div>
      </div>
      <div class="front-subcard-body">
        ${activeBannerHTML}
        ${runsHTML}
      </div>
    `;
  }
}

function renderKPIs() {
  renderSupporterGate();
  renderPersonalOverview();
  renderFrontStatusSection();
  const lists = state.lists || [];
  const rules = Object.values(state.rules || {});
  const enabledRules = rules.filter(r => r && r.enabled);

  document.getElementById("valKpiActive").textContent = `${enabledRules.length} / ${lists.length}`;
  document.getElementById("subKpiActive").textContent = `${enabledRules.length} ${t("kpiActiveSub")}`;

  let totalMatched = 0;
  let totalPossible = 0;
  const listMap = new Map(lists.map(l => [l.id, l]));
  enabledRules.forEach(r => {
    totalMatched += (r.last_matched_count || 0);
    const meta = listMap.get(r.list_id);
    totalPossible += (r.last_total_count || (meta ? meta.items : 0) || 0);
  });
  const matchPct = totalPossible > 0 ? Math.round((totalMatched / totalPossible) * 100) : 0;
  document.getElementById("valKpiMatched").textContent = totalMatched.toLocaleString(currentLang);
  document.getElementById("subKpiMatched").textContent = t("kpiMatchedSub", {
    total: totalPossible.toLocaleString(currentLang),
    pct: matchPct
  });
  const matchedRingEl = document.getElementById("kpiMatchedRing");
  if (matchedRingEl) {
    matchedRingEl.innerHTML = renderDonutSVG(
      [{ value: matchPct, color: "var(--success)" }, { value: Math.max(0, 100 - matchPct), color: "var(--secondary)" }],
      `${matchPct}%`,
      "",
      48
    );
  }

  if (state.last_full_sync) {
    document.getElementById("valKpiLastSync").textContent = formatDateTime(state.last_full_sync);
    let trigLabel = t("kpiLastSyncManual");
    if (state.last_sync_trigger === "scheduled") trigLabel = t("kpiLastSyncScheduled");
    else if (state.last_sync_trigger === "event") trigLabel = t("kpiLastSyncEvent");
    document.getElementById("subKpiLastSync").textContent = trigLabel;
  } else {
    document.getElementById("valKpiLastSync").textContent = "—";
    document.getElementById("subKpiLastSync").textContent = t("kpiLastSyncNever");
  }

  const q = state.rate_limit || {};
  const quotaRingEl = document.getElementById("kpiQuotaRing");
  if (q.limit > 0) {
    document.getElementById("qUsage").textContent = `${q.used.toLocaleString(currentLang)} / ${q.limit.toLocaleString(currentLang)}`;
    const pct = Math.min(100, Math.round((q.used / q.limit) * 100));
    const resetStr = q.reset_unix > 0 ? ` · ${t("reset")} ${formatDateTime(new Date(q.reset_unix * 1000).toISOString())}` : "";
    document.getElementById("qSub").textContent = `${q.plan || "MDBList"} · ${pct}% (${q.remaining.toLocaleString(currentLang)} ${t("remaining")})${resetStr}`;
    document.getElementById("qBar").style.width = pct + "%";
    if (quotaRingEl) {
      const qColor = pct >= 85 ? "var(--danger)" : (pct >= 65 ? "var(--warning)" : "var(--info)");
      quotaRingEl.innerHTML = renderDonutSVG(
        [{ value: pct, color: qColor }, { value: Math.max(0, 100 - pct), color: "var(--secondary)" }],
        `${pct}%`,
        "",
        48
      );
    }
  } else {
    document.getElementById("qUsage").textContent = q.plan || t("notFetched");
    document.getElementById("qSub").textContent = "";
    document.getElementById("qBar").style.width = "0%";
    if (quotaRingEl) {
      quotaRingEl.innerHTML = renderDonutSVG([{ value: 0, color: "var(--border)" }], "—", "", 48);
    }
  }
}

function renderTabs() {
  const regularLists = (state.lists || []).filter(l => l.id !== WATCHLIST_LIST_ID && l.category !== "watchlist");
  const counts = { all: regularLists.length, dynamic: 0, ai: 0, static: 0, feed: 0, liked: 0, external: 0 };
  regularLists.forEach(l => {
    if (l.category === "liked") counts.liked++;
    else if (l.category === "external") counts.external++;
    else if (counts[l.type] !== undefined) counts[l.type]++;
  });
  const labels = [
    ["all", t("tabAll")], ["dynamic", "Dynamic"], ["ai", "AI"],
    ["static", "Static"], ["feed", "Feed"], ["liked", "Liked"], ["external", "External"]
  ];
  document.getElementById("typeTabs").innerHTML = labels.map(([k, lbl]) =>
    `<div class="tab ${activeTab === k ? "active" : ""}" onclick="activeTab='${k}';renderTabs();render();">${escapeHtml(lbl)}<span>${counts[k] || 0}</span></div>`
  ).join("");
}

function buildMDBListURL(l) {
  if (l.id === WATCHLIST_LIST_ID || l.category === "watchlist") {
    return "https://mdblist.com/watchlist";
  }
  if (l.user_name && l.slug) {
    return `https://mdblist.com/lists/${encodeURIComponent(l.user_name)}/${encodeURIComponent(l.slug)}`;
  }
  return `https://mdblist.com/lists/${encodeURIComponent(l.id)}`;
}

function renderCoverflow(posters, variant = "") {
  const list = Array.isArray(posters) ? posters : [];
  const slots = [];
  for (let i = 0; i < 5; i++) {
    const u = list[i];
    if (u) {
      slots.push(`<div class="coverflow-card"><img src="${escapeHtml(u)}" alt="" loading="lazy" referrerpolicy="no-referrer" onerror="this.parentElement.classList.add('fallback');this.parentElement.textContent='✦';" /></div>`);
    } else {
      slots.push(`<div class="coverflow-card fallback">✦</div>`);
    }
  }
  const cls = variant === "compact" ? "coverflow-stack compact" : "coverflow-stack";
  return `<div class="${cls}">${slots.join("")}</div>`;
}

function buildSiloCollectionsURL(colId) {
  if (!colId) return "";
  const base = getSiloOrigin();
  const path = `/admin/collections/${encodeURIComponent(colId)}/edit`;
  return base ? `${base}${path}` : path;
}

function getLibSummary(rule) {
  const libs = state.libraries || [];
  const sel = rule.library_ids || [];
  if (libs.length === 0) return t("noLibs");
  if (sel.length === 0 || sel.length === libs.length) return t("allLibraries");
  if (sel.length === 1) {
    const found = libs.find(x => x.id === sel[0]);
    return found ? found.name : sel[0];
  }
  return t("selectedLibrariesCount", { count: sel.length });
}

const SORT_ORDER_GROUPS = [
  {
    labelKey: "sortGroupDefault",
    options: [
      { value: "mdblist_default", labelKey: "sortOptMdblistDefault" },
      { value: "mdblist_reverse", labelKey: "sortOptMdblistReverse" },
      { value: "silo_keep", labelKey: "sortOptSiloKeep" }
    ]
  },
  {
    labelKey: "sortGroupDates",
    options: [
      { value: "added_desc", labelKey: "sortOptAddedDesc" },
      { value: "added_asc", labelKey: "sortOptAddedAsc" },
      { value: "release_desc", labelKey: "sortOptReleaseDesc" },
      { value: "release_asc", labelKey: "sortOptReleaseAsc" },
      { value: "tv_last_air_desc", labelKey: "sortOptTvLastAirDesc", requiresTmdb: true },
      { value: "tv_next_air_asc", labelKey: "sortOptTvNextAirAsc", requiresTmdb: true }
    ]
  },
  {
    labelKey: "sortGroupRatings",
    options: [
      { value: "score_desc", labelKey: "sortOptScoreDesc" },
      { value: "score_asc", labelKey: "sortOptScoreAsc" },
      { value: "imdb_desc", labelKey: "sortOptImdbDesc" },
      { value: "imdb_asc", labelKey: "sortOptImdbAsc" },
      { value: "tmdb_desc", labelKey: "sortOptTmdbDesc" },
      { value: "tmdb_asc", labelKey: "sortOptTmdbAsc" },
      { value: "popularity_desc", labelKey: "sortOptPopularityDesc" }
    ]
  },
  {
    labelKey: "sortGroupOther",
    options: [
      { value: "runtime_desc", labelKey: "sortOptRuntimeDesc" },
      { value: "runtime_asc", labelKey: "sortOptRuntimeAsc" },
      { value: "title_asc", labelKey: "sortOptTitleAsc" },
      { value: "title_desc", labelKey: "sortOptTitleDesc" },
      { value: "random", labelKey: "sortOptRandom" }
    ]
  }
];

function renderSortOrderOptions(selectedVal) {
  const current = selectedVal || "mdblist_default";
  const hasTmdb = Boolean(state && state.has_tmdb_key);
  const tmdbSuffix = hasTmdb ? "" : t("sortRequiresTmdbSuffix");
  return SORT_ORDER_GROUPS.map(grp => {
    const optsHtml = grp.options.map(opt => {
      const label = t(opt.labelKey) + (opt.requiresTmdb ? tmdbSuffix : "");
      return `<option value="${escapeHtml(opt.value)}" ${current === opt.value ? "selected" : ""}>${escapeHtml(label)}</option>`;
    }).join("");
    return `<optgroup label="${escapeHtml(t(grp.labelKey))}">${optsHtml}</optgroup>`;
  }).join("");
}

function normalizeDesc(s) {
  return String(s ?? "").replace(/\r\n/g, "\n").trim();
}

function sanitizeRuleDesc(s) {
  const trimmed = normalizeDesc(s);
  if (trimmed.startsWith("Default description") && (trimmed.includes("from Nexus") || trimmed.includes("from MDBList"))) {
    return "";
  }
  return trimmed;
}

function getAutomateActiveCount() {
  const rules = Object.values(state.rules || {});
  return rules.filter(r => r && r.automate_enabled).length;
}

function getAutomateMaxLists() {
  return Number(state.automate_max_lists || 15) || 15;
}

function renderCard(l) {
  const isWatchlist = l.id === WATCHLIST_LIST_ID || l.category === "watchlist";
  const libs = state.libraries || [];
  const rule = (state.rules && state.rules[l.id]) || {
    list_id: l.id, enabled: false, custom_title: "", description: "",
    library_ids: libs.map(x => x.id), sort_order: "mdblist_default", hide_when_empty: false, max_items: 0,
    automate_enabled: false, automate_configured: false, automate_id: 0, automate_daily_limit: 3, automate_delete_watched: false
  };
  const autoEnabled = Boolean(rule.automate_enabled);
  const autoConfigured = Boolean(rule.automate_configured);
  const autoId = Number(rule.automate_id || 0);
  const autoActiveCount = getAutomateActiveCount();
  const autoMaxLists = getAutomateMaxLists();
  const autoCapReached = autoActiveCount >= autoMaxLists;
  const autoDisabledByCap = !autoEnabled && autoCapReached;
  const sortOrder = rule.sort_order || "mdblist_default";
  const mediaLabel = l.mediatype === "movie" ? t("mediaMovie") : (l.mediatype === "show" ? t("mediaShow") : t("mediaMixed"));
  const totalItems = rule.last_total_count || l.items || 0;
  const matchedItems = rule.last_matched_count || 0;
  const pct = totalItems > 0 ? Math.round((matchedItems / totalItems) * 100) : 0;
  const mdblistUrl = buildMDBListURL(l);
  const siloColUrl = buildSiloCollectionsURL(rule.silo_collection_id);
  const isCardSyncing = syncingListIds.has(l.id) || (state.job && state.job.running && state.job.kind === "sync");

  const customDesc = sanitizeRuleDesc(rule.description);
  const upstreamDesc = normalizeDesc(l.description || "");
  const descPlaceholder = upstreamDesc || t("customDescPlaceholder");

  const safeListName = escapeHtml(isWatchlist ? t("badgeWatchlist") : l.name);
  const safeCustomTitle = escapeHtml(rule.custom_title || "");
  const safeDesc = escapeHtml(l.description || t("noDescription"));
  const safeCreator = (l.category === "liked" && l.user_name) ? `${escapeHtml(t("byUser", { user: l.user_name }))} · ` : "";
  const safeStatus = rule.last_status ? ` · ${escapeHtml(t("status"))}: ${escapeHtml(rule.last_status)}` : "";
  const safeCategoryBadge = isWatchlist
    ? escapeHtml(t("badgeWatchlist").toUpperCase())
    : (l.category === "official"
      ? escapeHtml(t("badgeOfficial"))
      : escapeHtml((l.category !== "own" ? l.category : l.type).toUpperCase()));
  const likesNum = Number(l.likes || 0);
  const likesLabel = likesNum > 0 ? t("likedByCount", { count: likesNum.toLocaleString(currentLang) }) : "";
  const likesBadge = likesNum > 0
    ? `<span class="badge likes" title="${escapeHtml(likesLabel)}" aria-label="${escapeHtml(likesLabel)}">👍 ${likesNum.toLocaleString(currentLang)}</span>`
    : "";

  const allSelected = (rule.library_ids || []).length === 0 || (rule.library_ids || []).length === libs.length;
  const menuRows = libs.map(lib => {
    const isChecked = (rule.library_ids || []).includes(lib.id);
    const libTag = lib.type === "movies" ? t("libMovieTag") : t("libTvTag");
    return `
      <div class="lib-opt" onclick="toggleLib(event, ${Number(l.id)}, '${escapeHtml(lib.id)}')">
        <span class="chk">${isChecked ? "✓" : ""}</span>
        <span>${escapeHtml(lib.name)} (${escapeHtml(libTag)})</span>
      </div>
    `;
  }).join("");

  const metaActions = [];
  if (!rule.enabled && rule.silo_collection_id) {
    metaActions.push(`<span>${escapeHtml(t("keptInSiloNotice"))}</span>`);
    metaActions.push(`<button type="button" class="link-btn danger" onclick="openConfirmDelete(${Number(l.id)})">${escapeHtml(t("deleteFromSilo"))}</button>`);
  }
  if (l.category === "liked" || l.category === "official") {
    metaActions.push(`<button type="button" class="link-btn danger" onclick="unlikeListFromCard(event, ${Number(l.id)})">${escapeHtml(t("unlikeBtn"))}</button>`);
  }
  const keptNotice = metaActions.length > 0 ? `<div class="meta-actions">${metaActions.join("")}</div>` : "";

  let statusBadge = "";
  if (rule.enabled) {
    if (rule.last_sync_at || rule.silo_collection_id) {
      statusBadge = `<span id="listStatusBadge-${Number(l.id)}" class="badge matched">✓ ${escapeHtml(t("matchedRatio", { matched: matchedItems, total: totalItems, pct }))}</span>`;
    } else {
      statusBadge = `<span id="listStatusBadge-${Number(l.id)}" class="badge">${escapeHtml(t("awaitingFirstSync"))}</span>`;
    }
  }

  let automateBadge = "";
  if (autoEnabled) {
    const idLabel = autoId > 0 ? `#${autoId}` : "#—";
    if (autoConfigured) {
      automateBadge = `<span class="badge automate-active">${escapeHtml(t("automateActiveBadge", { id: idLabel }))}</span>`;
    } else {
      automateBadge = `<span class="badge automate-pending">${escapeHtml(t("automatePendingBadge", { id: idLabel }))}</span> <button type="button" class="link-btn automate-config-link" onclick="openAutomateForList(${Number(l.id)})">${escapeHtml(t("automateConfigureLink"))}</button>`;
    }
  }

  return `
    <div id="listCard-${Number(l.id)}" data-list-id="${Number(l.id)}" class="card list-card ${isWatchlist ? "pinned-watchlist " : ""}${rule.enabled ? "enabled" : ""} ${rule.deleted_in_silo ? "warn-border" : ""}">
      <div class="list-top">
        <div class="list-top-main">
          <div id="listCoverflow-${Number(l.id)}" data-posters="${escapeHtml(JSON.stringify(l.preview_posters || []))}">${renderCoverflow(l.preview_posters)}</div>
          <div class="list-top-info">
            <div class="list-title-row">
              <span class="list-name">${safeListName}</span>
              ${isWatchlist ? `<span class="badge pinned">🔒 ${escapeHtml(t("badgePinned"))}</span>` : ""}
              <a class="ext-link" href="${escapeHtml(mdblistUrl)}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("openOnMdblist"))}</a>
              ${siloColUrl ? `<a class="ext-link" href="${escapeHtml(siloColUrl)}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("openInSilo"))}</a>` : ""}
              <span class="badge ${l.private ? "private" : "public"}">${escapeHtml(l.private ? t("badgePrivate") : t("badgePublicUnlisted"))}</span>
              <span class="badge type">${safeCategoryBadge}</span>
              <span class="badge">${escapeHtml(mediaLabel)} · ${Number(l.items) || 0} ${escapeHtml(t("items"))}</span>
              ${likesBadge}
              ${statusBadge}
              ${automateBadge}
              ${rule.deleted_in_silo ? `<span class="badge deleted-warn"><span>${escapeHtml(t("deletedInSiloWarn"))}</span><button type="button" class="badge-dismiss" title="OK" onclick="dismissDeletedWarn(event, ${Number(l.id)})">×</button></span>` : ""}
            </div>
            <div class="meta-line">${safeCreator}${safeDesc}${safeStatus}</div>
            ${keptNotice}
          </div>
        </div>
        <div class="list-top-right">
          <div class="list-card-actions">
            ${rule.enabled ? `<button id="syncNowBtn-${Number(l.id)}" class="sm" ${isCardSyncing ? "disabled" : ""} onclick="syncNow(${Number(l.id)})">${isCardSyncing ? `${spinnerHTML()} ` : ""}${escapeHtml(t("syncNow"))}</button>` : ""}
            <div class="list-automate-ctl ${autoDisabledByCap ? "capped" : ""}" title="${escapeHtml(autoDisabledByCap ? t("automateSlotsUsed", { used: autoActiveCount, max: autoMaxLists }) : t("automateToggleTitle"))}">
              <span class="list-ctl-label">${escapeHtml(t("automateToggleLabel"))}</span>
              <button type="button" role="switch" aria-checked="${autoEnabled}" class="silo-switch sm automate-switch ${autoEnabled ? "on" : ""}" ${autoDisabledByCap ? "disabled" : ""} onclick="toggleAutomate(${Number(l.id)})"></button>
            </div>
            <button type="button" role="switch" aria-checked="${Boolean(rule.enabled)}" class="silo-switch ${rule.enabled ? "on" : ""}" onclick="toggleEnable(${Number(l.id)})"></button>
          </div>
          ${autoDisabledByCap ? `<div class="automate-cap-hint">${escapeHtml(t("automateSlotsUsed", { used: autoActiveCount, max: autoMaxLists }))}</div>` : ""}
          ${rule.enabled ? `
          <div class="list-sort-box">
            <label class="list-sort-label" for="sortOrderSelect-${Number(l.id)}">${escapeHtml(t("sortOrderLabel"))}</label>
            <select id="sortOrderSelect-${Number(l.id)}" class="list-sort-select" onchange="onSortOrderChange(${Number(l.id)}, this.value)">
              ${renderSortOrderOptions(sortOrder)}
            </select>
          </div>` : ""}
        </div>
      </div>
      ${rule.enabled ? (() => {
        const posterEnabled = isPosterEnabled(rule);
        const posterAutoTitle = isPosterAutoTitle(rule);
        const posterUseDefault = isPosterUseDefault(rule);
        const posterPreviewSrc = getCardPosterSrc(Number(l.id), rule);
        return `
        <div class="rule-panel">
          <div class="field-stack">
            <div class="field">
              <label>${escapeHtml(t("customNameLabel"))}</label>
              <input type="text" class="full-width" value="${safeCustomTitle}" placeholder="${safeListName}" onchange="updateField(${Number(l.id)}, 'custom_title', this.value)" />
            </div>
            <div class="field">
              <label for="descInput-${Number(l.id)}">${escapeHtml(t("customDescLabel"))}</label>
              <textarea id="descInput-${Number(l.id)}" class="desc-textarea" rows="3" placeholder="${escapeHtml(descPlaceholder)}" onchange="updateDescription(${Number(l.id)}, this.value)">${escapeHtml(customDesc)}</textarea>
            </div>
          </div>

          <div class="poster-card-panel">
            <div id="posterThumbWrap-${Number(l.id)}" class="poster-card-thumb-wrap${posterEnabled ? "" : " disabled"}">
              <img id="posterCardImg-${Number(l.id)}" src="${posterPreviewSrc}" alt="" loading="lazy" />
            </div>
            <div class="poster-card-controls">
              <button type="button" class="primary edit-poster-btn" onclick="openPosterModal(${Number(l.id)})">${escapeHtml(t("editPosterBtn"))}</button>
              <div class="toggles">
                <label><input type="checkbox" ${posterEnabled ? "checked" : ""} onchange="togglePosterCheck(${Number(l.id)}, 'poster_enabled', this.checked)" /> ${escapeHtml(t("genPosterChk"))}</label>
                <label><input type="checkbox" ${posterAutoTitle ? "checked" : ""} onchange="togglePosterCheck(${Number(l.id)}, 'poster_auto_title', this.checked)" /> ${escapeHtml(t("autoPosterTitleChk"))}</label>
                <label><input type="checkbox" ${posterUseDefault ? "checked" : ""} onchange="togglePosterCheck(${Number(l.id)}, 'poster_use_default', this.checked)" /> ${escapeHtml(t("useDefaultTemplateChk"))}</label>
              </div>
            </div>
          </div>

          <div class="rule-right-col">
            <div class="field">
              <label>${escapeHtml(t("matchLibsLabel"))}</label>
              <div class="lib-dropdown" onclick="event.stopPropagation()">
                <button type="button" class="lib-trigger" onclick="toggleLibMenu(${Number(l.id)})">
                  <span id="libSummary-${Number(l.id)}">${escapeHtml(getLibSummary(rule))}</span>
                  <span class="dropdown-caret">▾</span>
                </button>
                <div id="libMenu-${Number(l.id)}" class="lib-menu">
                  <div class="lib-opt" onclick="selectAllLibs(event, ${Number(l.id)})">
                    <span class="chk">${allSelected ? "✓" : ""}</span>
                    <span>${escapeHtml(t("allLibraries"))}</span>
                  </div>
                  <div class="lib-sep"></div>
                  ${menuRows}
                </div>
              </div>
            </div>
            <div class="field">
              <div class="toggles">
                <label><input type="checkbox" ${rule.hide_when_empty ? "checked" : ""} onchange="updateField(${Number(l.id)}, 'hide_when_empty', this.checked)" /> ${escapeHtml(t("hideWhenEmpty"))}</label>
              </div>
            </div>
          </div>
        </div>
      `; })() : ""}
    </div>
  `;
}

function simpleHashStr(str) {
  let h = 2166136261;
  for (let i = 0; i < str.length; i++) {
    h ^= str.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return (h >>> 0).toString(36);
}

function getCardPosterSrc(listId, rule) {
  const bump = cardPosterVersion.get(listId) || 0;
  const r = rule || getRule(listId);
  const ms = getMasterPosterSettings();
  const key = JSON.stringify({
    bump,
    g: globalPosterEpoch,
    h: r.last_poster_hash || "",
    en: r.enabled !== false,
    pe: isPosterEnabled(r),
    pa: isPosterAutoTitle(r),
    pt: r.poster_text || "",
    ct: r.custom_title || "",
    ud: isPosterUseDefault(r),
    pc: r.poster_use_default === false ? (r.poster_custom || null) : ms.default_config,
    tid: r.poster_use_default === false ? (r.poster_template_id || "") : ms.default_template_id,
    aa: r.poster_auto_artwork_url || "",
    ase: state.auto_sync_on_event !== false
  });
  return `api/poster/preview?list_id=${Number(listId)}&v=${encodeURIComponent(simpleHashStr(key))}`;
}

function preloadAndSwapCardPoster(listId, nextSrc) {
  const img = document.getElementById(`posterCardImg-${listId}`);
  if (!img) return;
  if (img.getAttribute("src") === nextSrc) return;
  const probe = new Image();
  probe.onload = () => {
    const live = document.getElementById(`posterCardImg-${listId}`);
    if (live) live.src = nextSrc;
  };
  probe.src = nextSrc;
}

function patchAllActiveCardPosters() {
  const rules = state.rules || {};
  for (const l of (state.lists || [])) {
    const r = rules[l.id];
    if (!r || !r.enabled) continue;
    const thumbWrap = document.getElementById(`posterThumbWrap-${l.id}`);
    if (thumbWrap) thumbWrap.classList.toggle("disabled", !isPosterEnabled(r));
    preloadAndSwapCardPoster(l.id, getCardPosterSrc(l.id, r));
  }
}

function captureCardLayoutSnapshot() {
  const snap = new Map();
  const rules = state.rules || {};
  for (const l of (state.lists || [])) {
    snap.set(l.id, Boolean(rules[l.id] && rules[l.id].enabled));
  }
  return snap;
}

function shouldFullRenderAfterSync(prevSnap) {
  const lists = state.lists || [];
  if (prevSnap.size !== lists.length) return true;
  const rules = state.rules || {};
  for (const l of lists) {
    if (!prevSnap.has(l.id)) return true;
    if (prevSnap.get(l.id) !== Boolean(rules[l.id] && rules[l.id].enabled)) return true;
  }
  return false;
}

function patchVisibleCardsFromState() {
  const rules = state.rules || {};
  for (const l of (state.lists || [])) {
    const card = document.getElementById(`listCard-${l.id}`);
    if (!card) continue;
    const rule = rules[l.id] || getRule(l.id);
    card.classList.toggle("warn-border", Boolean(rule.deleted_in_silo));

    const badge = document.getElementById(`listStatusBadge-${l.id}`);
    if (badge && rule.enabled) {
      const matchedItems = rule.last_matched_count || 0;
      const totalItems = Number(l.items) || rule.last_total_count || 0;
      const pct = totalItems > 0 ? Math.round((matchedItems * 100) / totalItems) : 0;
      if (rule.last_sync_at || rule.silo_collection_id) {
        badge.className = "badge matched";
        badge.textContent = `✓ ${t("matchedRatio", { matched: matchedItems, total: totalItems, pct })}`;
      } else {
        badge.className = "badge";
        badge.textContent = t("awaitingFirstSync");
      }
    }

    const syncBtn = document.getElementById(`syncNowBtn-${l.id}`);
    if (syncBtn) {
      const isCardSyncing = syncingListIds.has(l.id);
      syncBtn.disabled = isCardSyncing;
      syncBtn.innerHTML = `${isCardSyncing ? `${spinnerHTML()} ` : ""}${escapeHtml(t("syncNow"))}`;
    }

    const thumbWrap = document.getElementById(`posterThumbWrap-${l.id}`);
    if (thumbWrap) {
      thumbWrap.classList.toggle("disabled", !isPosterEnabled(rule));
    }
    const cfWrap = document.getElementById(`listCoverflow-${l.id}`);
    if (cfWrap) {
      const nextPostersKey = JSON.stringify(l.preview_posters || []);
      if (cfWrap.getAttribute("data-posters") !== nextPostersKey) {
        cfWrap.setAttribute("data-posters", nextPostersKey);
        cfWrap.innerHTML = renderCoverflow(l.preview_posters);
      }
    }
    const sortSel = document.getElementById(`sortOrderSelect-${l.id}`);
    if (sortSel && document.activeElement !== sortSel) {
      sortSel.value = rule.sort_order || "mdblist_default";
    }
    if (rule.enabled) {
      preloadAndSwapCardPoster(l.id, getCardPosterSrc(l.id, rule));
    }
  }
}

function render() {
  const q = document.getElementById("searchInput").value.toLowerCase();
  const priv = document.getElementById("privacyFilter").value;
  const statusF = document.getElementById("statusFilter").value || "all";
  const lists = state.lists || [];
  const rules = state.rules || {};

  const watchlist = lists.find(l => l.id === WATCHLIST_LIST_ID || l.category === "watchlist");
  const regularLists = lists.filter(l => l.id !== WATCHLIST_LIST_ID && l.category !== "watchlist");

  const filtered = regularLists.filter(l => {
    const isEnabled = !!(rules[l.id] && rules[l.id].enabled);
    if (statusF === "active" && !isEnabled) return false;
    if (statusF === "inactive" && isEnabled) return false;
    if (activeTab === "liked" && l.category !== "liked") return false;
    if (activeTab === "external" && l.category !== "external") return false;
    if (["dynamic", "ai", "static", "feed"].includes(activeTab) && (l.category !== "own" || l.type !== activeTab)) return false;
    if (priv === "private" && !l.private) return false;
    if (priv === "public" && l.private) return false;
    if (q && !(l.name || "").toLowerCase().includes(q)) return false;
    return true;
  });

  const container = document.getElementById("listsContainer");
  const sorted = filtered.slice().sort((a, b) => {
    const aTop = initialActiveOrder.has(a.id) ? 0 : 1;
    const bTop = initialActiveOrder.has(b.id) ? 0 : 1;
    return aTop - bTop;
  });

  const cardsHtml = [];
  if (watchlist) {
    cardsHtml.push(renderCard(watchlist));
  }
  if (sorted.length > 0) {
    cardsHtml.push(sorted.map(l => renderCard(l)).join(""));
  } else {
    cardsHtml.push(`<div class="card list-card muted-empty-row">${t("emptyFilter")}</div>`);
  }

  container.innerHTML = cardsHtml.join("");
}

function closeAllDropdowns(event) {
  document.querySelectorAll(".lib-menu.open").forEach(el => el.classList.remove("open"));
  if (event && event.target) {
    if (!event.target.isConnected) return;
    const emPop = document.getElementById("emojiPickerPopover");
    if (emPop && !emPop.contains(event.target) && !event.target.closest(".emoji-trigger-btn")) {
      closeEmojiPickerPopover();
    }
    if (!event.target.closest("#discoverSection") && !event.target.closest("#discoverPopover")) {
      closeDiscoverPopover();
    }
    if (!event.target.closest(".artwork-search-wrap")) {
      closeAllArtworkSearchPopovers();
    }
  } else {
    closeEmojiPickerPopover();
    closeAllArtworkSearchPopovers();
  }
}

document.addEventListener("keydown", ev => {
  if (ev.key === "Escape") {
    const mPop = document.getElementById("masterTmdbSearchPopover");
    const sPop = document.getElementById("studioTmdbSearchPopover");
    if ((mPop && !mPop.classList.contains("hidden")) || (sPop && !sPop.classList.contains("hidden"))) {
      closeAllArtworkSearchPopovers();
      return;
    }
    const emPop = document.getElementById("emojiPickerPopover");
    if (emPop && !emPop.classList.contains("hidden")) {
      closeEmojiPickerPopover();
      return;
    }
    closeDiscoverPopover();
    closeMasterSettingsModal();
    closePosterModal();
    hideDescTooltip();
    hideAchTooltip();
  }
});

window.addEventListener("scroll", () => {
  hideDescTooltip();
  hideAchTooltip();
}, { passive: true });

function toggleLibMenu(listId) {
  const target = document.getElementById(`libMenu-${listId}`);
  const wasOpen = target && target.classList.contains("open");
  closeAllDropdowns();
  if (target && !wasOpen) target.classList.add("open");
}

function saveRule(rule, opts = {}) {
  if (!state.rules) state.rules = {};
  state.rules[rule.list_id] = rule;
  renderStatusFilter();
  renderKPIs();
  if (!opts.skipRender) {
    render();
  }
  const snapshot = JSON.parse(JSON.stringify(rule));
  const prevQ = listSaveQueues.get(rule.list_id) || Promise.resolve();
  const nextP = prevQ.catch(() => {}).then(() => apiFetch("api/rules", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(snapshot)
  }));
  listSaveQueues.set(rule.list_id, nextP);
  pendingSaves.set(rule.list_id, nextP);
  return nextP;
}

function getRule(listId) {
  return (state.rules && state.rules[listId]) || {
    list_id: listId, enabled: false, custom_title: "", description: "",
    library_ids: (state.libraries || []).map(x => x.id), sort_order: "mdblist_default", hide_when_empty: false, max_items: 0
  };
}

async function onSortOrderChange(listId, nextOrder) {
  const r = getRule(listId);
  r.sort_order = nextOrder || "mdblist_default";
  await saveRule(r, { skipRender: true });
  try {
    const res = await apiFetch(`api/lists/preview-posters?list_id=${Number(listId)}&sort_order=${encodeURIComponent(r.sort_order)}`, {
      method: "POST"
    });
    if (res.ok) {
      const data = await res.json();
      if (Array.isArray(data.preview_posters)) {
        const listItem = (state.lists || []).find(x => x.id === listId);
        if (listItem) listItem.preview_posters = data.preview_posters;
        const cfWrap = document.getElementById(`listCoverflow-${listId}`);
        if (cfWrap) {
          cfWrap.setAttribute("data-posters", JSON.stringify(data.preview_posters));
          cfWrap.innerHTML = renderCoverflow(data.preview_posters);
        }
      }
    }
  } catch (_) {}
  if (r.enabled) {
    await syncNow(listId);
  }
}

async function toggleEnable(listId) {
  const r = getRule(listId);
  r.enabled = !r.enabled;
  if (r.enabled) {
    r.deleted_in_silo = false;
  }
  await saveRule(r);
  if (r.enabled) {
    await syncNow(listId);
  }
}

async function toggleAutomate(listId) {
  const r = getRule(listId);
  const next = !r.automate_enabled;
  if (next && getAutomateActiveCount() >= getAutomateMaxLists()) {
    setActionStatus(t("automateSlotsUsed", { used: getAutomateActiveCount(), max: getAutomateMaxLists() }), "err", false);
    return;
  }
  r.automate_enabled = next;
  try {
    const res = await saveRule(r, { skipRender: true });
    if (res && !res.ok) {
      throw new Error(await res.text());
    }
    await loadState(false);
    renderKPIs();
    render();
  } catch (e) {
    r.automate_enabled = !next;
    render();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function openAutomateForList(listId) {
  activeAutomateSubTab = "lists";
  highlightedAutomateListId = Number(listId);
  openMasterSettingsModal("automate");
}

let ruleSyncTimers = new Map();
function scheduleRuleSync(listId) {
  const r = getRule(listId);
  if (!r.enabled) return;
  if (ruleSyncTimers.has(listId)) clearTimeout(ruleSyncTimers.get(listId));
  ruleSyncTimers.set(listId, setTimeout(() => {
    ruleSyncTimers.delete(listId);
    syncNow(listId);
  }, 800));
}

function dismissDeletedWarn(ev, listId) {
  ev.stopPropagation();
  const r = getRule(listId);
  r.deleted_in_silo = false;
  saveRule(r);
}

function updateField(listId, key, val) {
  const r = getRule(listId);
  r[key] = val;
  if (key === "custom_title") {
    cardPosterVersion.set(listId, (cardPosterVersion.get(listId) || 0) + 1);
  }
  const p = saveRule(r, { skipRender: true });
  if (key === "custom_title") {
    const nextSrc = getCardPosterSrc(listId, r);
    p.then(() => {
      cardPosterVersion.set(listId, (cardPosterVersion.get(listId) || 0) + 1);
      preloadAndSwapCardPoster(listId, getCardPosterSrc(listId, r));
    }).catch(() => {});
    preloadAndSwapCardPoster(listId, nextSrc);
  }
  scheduleRuleSync(listId);
}

const MAX_USER_TEMPLATES = 10;
const MAX_EMOJI_LAYERS = 10;
const UNSAVED_TEMPLATE_ID = "__unsaved__";

function normalizeClientEmojiLayers(layers) {
  if (!Array.isArray(layers)) return [];
  const out = [];
  const seen = new Set();
  for (let i = 0; i < layers.length && out.length < MAX_EMOJI_LAYERS; i++) {
    const l = layers[i];
    if (!l || typeof l.emoji !== "string" || !l.emoji.trim()) continue;
    const emoji = l.emoji.trim();
    let id = typeof l.id === "string" ? l.id.trim() : "";
    if (!id || seen.has(id)) {
      id = `emj-${i + 1}-${Math.random().toString(36).slice(2, 6)}`;
    }
    seen.add(id);
    const xRaw = Number(l.x);
    const yRaw = Number(l.y);
    const scaleRaw = Number(l.scale);
    const rotRaw = Number(l.rotation);
    out.push({
      id,
      emoji,
      x: Number.isFinite(xRaw) ? Math.round(Math.max(-0.45, Math.min(1.45, xRaw)) * 10000) / 10000 : 0.5,
      y: Number.isFinite(yRaw) ? Math.round(Math.max(-0.45, Math.min(1.45, yRaw)) * 10000) / 10000 : 0.24,
      scale: Number.isFinite(scaleRaw) && scaleRaw > 0 ? Math.round(Math.max(0.25, Math.min(3.0, scaleRaw)) * 1000) / 1000 : 1.0,
      rotation: Number.isFinite(rotRaw) ? Math.round(Math.max(-180, Math.min(180, rotRaw)) * 10) / 10 : 0,
      above_text: l.above_text !== false
    });
  }
  return out;
}

function getDefaultPosterConfig() {
  return {
    font_family: "bebas",
    text_color: "#FFFFFF",
    uppercase: true,
    align: "fit",
    auto_fit_lines: true,
    text_scale: 1.2,
    min_font_size: 48,
    letter_spacing: 2,
    auto_line_break: true,
    background_type: "artwork",
    artwork_url: "",
    blur_amount: 0.45,
    overlay_top_color: "#111318",
    overlay_top_opacity: 1.0,
    overlay_bottom_opacity: 0.20,
    primary_color: "#0F172A",
    secondary_color: "#1E3A5F",
    gradient_style: "linear",
    gradient_angle: 180,
    vignette: 0.28,
    emblem_opacity: 1.0,
    show_emblem: true,
    show_status_dot: true,
    emoji_layers: []
  };
}

function normalizeClientPosterConfig(cfg) {
  const d = getDefaultPosterConfig();
  const c = cfg || {};
  const scale = Number(c.text_scale);
  const minFont = Number(c.min_font_size);
  const spacing = Number(c.letter_spacing);
  const blurAmt = Number(c.blur_amount);
  const topOp = c.overlay_top_opacity;
  const botOp = c.overlay_bottom_opacity;
  const angle = Number(c.gradient_angle);
  const vig = Number(c.vignette);
  const embOp = Number(c.emblem_opacity);
  const align = ["fit", "left", "center", "right"].includes(c.align) ? c.align : d.align;
  return {
    font_family: (c.font_family || d.font_family).trim().toLowerCase(),
    text_color: c.text_color || d.text_color,
    uppercase: c.uppercase !== false,
    align,
    auto_fit_lines: typeof c.auto_fit_lines === "boolean" ? c.auto_fit_lines : align === "fit",
    text_scale: Number.isFinite(scale) && scale > 0 ? Math.max(0.5, Math.min(2.5, scale)) : d.text_scale,
    min_font_size: Number.isFinite(minFont) && minFont > 0 ? Math.max(24, Math.min(110, Math.round(minFont))) : d.min_font_size,
    letter_spacing: Number.isFinite(spacing) ? Math.max(-6, Math.min(32, spacing)) : d.letter_spacing,
    auto_line_break: c.auto_line_break !== false,
    background_type: ["artwork", "gradient"].includes(c.background_type) ? c.background_type : d.background_type,
    artwork_url: (c.artwork_url || "").trim(),
    blur_amount: c.blur_amount != null && c.blur_amount !== "" && Number.isFinite(blurAmt) && blurAmt >= 0 ? Math.max(0, Math.min(0.90, blurAmt)) : d.blur_amount,
    overlay_top_color: c.overlay_top_color || d.overlay_top_color,
    overlay_top_opacity: typeof topOp === "number" && Number.isFinite(topOp) ? Math.max(0, Math.min(1, topOp)) : d.overlay_top_opacity,
    overlay_bottom_opacity: typeof botOp === "number" && Number.isFinite(botOp) ? Math.max(0, Math.min(1, botOp)) : d.overlay_bottom_opacity,
    primary_color: c.primary_color || d.primary_color,
    secondary_color: c.secondary_color || d.secondary_color,
    gradient_style: ["linear", "radial", "solid"].includes(c.gradient_style) ? c.gradient_style : d.gradient_style,
    gradient_angle: Number.isFinite(angle) ? Math.max(0, Math.min(360, Math.round(angle))) : d.gradient_angle,
    vignette: Number.isFinite(vig) ? Math.max(0, Math.min(1, vig)) : d.vignette,
    emblem_opacity: c.emblem_opacity != null && Number.isFinite(embOp) ? Math.max(0.10, Math.min(1.0, embOp)) : d.emblem_opacity,
    show_emblem: c.show_emblem !== false,
    show_status_dot: c.show_status_dot !== false,
    emoji_layers: normalizeClientEmojiLayers(c.emoji_layers)
  };
}

function getMasterPosterSettings() {
  const ms = state.poster_settings || {};
  return {
    schema_version: ms.schema_version || 2,
    enabled_by_default: ms.enabled_by_default !== false,
    default_template_id: ms.default_template_id || "nexus-standard",
    default_config: normalizeClientPosterConfig(ms.default_config),
    templates: Array.isArray(ms.templates) ? ms.templates.slice(0, 10).map(tpl => ({
      id: tpl.id,
      name: tpl.name,
      built_in: Boolean(tpl.built_in),
      config: normalizeClientPosterConfig(tpl.config)
    })) : []
  };
}

function getAllPosterTemplates() {
  const seen = new Set();
  const list = [];
  const builtins = Array.isArray(state.builtin_poster_templates) ? state.builtin_poster_templates : [];
  for (const tpl of builtins) {
    if (!tpl || !tpl.id || seen.has(tpl.id)) continue;
    seen.add(tpl.id);
    list.push({ id: tpl.id, name: tpl.name, built_in: true, config: normalizeClientPosterConfig(tpl.config) });
  }
  const ms = getMasterPosterSettings();
  for (const tpl of ms.templates) {
    if (!tpl || !tpl.id || seen.has(tpl.id)) continue;
    seen.add(tpl.id);
    list.push({ id: tpl.id, name: tpl.name, built_in: Boolean(tpl.built_in), config: normalizeClientPosterConfig(tpl.config) });
  }
  if (list.length === 0) {
    list.push({ id: "nexus-standard", name: "Nexus Standard", built_in: true, config: getDefaultPosterConfig() });
  }
  return list;
}

function getPosterFonts() {
  if (Array.isArray(state.poster_fonts) && state.poster_fonts.length > 0) {
    return state.poster_fonts;
  }
  return [
    { id: "bebas", label: "Bebas Neue", style: "Cinema Display", category: "Cinema & Display" },
    { id: "anton", label: "Anton", style: "Impact Poster", category: "Cinema & Display" },
    { id: "oswald", label: "Oswald", style: "Condensed Display", category: "Cinema & Display" },
    { id: "montserrat", label: "Montserrat", style: "Geometric Sans", category: "Sans-Serif" }
  ];
}

function getPosterEmojis() {
  if (Array.isArray(state.poster_emojis) && state.poster_emojis.length > 0) {
    return state.poster_emojis;
  }
  return [
    { code: "1f3ac", emoji: "🎬", label: "Clapper", category: "Cinema" },
    { code: "1f525", emoji: "🔥", label: "Fire", category: "Mood" },
    { code: "2b50", emoji: "⭐", label: "Star", category: "Awards" },
    { code: "1f52a", emoji: "🔪", label: "Knife", category: "Genre" },
    { code: "1f1e9-1f1f0", emoji: "🇩🇰", label: "Denmark", category: "Flags" }
  ];
}

function stripEmojiVariations(s) {
  return String(s || "").replace(/[\uFE0E\uFE0F]/g, "").trim();
}

function getEmojiIconURL(emoji, code) {
  const list = getPosterEmojis();
  const normCode = String(code || "").trim().toLowerCase();
  const normEmoji = stripEmojiVariations(emoji);
  for (const em of list) {
    if (!em || !em.data_url) continue;
    if (normCode && String(em.code || "").toLowerCase() === normCode) {
      return em.data_url;
    }
    if (normEmoji && stripEmojiVariations(em.emoji) === normEmoji) {
      return em.data_url;
    }
  }
  if (code) return `api/poster/emoji?code=${encodeURIComponent(code)}`;
  return `api/poster/emoji?emoji=${encodeURIComponent(emoji)}`;
}

function isPosterEnabled(rule) {
  if (rule && typeof rule.poster_enabled === "boolean") return rule.poster_enabled;
  return getMasterPosterSettings().enabled_by_default;
}

function isPosterAutoTitle(rule) {
  return !rule || rule.poster_auto_title !== false;
}

function isPosterUseDefault(rule) {
  return !rule || rule.poster_use_default !== false;
}

function getEffectiveRuleTitle(listId, rule) {
  const custom = rule && typeof rule.custom_title === "string" ? rule.custom_title.trim() : "";
  if (custom) return custom;
  const meta = (state.lists || []).find(x => x.id === listId);
  return meta && meta.name ? meta.name : `List ${listId}`;
}

function refreshLibDropdownDOM(listId, rule) {
  const sumEl = document.getElementById(`libSummary-${listId}`);
  if (sumEl) sumEl.textContent = getLibSummary(rule);
  const menu = document.getElementById(`libMenu-${listId}`);
  if (!menu) return;
  const libs = state.libraries || [];
  const selectedIds = new Set(rule.library_ids || []);
  const allSelected = libs.length > 0 && libs.every(lb => selectedIds.has(lb.id));
  const opts = menu.querySelectorAll(".lib-opt");
  if (opts[0]) {
    const chk = opts[0].querySelector(".chk");
    if (chk) chk.textContent = allSelected ? "✓" : "";
  }
  libs.forEach((lb, idx) => {
    const optEl = opts[idx + 1];
    if (!optEl) return;
    const chk = optEl.querySelector(".chk");
    if (chk) chk.textContent = selectedIds.has(lb.id) ? "✓" : "";
  });
}

function togglePosterCheck(listId, field, checked) {
  const r = getRule(listId);
  if (field === "poster_enabled") {
    r.poster_enabled = checked;
  } else if (field === "poster_auto_title") {
    r.poster_auto_title = checked;
    if (!checked && !(r.poster_text || "").trim()) {
      r.poster_text = getEffectiveRuleTitle(listId, r);
    }
  } else if (field === "poster_use_default") {
    r.poster_use_default = checked;
    if (!checked && !r.poster_custom) {
      r.poster_custom = normalizeClientPosterConfig(getMasterPosterSettings().default_config);
    }
  }

  // Instant 0ms local visual feedback without full-page DOM teardown.
  const thumbWrap = document.getElementById(`posterThumbWrap-${listId}`);
  if (thumbWrap) {
    thumbWrap.classList.toggle("disabled", !isPosterEnabled(r));
  }
  cardPosterVersion.set(listId, (cardPosterVersion.get(listId) || 0) + 1);
  const p = saveRule(r, { skipRender: true });
  p.then(() => {
    cardPosterVersion.set(listId, (cardPosterVersion.get(listId) || 0) + 1);
    preloadAndSwapCardPoster(listId, getCardPosterSrc(listId, r));
  }).catch(() => {});
  scheduleRuleSync(listId);
}

function updateDescription(listId, val) {
  const r = getRule(listId);
  r.description = sanitizeRuleDesc(val);
  saveRule(r, { skipRender: true });
  scheduleRuleSync(listId);
}

function selectAllLibs(ev, listId) {
  ev.stopPropagation();
  const r = getRule(listId);
  r.library_ids = (state.libraries || []).map(x => x.id);
  refreshLibDropdownDOM(listId, r);
  saveRule(r, { skipRender: true });
  scheduleRuleSync(listId);
}

function toggleLib(ev, listId, libId) {
  ev.stopPropagation();
  const r = getRule(listId);
  const set = new Set(r.library_ids || []);
  if (set.has(libId)) set.delete(libId); else set.add(libId);
  if (set.size > 0) {
    r.library_ids = Array.from(set);
    refreshLibDropdownDOM(listId, r);
    saveRule(r, { skipRender: true });
    scheduleRuleSync(listId);
  }
}

// --- Dark Silo Confirmation Dialog ---

function openConfirmDelete(listId) {
  pendingDeleteListId = listId;
  const meta = (state.lists || []).find(x => x.id === listId);
  const rule = (state.rules && state.rules[listId]) || {};
  const colName = (rule.custom_title || "").trim() || (meta ? meta.name : `#${listId}`);
  document.getElementById("confirmTitle").textContent = t("confirmDeleteTitle");
  document.getElementById("confirmBody").textContent = t("confirmDeleteBody", { name: colName });
  document.getElementById("confirmModal").classList.add("open");
}

function closeConfirmModal() {
  pendingDeleteListId = null;
  document.getElementById("confirmModal").classList.remove("open");
}

async function executeConfirmedDelete() {
  const listId = pendingDeleteListId;
  if (!listId) return;
  const okBtn = document.getElementById("btnConfirmOk");
  okBtn.disabled = true;
  try {
    const res = await apiFetch(`api/delete-collection?list_id=${listId}`, { method: "POST" });
    if (!res.ok) {
      setActionStatus(await res.text(), "err", false);
      return;
    }
    await loadState(false);
    renderKPIs();
    renderTabs();
    render();
    setActionStatus(`✓ ${t("deletedFromSilo")}`, "ok", false);
  } finally {
    okBtn.disabled = false;
    closeConfirmModal();
  }
}

async function refreshLists() {
  const btn = document.getElementById("btnRefresh");
  if (btn) btn.disabled = true;
  const res = await apiFetch("api/refresh", { method: "POST" });
  if (!res.ok) {
    if (btn) btn.disabled = false;
    setActionStatus(await res.text(), "err", false);
    return;
  }
  discoverTabCache.clear();
  discoverPosterRequestedIds.clear();
  discoverLoadedKey = "";
  state.job = { running: true, kind: "refresh" };
  applyJobUI();
  startJobPolling();
}

async function syncNow(listId) {
  const btn = document.getElementById("btnSyncAll");
  const btnRef = document.getElementById("btnRefresh");
  if (btn) btn.disabled = true;
  if (btnRef) btnRef.disabled = true;
  if (listId) {
    syncingListIds.add(listId);
    patchVisibleCardsFromState();
  }
  state.job = { running: true, kind: "sync", detail: "" };
  applyJobUI();
  if (pendingSaves.size > 0) {
    await Promise.allSettled(Array.from(pendingSaves.values()));
    pendingSaves.clear();
  }
  const res = await apiFetch("api/sync" + (listId ? `?list_id=${listId}` : ""), { method: "POST" });
  if (!res.ok) {
    if (listId) syncingListIds.delete(listId);
    state.job = { running: false };
    if (btn) btn.disabled = false;
    if (btnRef) btnRef.disabled = false;
    patchVisibleCardsFromState();
    applyJobUI();
    setActionStatus(await res.text(), "err", false);
    return;
  }
  startJobPolling();
}

// --- Embedded Release Notes Modal (English-only) ---

function formatChangelogInline(raw, depth = 0) {
  const s = String(raw || "");
  if (depth > 3) return escapeHtml(s);
  const re = /`([^`\n]+)`|\[([^\]\n]+)\]\((https?:\/\/[^)\s]+)\)|\*\*([^*\n]+)\*\*|(^|[^A-Za-z0-9_/#&])#(\d+)\b/g;
  let out = "";
  let lastIdx = 0;
  let m;
  while ((m = re.exec(s)) !== null) {
    if (m.index > lastIdx) {
      out += escapeHtml(s.slice(lastIdx, m.index));
    }
    if (m[1] !== undefined) {
      out += `<code>${escapeHtml(m[1])}</code>`;
    } else if (m[2] !== undefined && m[3] !== undefined) {
      out += `<a class="rn-link" href="${escapeHtml(m[3])}" target="_blank" rel="noopener noreferrer">${escapeHtml(m[2])}</a>`;
    } else if (m[4] !== undefined) {
      out += `<strong>${formatChangelogInline(m[4], depth + 1)}</strong>`;
    } else if (m[6] !== undefined) {
      const lead = m[5] || "";
      const num = m[6];
      out += `${escapeHtml(lead)}<a class="rn-link" href="https://github.com/spaceabovethetrees/nexus-silo-plugin/issues/${num}" target="_blank" rel="noopener noreferrer">#${num}</a>`;
    }
    lastIdx = re.lastIndex;
  }
  if (lastIdx < s.length) {
    out += escapeHtml(s.slice(lastIdx));
  }
  return out;
}

function parseChangelogSections(md) {
  const lines = String(md || "").replace(/\r\n/g, "\n").split("\n");
  const sections = [];
  let current = null;
  for (const line of lines) {
    const hm = line.match(/^##\s+\[([^\]]+)\](.*)$/);
    if (hm) {
      if (current) sections.push(current);
      current = { tag: hm[1].trim(), meta: hm[2].trim(), lines: [] };
      continue;
    }
    if (current) current.lines.push(line);
  }
  if (current) sections.push(current);

  return sections.filter(sec => {
    if (/^unreleased$/i.test(sec.tag)) {
      const cleanLines = sec.lines.join("\n").replace(/<!--[\s\S]*?-->/g, "").split("\n");
      return cleanLines.some(l => /^\s*[-*]\s+\S/.test(l));
    }
    return true;
  });
}

function renderReleaseNotes(md) {
  const sections = parseChangelogSections(md);
  if (sections.length === 0) {
    return `<div class="rn-empty">No release notes available.</div>`;
  }

  let firstReleasedAssigned = false;
  return sections.map(sec => {
    const isUnreleased = /^unreleased$/i.test(sec.tag);
    const metaClean = sec.meta.replace(/^\s*[-–—]\s*/, "").trim();
    const dateMatch = metaClean.match(/\b(\d{4}-\d{2}-\d{2})\b/);
    const dateStr = dateMatch ? dateMatch[1] : "";
    let label = metaClean.replace(/\b\d{4}-\d{2}-\d{2}\b/, "").replace(/^\s*[-–—]\s*/, "").trim();
    if (label.startsWith("(") && label.endsWith(")")) {
      label = label.slice(1, -1).trim();
    }

    const pills = [];
    if (isUnreleased) {
      pills.push(`<span class="rn-pill upcoming">Upcoming</span>`);
    } else {
      if (!firstReleasedAssigned) {
        pills.push(`<span class="rn-pill latest">Latest</span>`);
        firstReleasedAssigned = true;
      }
      if (label) {
        pills.push(`<span class="rn-pill">${escapeHtml(label)}</span>`);
      }
    }

    const bodyLines = sec.lines.join("\n").replace(/<!--[\s\S]*?-->/g, "").split("\n");
    const chunks = [];
    let inList = false;
    const closeList = () => {
      if (inList) {
        chunks.push("</ul>");
        inList = false;
      }
    };

    for (const rawLine of bodyLines) {
      const trimmed = rawLine.trim();
      if (!trimmed) {
        closeList();
        continue;
      }
      const subMatch = trimmed.match(/^###\s+(.+)$/);
      if (subMatch) {
        closeList();
        chunks.push(`<h4 class="rn-section-title">${escapeHtml(subMatch[1].trim())}</h4>`);
        continue;
      }
      const bulletMatch = trimmed.match(/^[-*]\s+(.+)$/);
      if (bulletMatch) {
        if (!inList) {
          chunks.push('<ul class="rn-list">');
          inList = true;
        }
        chunks.push(`<li>${formatChangelogInline(bulletMatch[1])}</li>`);
        continue;
      }
      closeList();
      chunks.push(`<p class="rn-overview">${formatChangelogInline(trimmed)}</p>`);
    }
    closeList();

    const verLabel = isUnreleased ? "Unreleased" : `v${sec.tag.replace(/^v/i, "")}`;
    return `
      <section class="rn-release">
        <div class="rn-release-head">
          <span class="rn-release-ver">${escapeHtml(verLabel)}</span>
          ${pills.join("")}
          ${dateStr ? `<span class="rn-release-date">${escapeHtml(dateStr)}</span>` : ""}
        </div>
        ${chunks.join("")}
      </section>
    `;
  }).join("");
}

let whatsNewLoadedVersion = "";

async function loadWhatsNewSection() {
  const bodyEl = document.getElementById("whatsNewBody");
  const badgeEl = document.getElementById("whatsNewVersionBadge");
  if (!bodyEl) return;

  const activeVer = state.plugin_version ? `v${String(state.plugin_version).replace(/^v/i, "")}` : "";
  if (badgeEl) {
    badgeEl.textContent = activeVer;
    badgeEl.style.display = activeVer ? "inline-flex" : "none";
  }

  if (whatsNewLoadedVersion && whatsNewLoadedVersion === activeVer && bodyEl.innerHTML.trim() && !bodyEl.querySelector(".rn-empty")) {
    return;
  }

  bodyEl.innerHTML = `<div class="rn-empty">${spinnerHTML()} Loading release notes...</div>`;
  try {
    const res = await apiFetch("api/changelog");
    if (!res.ok) {
      bodyEl.innerHTML = `<div class="rn-empty">Failed to load release notes (HTTP ${escapeHtml(res.status)}).</div>`;
      return;
    }
    const data = await res.json();
    const resolvedVer = data && data.version ? `v${String(data.version).replace(/^v/i, "")}` : activeVer;
    if (badgeEl && resolvedVer) {
      badgeEl.textContent = resolvedVer;
      badgeEl.style.display = "inline-flex";
    }
    whatsNewLoadedVersion = resolvedVer;
    bodyEl.innerHTML = renderReleaseNotes(data && data.markdown ? data.markdown : "");
  } catch (_) {
    bodyEl.innerHTML = `<div class="rn-empty">Failed to load release notes.</div>`;
  }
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

const CORE_LOG_MODULES = ["SYNC", "AUTOMATE", "EVENT", "CREDENTIALS", "SONARR", "RADARR", "TMDB", "POSTER", "CONFIG"];

function populateLogModuleFilter() {
  const msel = document.getElementById("logModuleFilter");
  if (!msel) return;
  const prev = msel.value || "ALL";
  const mods = new Set(CORE_LOG_MODULES);
  for (const e of logEntries) {
    const m = String(e.module || e.category || "").trim().toUpperCase();
    if (m) mods.add(m);
  }
  const ordered = Array.from(mods).sort((a, b) => {
    const ia = CORE_LOG_MODULES.indexOf(a);
    const ib = CORE_LOG_MODULES.indexOf(b);
    if (ia !== -1 && ib !== -1) return ia - ib;
    if (ia !== -1) return -1;
    if (ib !== -1) return 1;
    return a.localeCompare(b);
  });
  msel.innerHTML = `<option value="ALL">${escapeHtml(t("logFilterModuleAll"))}</option>` +
    ordered.map(m => `<option value="${escapeHtml(m)}">${escapeHtml(m)}</option>`).join("");
  msel.value = mods.has(prev) ? prev : "ALL";
}

function updateLogRunFilterChip() {
  const chip = document.getElementById("logRunFilterChip");
  const lbl = document.getElementById("logRunFilterLabel");
  if (!chip || !lbl) return;
  if (!activeLogRunId) {
    chip.classList.add("hidden");
    lbl.textContent = "";
  } else {
    chip.classList.remove("hidden");
    lbl.textContent = t("logRunFilterPrefix", { runId: activeLogRunId });
  }
}

function filterLogsByRunId(runId) {
  activeLogRunId = String(runId || "").trim();
  updateLogRunFilterChip();
  renderLogs();
}

function clearLogRunFilter() {
  activeLogRunId = "";
  updateLogRunFilterChip();
  renderLogs();
}

async function loadLogs() {
  const res = await apiFetch("api/logs");
  if (!res.ok) return;
  const data = await res.json();
  logEntries = (data.entries || []).slice().reverse();
  populateLogModuleFilter();
  renderLogs();
}

function renderLogs() {
  const lvl = document.getElementById("logLevelFilter").value;
  const modSel = document.getElementById("logModuleFilter")?.value || "ALL";
  const q = document.getElementById("logSearchInput").value.toLowerCase();
  const filtered = logEntries.filter(e => {
    const mod = String(e.module || e.category || "").toUpperCase();
    if (lvl !== "ALL" && e.level !== lvl) return false;
    if (modSel !== "ALL" && mod !== modSel) return false;
    if (activeLogRunId && String(e.run_id || "") !== activeLogRunId) return false;
    if (q) {
      const metaStr = e.meta ? JSON.stringify(e.meta).toLowerCase() : "";
      const hit =
        String(e.message || "").toLowerCase().includes(q) ||
        String(e.details || "").toLowerCase().includes(q) ||
        mod.toLowerCase().includes(q) ||
        String(e.run_id || "").toLowerCase().includes(q) ||
        String(e.step || "").toLowerCase().includes(q) ||
        metaStr.includes(q);
      if (!hit) return false;
    }
    return true;
  });
  document.getElementById("logCountInfo").textContent = `${filtered.length} / ${logEntries.length}`;
  const stream = document.getElementById("logStream");
  if (filtered.length === 0) {
    stream.innerHTML = `<div class="muted-empty-inline">${escapeHtml(t("logEmpty"))}</div>`;
    return;
  }
  stream.innerHTML = filtered.map(e => {
    const mod = String(e.module || e.category || "SYSTEM").toUpperCase();
    const runBadge = e.run_id
      ? `<button type="button" class="log-run-badge" onclick="filterLogsByRunId(this.dataset.runId)" data-run-id="${escapeHtml(e.run_id)}">${escapeHtml(e.run_id)}</button>`
      : "";
    const stepBadge = e.step
      ? `<span class="log-step">${escapeHtml(e.step)}</span>`
      : "";
    const durBadge = typeof e.duration_ms === "number" && e.duration_ms > 0
      ? `<span class="log-dur-badge">${e.duration_ms}ms</span>`
      : "";
    const dryBadge = e.dry_run
      ? `<span class="log-dry-badge">${escapeHtml(t("logDryRunBadge"))}</span>`
      : "";
    const metaLine = e.meta && Object.keys(e.meta).length > 0
      ? `<span class="log-meta-line">${escapeHtml(JSON.stringify(e.meta))}</span>`
      : "";
    return `
      <div class="log-row">
        <div class="log-row-head">
          <span class="log-ts">${escapeHtml((e.timestamp || "").replace("T", " ").replace("Z", " UTC"))}</span>
          <span class="log-lvl ${escapeHtml(e.level)}">${escapeHtml(e.level)}</span>
          <span class="log-mod">${escapeHtml(mod)}</span>
          ${stepBadge}
          ${runBadge}
          ${durBadge}
          ${dryBadge}
        </div>
        <div class="log-msg">${escapeHtml(e.message)}${e.details ? `<span class="log-det">${escapeHtml(e.details)}</span>` : ""}${metaLine}</div>
      </div>
    `;
  }).join("");
}

async function clearLogs() {
  activeLogRunId = "";
  updateLogRunFilterChip();
  await apiFetch("api/logs", { method: "DELETE" });
  await loadLogs();
}

function exportLogs(fmt) {
  const ordered = logEntries.slice().reverse();
  let content = "";
  let mime = "text/plain;charset=utf-8";
  let ext = "log";
  if (fmt === "json") {
    content = JSON.stringify(ordered, null, 2);
    mime = "application/json;charset=utf-8";
    ext = "json";
  } else {
    content = ordered.map(e => {
      const mod = e.module || e.category || "SYSTEM";
      const runPart = e.run_id ? ` [run=${e.run_id}]` : "";
      const stepPart = e.step ? ` [step=${e.step}]` : "";
      const durPart = e.duration_ms > 0 ? ` [${e.duration_ms}ms]` : "";
      const dryPart = e.dry_run ? " [DRY-RUN]" : "";
      return `${e.timestamp} [${e.level}] [${mod}]${runPart}${stepPart}${durPart}${dryPart} ${e.message}${e.details ? " | " + e.details : ""}`;
    }).join("\n");
  }
  const blob = new Blob([content], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = `nexus-${new Date().toISOString().slice(0, 10)}.${ext}`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

// --- Master Settings & Poster Designer Studio (Unified Controller) ---

let activePosterListId = null;

function createDefaultStudioContext() {
  return {
    listId: 0,
    align: "fit",
    bgType: "artwork",
    artworkURL: "",
    artworkMode: "bg",
    artworkSource: "collection",
    searchType: "movie",
    searchResults: [],
    searchTimer: null,
    searchToken: 0,
    selectedTitle: null,
    emojiLayers: [],
    selectedEmojiId: null,
    unsavedDraft: null,
    currentTemplateId: "nexus-standard",
    timer: null,
    token: 0,
    objURL: null
  };
}

const TMDB_GENRES = [
  { slug: "action", key: "tmdbGenreAction" },
  { slug: "adventure", key: "tmdbGenreAdventure" },
  { slug: "animation", key: "tmdbGenreAnimation" },
  { slug: "comedy", key: "tmdbGenreComedy" },
  { slug: "crime", key: "tmdbGenreCrime" },
  { slug: "documentary", key: "tmdbGenreDocumentary" },
  { slug: "drama", key: "tmdbGenreDrama" },
  { slug: "family", key: "tmdbGenreFamily" },
  { slug: "fantasy", key: "tmdbGenreFantasy" },
  { slug: "history", key: "tmdbGenreHistory" },
  { slug: "horror", key: "tmdbGenreHorror" },
  { slug: "music", key: "tmdbGenreMusic" },
  { slug: "mystery", key: "tmdbGenreMystery" },
  { slug: "romance", key: "tmdbGenreRomance" },
  { slug: "science_fiction", key: "tmdbGenreSciFi" },
  { slug: "thriller", key: "tmdbGenreThriller" },
  { slug: "tv_movie", key: "tmdbGenreTvMovie" },
  { slug: "war", key: "tmdbGenreWar" },
  { slug: "western", key: "tmdbGenreWestern" }
];

const studioCtx = {
  master: createDefaultStudioContext(),
  studio: createDefaultStudioContext()
};

function setTextById(id, text) {
  const el = document.getElementById(id);
  if (el) el.textContent = text;
}

function elByPrefix(prefix, suffix) {
  return document.getElementById(`${prefix}${suffix}`);
}

function capPrefix(p) {
  return p === "master" ? "Master" : "Studio";
}

function getUnsavedStorageKey(prefix) {
  return `nexus_poster_unsaved_${prefix}`;
}

function loadUnsavedDraft(prefix) {
  try {
    const raw = localStorage.getItem(getUnsavedStorageKey(prefix));
    if (!raw) return null;
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object") return null;
    return normalizeClientPosterConfig(parsed);
  } catch (_) {
    return null;
  }
}

function saveUnsavedDraft(prefix, cfg) {
  const norm = normalizeClientPosterConfig(cfg);
  studioCtx[prefix].unsavedDraft = norm;
  try {
    localStorage.setItem(getUnsavedStorageKey(prefix), JSON.stringify(norm));
  } catch (_) {}
}

function clearUnsavedDraft(prefix) {
  studioCtx[prefix].unsavedDraft = null;
  try {
    localStorage.removeItem(getUnsavedStorageKey(prefix));
  } catch (_) {}
}

function posterConfigsEqual(a, b) {
  return JSON.stringify(normalizeClientPosterConfig(a)) === JSON.stringify(normalizeClientPosterConfig(b));
}

function getTranslatedFontCategory(rawCat) {
  switch (rawCat) {
    case "Cinema & Display":
      return t("fontCatCinema");
    case "Sans-Serif":
      return t("fontCatSans");
    case "Serif & Slab":
      return t("fontCatSerif");
    default:
      return rawCat || t("fontCatOther");
  }
}

function populatePosterFontSelect(selectEl, selectedId) {
  if (!selectEl) return;
  const fonts = getPosterFonts();
  const groupOrder = [];
  const groups = new Map();
  for (const f of fonts) {
    const cat = f.category || "Other";
    if (!groups.has(cat)) {
      groups.set(cat, []);
      groupOrder.push(cat);
    }
    groups.get(cat).push(f);
  }

  selectEl.innerHTML = groupOrder.map(cat => {
    const label = getTranslatedFontCategory(cat);
    const opts = groups.get(cat).map(f =>
      `<option value="${escapeHtml(f.id)}">${escapeHtml(f.label)} — ${escapeHtml(f.style)}</option>`
    ).join("");
    return `<optgroup label="${escapeHtml(label)}">${opts}</optgroup>`;
  }).join("");

  if (selectedId && fonts.some(f => f.id === selectedId)) {
    selectEl.value = selectedId;
  } else if (fonts.length > 0) {
    selectEl.value = fonts[0].id;
  }
}

function populatePosterTemplateSelect(selectEl, selectedId, prefix) {
  if (!selectEl) return;
  const tpls = getAllPosterTemplates();
  const userSuffix = t("templateUserTag");
  const builtinSuffix = t("templateBuiltinTag");
  const ctx = prefix ? studioCtx[prefix] : null;
  const hasUnsaved = Boolean(ctx && ctx.unsavedDraft) || selectedId === UNSAVED_TEMPLATE_ID;

  let html = "";
  if (hasUnsaved) {
    html += `<option value="${UNSAVED_TEMPLATE_ID}">${escapeHtml(t("unsavedTemplateOption"))}</option>`;
  }
  html += tpls.map(tpl => {
    const tag = tpl.built_in ? ` (${builtinSuffix})` : ` (${userSuffix})`;
    return `<option value="${escapeHtml(tpl.id)}">${escapeHtml(tpl.name)}${escapeHtml(tag)}</option>`;
  }).join("");
  selectEl.innerHTML = html;

  if (selectedId === UNSAVED_TEMPLATE_ID && hasUnsaved) {
    selectEl.value = UNSAVED_TEMPLATE_ID;
  } else if (selectedId && tpls.some(tpl => tpl.id === selectedId)) {
    selectEl.value = selectedId;
  } else if (tpls.length > 0) {
    selectEl.value = tpls[0].id;
  }
}

function populateGradientStyleSelect(selectEl) {
  if (!selectEl) return;
  const prev = selectEl.value || "linear";
  selectEl.innerHTML = `
    <option value="linear">${escapeHtml(t("gradStyleLinear"))}</option>
    <option value="radial">${escapeHtml(t("gradStyleRadial"))}</option>
    <option value="solid">${escapeHtml(t("gradStyleSolid"))}</option>
  `;
  selectEl.value = ["linear", "radial", "solid"].includes(prev) ? prev : "linear";
}

let activeEmojiPickerPrefix = null;
let activeMasterTab = "poster";
let activeProviderSubTab = "tmdb";
let tmdbDraft = null;
let tmdbDirty = false;
const stripLoadTokens = { master: 0, studio: 0 };

function populateEmojiPickerGrid(prefix) {
  const picker = document.getElementById("emojiPickerPopover");
  if (!picker) return;
  const emojis = getPosterEmojis();
  picker.innerHTML = emojis.map(em => {
    const src = getEmojiIconURL(em.emoji, em.code);
    return `<button type="button" class="emoji-pick-btn" title="${escapeHtml(em.label || em.emoji)}" onclick="addEmojiLayer('${prefix}', '${escapeHtml(em.emoji)}', '${escapeHtml(em.code || "")}')"><img src="${src}" alt="${escapeHtml(em.emoji)}" /></button>`;
  }).join("");
}

function closeEmojiPickerPopover() {
  const picker = document.getElementById("emojiPickerPopover");
  if (picker) picker.classList.add("hidden");
  activeEmojiPickerPrefix = null;
}

function populateGracePeriodSelectOptions() {
  const sel = document.getElementById("watchedGraceSelect");
  if (!sel) return;
  const prev = sel.value;
  const opts = [
    ["0", t("automateGraceInstant")],
    ["5", t("automateGraceMinutes", { count: 5 })],
    ["10", t("automateGraceMinutes", { count: 10 })],
    ["15", t("automateGraceMinutes", { count: 15 })],
    ["20", t("automateGraceMinutes", { count: 20 })],
    ["30", t("automateGraceMinutes", { count: 30 })],
    ["45", t("automateGraceMinutes", { count: 45 })],
    ["60", t("automateGraceHour1")],
    ["120", t("automateGraceHours", { count: 2 })],
    ["180", t("automateGraceHours", { count: 3 })],
    ["360", t("automateGraceHours", { count: 6 })],
    ["720", t("automateGraceHours", { count: 12 })],
    ["1440", t("automateGraceHours", { count: 24 })],
    ["2880", t("automateGraceHours", { count: 48 })],
    ["4320", t("automateGraceHours", { count: 72 })]
  ];
  sel.innerHTML = opts.map(([val, lbl]) => `<option value="${val}">${escapeHtml(lbl)}</option>`).join("");
  if (prev !== "" && opts.some(([v]) => v === prev)) {
    sel.value = prev;
  }
}

function getAllIANATimezones() {
  const fallback = [
    "UTC", "Africa/Cairo", "Africa/Johannesburg", "America/Anchorage", "America/Argentina/Buenos_Aires",
    "America/Chicago", "America/Denver", "America/Los_Angeles", "America/Mexico_City", "America/New_York",
    "America/Phoenix", "America/Sao_Paulo", "America/Toronto", "Asia/Bangkok", "Asia/Dubai", "Asia/Hong_Kong",
    "Asia/Kolkata", "Asia/Seoul", "Asia/Shanghai", "Asia/Singapore", "Asia/Tokyo", "Australia/Melbourne",
    "Australia/Sydney", "Europe/Amsterdam", "Europe/Athens", "Europe/Berlin", "Europe/Brussels",
    "Europe/Copenhagen", "Europe/Dublin", "Europe/Helsinki", "Europe/Istanbul", "Europe/Lisbon",
    "Europe/London", "Europe/Madrid", "Europe/Oslo", "Europe/Paris", "Europe/Prague", "Europe/Rome",
    "Europe/Stockholm", "Europe/Vienna", "Europe/Warsaw", "Europe/Zurich", "Pacific/Auckland", "Pacific/Honolulu"
  ];
  try {
    if (typeof Intl.supportedValuesOf === "function") {
      const list = Intl.supportedValuesOf("timeZone");
      if (Array.isArray(list) && list.length > 0) return list;
    }
  } catch (_) {}
  return fallback;
}

function populateTimezoneDropdown(selectedTz) {
  const sel = document.getElementById("dtTimezoneSelect");
  if (!sel) return;
  let browserTz = "";
  try { browserTz = Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch (_) {}
  const autoLabel = browserTz ? `${t("dtTimezoneAuto")} (${browserTz})` : t("dtTimezoneAuto");
  const zones = getAllIANATimezones();
  const cur = String(selectedTz || "auto").trim() || "auto";
  const opts = [`<option value="auto" ${cur === "auto" ? "selected" : ""}>${escapeHtml(autoLabel)}</option>`];
  const seen = new Set(["auto"]);
  if (cur !== "auto" && !zones.includes(cur)) {
    zones.unshift(cur);
  }
  for (const z of zones) {
    if (seen.has(z)) continue;
    seen.add(z);
    opts.push(`<option value="${escapeHtml(z)}" ${cur === z ? "selected" : ""}>${escapeHtml(z.replace(/_/g, " "))}</option>`);
  }
  sel.innerHTML = opts.join("");
}

function readDateTimeSettingsFromUI() {
  return normalizeDateTimeSettingsClient({
    timezone: document.getElementById("dtTimezoneSelect")?.value || "auto",
    first_day_of_week: document.getElementById("dtFirstDaySelect")?.value || "monday",
    time_format: document.getElementById("dtTimeFormatSelect")?.value || "24h",
    short_date_format: document.getElementById("dtShortDateSelect")?.value || "DD/MM/YYYY",
    long_date_format: document.getElementById("dtLongDateSelect")?.value || "dddd, D MMMM, YYYY",
    show_relative_dates: Boolean(document.getElementById("dtShowRelativeChk")?.checked)
  });
}

function renderDateTimePreview() {
  const dt = dateTimeDraft ? normalizeDateTimeSettingsClient(dateTimeDraft) : getEffectiveDateTimeSettings();
  const nowIso = new Date().toISOString();
  const tzBadge = document.getElementById("dtPreviewTzBadge");
  if (tzBadge) {
    let browserTz = "";
    try { browserTz = Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch (_) {}
    tzBadge.textContent = dt.timezone === "auto"
      ? (browserTz ? `${t("dtTimezoneAuto")} (${browserTz})` : t("dtTimezoneAuto"))
      : dt.timezone;
  }
  setTextById("dtPreviewShortVal", formatNexusDateTime(nowIso, { mode: "datetime", settings: dt }));
  setTextById("dtPreviewLongVal", formatNexusDateTime(nowIso, { mode: "longdate", settings: dt }));
  const qStart = state?.automate_config?.pause_start_local || "15:00";
  const qEnd = state?.automate_config?.pause_end_local || "00:00";
  setTextById("dtPreviewQuietVal", `${formatNexusTimeHHMM(qStart, dt)} – ${formatNexusTimeHHMM(qEnd, dt)}`);
}

function populateDateTimeSettingsUI() {
  const dt = getEffectiveDateTimeSettings();
  populateTimezoneDropdown(dt.timezone);
  const fDay = document.getElementById("dtFirstDaySelect");
  if (fDay) fDay.value = dt.first_day_of_week;
  const tFmt = document.getElementById("dtTimeFormatSelect");
  if (tFmt) tFmt.value = dt.time_format;
  const sFmt = document.getElementById("dtShortDateSelect");
  if (sFmt) sFmt.value = dt.short_date_format;
  const lFmt = document.getElementById("dtLongDateSelect");
  if (lFmt) lFmt.value = dt.long_date_format;
  const relChk = document.getElementById("dtShowRelativeChk");
  if (relChk) relChk.checked = dt.show_relative_dates !== false;
  renderDateTimePreview();
}

function onDateTimeInputChange() {
  dateTimeDraft = readDateTimeSettingsFromUI();
  dateTimeDirty = true;
  renderDateTimePreview();
}

function refreshAllVisibleTimestamps() {
  renderKPIs();
  renderPersonalOverview();
  renderSchedulerPanel();
  renderStatusPanel();
  renderAutomateToolbarStatusBadges();
  renderAutomateLastRunSummary();
  if (activeAutomateSubTab === "history") renderAutomateHistoryTab();
  if (activeAutomateSubTab === "lab") renderAutomateLabTab();
}

function applyMasterSettingsTranslations() {
  setTextById("masterTabGeneral", t("masterTabGeneral"));
  setTextById("masterTabDateTime", t("masterTabDateTime"));
  setTextById("masterTabUiLanguage", t("masterTabUiLanguage"));
  setTextById("masterTabPoster", t("masterTabPoster"));
  setTextById("masterTabProviders", t("masterTabProviders"));
  setTextById("masterTabAutomate", t("masterTabAutomate"));
  setTextById("masterTabScheduler", t("masterTabScheduler"));
  setTextById("masterTabStatus", t("masterTabStatus"));
  setTextById("masterTabLogs", t("masterTabLogs"));
  setTextById("masterTabWhatsNew", t("masterTabWhatsNew"));
  setTextById("masterTabGithub", t("masterTabGithub"));
  setTextById("masterTabAbout", t("masterTabAbout"));

  setTextById("generalPanelTitle", t("generalPanelTitle"));
  setTextById("generalPanelSub", t("generalPanelSub"));
  setTextById("generalDebugSimulateTitle", t("generalDebugSimulateTitle"));
  setTextById("generalDebugSimulateDesc", t("generalDebugSimulateDesc"));
  setTextById("generalSyncActiveTitle", t("generalSyncActiveTitle"));
  setTextById("generalSyncActiveDesc", t("generalSyncActiveDesc"));
  setTextById("btnSyncAll", t("generalSyncNowBtn"));
  setTextById("generalRefreshMdblistTitle", t("generalRefreshMdblistTitle"));
  setTextById("generalRefreshMdblistDesc", t("generalRefreshMdblistDesc"));
  setTextById("btnRefresh", t("refresh"));
  setTextById("lblAutoEvent", t("generalAutoSyncTitle"));
  setTextById("generalAutoEventDesc", t("generalAutoSyncDesc"));
  setTextById("generalDebugTitle", t("generalDebugTitle"));
  setTextById("generalDebugDesc", t("generalDebugDesc"));
  setTextById("generalDryRunTitle", t("generalDryRunTitle"));
  setTextById("generalDryRunDesc", t("generalDryRunDesc"));

  setTextById("dateTimePanelTitle", t("dateTimePanelTitle"));
  setTextById("dateTimePanelSub", t("dateTimePanelSub"));
  setTextById("dtPreviewTitle", t("dtPreviewTitle"));
  setTextById("dtPreviewShortLbl", t("dtPreviewShortLbl"));
  setTextById("dtPreviewLongLbl", t("dtPreviewLongLbl"));
  setTextById("dtPreviewQuietLbl", t("dtPreviewQuietLbl"));
  setTextById("lblDtTimezone", t("dtTimezoneLbl"));
  setTextById("lblDtFirstDay", t("dtFirstDayLbl"));
  setTextById("optDtMonday", t("dtMonday"));
  setTextById("optDtSunday", t("dtSunday"));
  setTextById("lblDtTimeFormat", t("dtTimeFormatLbl"));
  setTextById("optDtTime24h", t("dtTime24hOpt"));
  setTextById("optDtTime12h", t("dtTime12hOpt"));
  setTextById("lblDtShortDate", t("dtShortDateLbl"));
  setTextById("lblDtLongDate", t("dtLongDateLbl"));
  setTextById("lblDtRelativeDates", t("dtRelativeLbl"));
  setTextById("dtShowRelativeDesc", t("dtRelativeDesc"));
  setTextById("dtTimezoneNote", t("dtTimezoneNote"));

  setTextById("uiLangPanelTitle", t("uiLangPanelTitle"));
  setTextById("uiLangPanelSub", t("uiLangPanelSub"));
  setTextById("lblUiLanguageSelect", t("uiLangSelectLbl"));
  setTextById("uiLangInstantHint", t("uiLangInstantHint"));
  setTextById("uiBackdropTitle", t("uiBackdropTitle"));
  setTextById("uiBackdropDesc", t("uiBackdropDesc"));
  setTextById("lblUiBackdropGradient", t("uiBackdropModeGradient"));
  setTextById("descUiBackdropGradient", t("uiBackdropModeGradientDesc"));
  setTextById("lblUiBackdropClean", t("uiBackdropModeClean"));
  setTextById("descUiBackdropClean", t("uiBackdropModeCleanDesc"));
  setTextById("lblUiBackdropOff", t("uiBackdropModeOff"));
  setTextById("descUiBackdropOff", t("uiBackdropModeOffDesc"));
  setTextById("btnUiRefreshBackdrop", t("uiBackdropRefreshBtn"));

  setTextById("providersPanelTitle", t("providersPanelTitle"));
  setTextById("providersPanelSub", t("providersPanelSub"));
  setTextById("providerSubTabTmdb", t("providerTabTmdb"));

  setTextById("whatsNewTitle", t("whatsNewTitle"));
  setTextById("whatsNewSub", t("whatsNewSub"));

  setTextById("githubPanelTitle", t("githubPanelTitle"));
  setTextById("githubPanelSub", t("githubPanelSub"));
  setTextById("githubLinksTitle", t("githubLinksTitle"));
  setTextById("githubLinksSub", t("githubLinksSub"));
  setTextById("githubRepoLink", `${t("githubRepoBtn")} ↗`);
  setTextById("githubBugLink", `${t("optIssueBug")} ↗`);
  setTextById("githubFeatureLink", `${t("optIssueFeature")} ↗`);
  setTextById("githubDiagTitle", t("githubDiagTitle"));
  setTextById("githubDiagBadge", t("githubDiagBadge"));
  setTextById("githubDiagDesc", t("githubDiagDesc"));
  setTextById("btnCopyDiagnostics", t("githubCopyDiagBtn"));
  setTextById("btnToggleLogPreview", t(isIssueLogPreviewOpen() ? "btnHideLogPreview" : "btnShowLogPreview"));

  setTextById("automatePanelTitle", t("automatePanelTitle"));
  setTextById("automatePanelSub", t("automatePanelSub"));
  setTextById("automateSubTabLists", t("automateSubTabLists"));
  setTextById("automateSubTabConfig", t("automateSubTabConfig"));
  setTextById("automateSubTabHistory", t("automateSubTabHistory"));
  setTextById("automateSubTabLab", t("automateSubTabLab"));
  setTextById("automateDryRunTitle", t("automateDryRunTitle"));
  setTextById("automateDryRunDesc", t("automateDryRunDesc"));
  setTextById("automateSonarrPausedNote", t("automateSonarrPausedNote"));
  setTextById("automateListsEmptyText", t("automateListsEmptyText"));
  const tagBanner = document.getElementById("automateTagNotice");
  if (tagBanner) tagBanner.innerHTML = t("automateTagNotice");
  setTextById("radarrCardTitle", t("arrRadarrTitle"));
  setTextById("radarrCardSub", t("arrRadarrSub"));
  setTextById("lblRadarrEnabled", t("arrEnabledLbl"));
  setTextById("lblRadarrUrl", t("arrUrlLbl"));
  setTextById("lblRadarrInsecureSsl", t("arrInsecureSslLbl"));
  setTextById("lblRadarrApiKey", t("arrApiKeyLbl"));
  setTextById("btnRadarrClearKey", t("arrClearKeyBtn"));
  setTextById("lblRadarrProfile", t("arrDefaultProfileLbl"));
  setTextById("lblRadarrRoot", t("arrDefaultRootLbl"));
  setTextById("lblRadarrGlobalLimit", t("arrGlobalMovieLimitLbl"));
  setTextById("lblRadarrMinDisk", t("automateMinDiskLbl"));
  setTextById("btnRadarrTest", t("arrTestConnBtn"));
  setTextById("btnRadarrSave", t("arrSaveBtn"));

  setTextById("sonarrCardTitle", t("arrSonarrTitle"));
  setTextById("sonarrCardSub", t("arrSonarrSub"));
  setTextById("lblSonarrEnabled", t("arrEnabledLbl"));
  setTextById("lblSonarrUrl", t("arrUrlLbl"));
  setTextById("lblSonarrInsecureSsl", t("arrInsecureSslLbl"));
  setTextById("lblSonarrApiKey", t("arrApiKeyLbl"));
  setTextById("btnSonarrClearKey", t("arrClearKeyBtn"));
  setTextById("lblSonarrProfile", t("arrDefaultProfileLbl"));
  setTextById("lblSonarrRoot", t("arrDefaultRootLbl"));
  setTextById("lblSonarrGlobalLimit", t("arrGlobalShowLimitLbl"));
  setTextById("btnSonarrTest", t("arrTestConnBtn"));
  setTextById("btnSonarrSave", t("arrSaveBtn"));

  setTextById("pacerCardTitle", t("automatePacerTitle"));
  setTextById("pacerCardSub", t("automatePacerSub"));
  setTextById("lblPacerSettleMinutes", t("automatePacerSettleLbl"));
  setTextById("lblQuietHoursEnabled", t("automateQuietEnabledLbl"));
  setTextById("lblQuietHoursStart", t("automateQuietStartLbl"));
  setTextById("lblQuietHoursEnd", t("automateQuietEndLbl"));
  setTextById("btnSavePacerConfig", t("automateSavePacerBtn"));

  setTextById("watchedCardTitle", t("automateWatchedTitle"));
  setTextById("watchedCardSub", t("automateWatchedSub"));
  setTextById("lblWatchedMode", t("automateWatchedModeLbl"));
  setTextById("lblWatchedProfile", t("automateWatchedProfileLbl"));
  setTextById("btnRefreshSiloProfiles", t("automateRefreshProfilesBtn"));
  setTextById("lblWatchedGrace", t("automateWatchedGraceLbl"));
  setTextById("btnSaveWatchedConfig", t("automateSaveWatchedBtn"));

  setTextById("histFilterAll", t("automateHistFilterAll"));
  setTextById("histFilterOrdered", t("automateHistFilterOrdered"));
  setTextById("histFilterReplaced", t("automateHistFilterReplaced"));
  setTextById("histFilterWatched", t("automateHistFilterWatched"));
  setTextById("histFilterWatchdog", t("automateHistFilterWatchdog"));
  setTextById("histFilterErrors", t("automateHistFilterErrors"));
  setTextById("histFilterLab", t("automateHistFilterLab"));
  setTextById("btnRefreshHistory", t("automateRefreshBtn"));

  setTextById("labClockTitle", t("automateLabClockTitle"));
  setTextById("labClockDesc", t("automateLabClockDesc"));
  setTextById("btnLabClockReset", t("automateLabClockResetBtn"));
  setTextById("labSimTitle", t("automateLabSimTitle"));
  setTextById("lblLabSimList", t("automateLabSimListLbl"));
  setTextById("btnLabRunWatchdog", t("automateLabRunWatchdogBtn"));
  setTextById("btnLabClearSimulated", t("automateLabClearSimulatedBtn"));
  setTextById("labCleanupTitle", t("automateLabCleanupTitle"));
  setTextById("labCleanupDesc", t("automateLabCleanupDesc"));
  setTextById("btnLabDeleteList", t("automateLabDeleteListBtn"));
  setTextById("btnLabDeleteAll", t("automateLabDeleteAllBtn"));
  setTextById("labLogsTitle", t("automateLabLogsTitle"));
  setTextById("btnLabRefreshLogs", t("automateRefreshBtn"));
  setTextById("candidatePreviewTitle", t("automatePreviewTitle"));
  setTextById("btnCandidatePreviewClose", t("logClose"));

  setTextById("lblDisableGlobalQuota", t("automateDisableGlobalQuotaLbl"));
  setTextById("descDisableGlobalQuota", t("automateDisableGlobalQuotaDesc"));
  setTextById("betaDeleteTitle", t("automateDeleteTaggedBtn"));
  setTextById("btnBetaDeleteCancel", t("cancelBtn"));
  setTextById("betaDeleteAreYouSure", t("automateBetaAreYouSure"));
  setTextById("betaDeleteStep2Desc", t("automateBetaDeleteStep2Desc"));
  setTextById("btnBetaDeleteConfirm", t("automateBetaConfirmBtn"));

  setTextById("schedulerPanelTitle", t("schedulerPanelTitle"));
  setTextById("schedulerPanelSub", t("schedulerPanelSub"));
  setTextById("schedulerTakeoverText", t("schedulerTakeoverBanner"));
  setTextById("schedulerCardTitle", t("schedulerCardTitle"));
  setTextById("schedulerCardDesc", t("schedulerCardDesc"));
  setTextById("lblSchedulerInterval", t("schedulerIntervalLbl"));
  setTextById("lblSchedulerNextRun", t("schedulerNextRunLbl"));
  setTextById("lblSchedulerLastRun", t("schedulerLastRunLbl"));
  setTextById("btnSchedulerSyncNow", t("schedulerSyncNowBtn"));

  setTextById("statusPanelTitle", t("statusPanelTitle"));
  setTextById("statusPanelSub", t("statusPanelSub"));
  setTextById("statusRequiredHeading", t("statusRequiredHeading"));
  setTextById("statusOptionalHeading", t("statusOptionalHeading"));

  setTextById("tmdbPanelTitle", t("tmdbPanelTitle"));
  setTextById("tmdbPanelSub", t("tmdbPanelSub"));
  setTextById("tmdbKeyStatusTitle", t("tmdbKeyStatusTitle"));
  setTextById("tmdbKeyStatusNote", t("tmdbKeyStatusNote"));
  setTextById("btnTmdbFetchBackdrops", t("tmdbFetchBackdropsBtn"));
  setTextById("lblTmdbSlideInterval", t("tmdbSlideIntervalLbl"));
  setTextById("lblTmdbFadeDuration", t("tmdbFadeDurationLbl"));
  setTextById("lblTmdbKenBurns", t("tmdbKenBurnsLbl"));
  setTextById("tmdbKbZoomOut", t("tmdbKbZoomOut"));
  setTextById("tmdbKbZoomIn", t("tmdbKbZoomIn"));
  setTextById("tmdbKbOff", t("tmdbKbOff"));
  setTextById("btnTmdbResetDefaults", t("tmdbResetDefaultsBtn"));

  setTextById("aboutBrandTitle", t("aboutBrandTitle"));
  setTextById("aboutArchNote", t("aboutArchNote"));
  setTextById("aboutGithubLink", `${t("aboutGithubBtn")} ↗`);
  setTextById("aboutReleaseNotesBtn", t("masterTabWhatsNew"));
  setTextById("aboutIssuesLink", t("masterTabGithub"));
  setTextById("aboutLicenseLbl", t("aboutLicenseLbl"));
  setTextById("aboutLicenseText", t("aboutLicenseText"));
  setTextById("aboutNoticeLbl", t("aboutNoticeLbl"));
  setTextById("aboutDisclaimerText", t("aboutDisclaimerText"));
  setTextById("aboutAckTitle", t("aboutAckTitle"));
  setTextById("aboutAckSilo", t("aboutAckSilo"));
  setTextById("aboutAckMdblist", t("aboutAckMdblist"));
  setTextById("aboutAckTmdb", t("aboutAckTmdb"));
  setTextById("aboutAckFonts", t("aboutAckFonts"));
  setTextById("aboutAckTwemoji", t("aboutAckTwemoji"));
  setTextById("aboutAckImaging", t("aboutAckImaging"));

  populateGracePeriodSelectOptions();
  populateAboutPanel();
  renderGeneralPanel();
  populateDateTimeSettingsUI();
  renderUiBackdropControls();
  populateTMDBSettingsUI();
  renderStatusPanel();
  updateMasterFooterButtons();
}

function applyPosterStudioTranslations() {
  setTextById("masterSettingsTitle", t("masterSettingsTitle"));
  setTextById("masterTabPoster", t("masterTabPoster"));
  setTextById("btnRegenerateAllPosters", t("regenAllPostersBtn"));
  setTextById("lblMasterPosterEnabled", t("masterPosterEnabledLbl"));
  setTextById("btnMasterSettingsCancel", t("cancelBtn"));
  setTextById("btnMasterSettingsSave", t("saveSettingsBtn"));

  setTextById("posterModalTitle", t("posterModalTitle"));
  setTextById("lblPosterText", t("posterTextLbl"));
  setTextById("lblPosterAutoTitle", t("posterAutoTitleLbl"));
  setTextById("btnPosterModalCancel", t("cancelBtn"));
  setTextById("btnPosterModalSave", t("saveApplyBtn"));

  const btnIcoSrc = getEmojiIconURL("🎬", "1f3ac");

  for (const p of ["master", "studio"]) {
    const Cap = capPrefix(p);
    const btnIco = document.getElementById(`${p}EmojiBtnIco`);
    if (btnIco && btnIcoSrc) btnIco.src = btnIcoSrc;

    setTextById(`lbl${Cap}Templates`, t("posterTemplatesLbl"));
    setTextById(`btn${Cap}DeleteTemplate`, "");
    const delBtn = document.getElementById(`btn${Cap}DeleteTemplate`);
    if (delBtn) {
      delBtn.title = t("deleteTemplateBtn");
      delBtn.setAttribute("aria-label", t("deleteTemplateBtn"));
    }
    setTextById(`btn${Cap}SetDefaultTemplate`, t("useTemplateDefaultBtn"));
    setTextById(`btn${Cap}SaveTemplate`, t("saveTemplateBtn"));
    const tplIn = document.getElementById(`${p}TemplateNameInput`);
    if (tplIn) tplIn.placeholder = t("newTemplatePlaceholder");

    setTextById(`lbl${Cap}Uppercase`, t("posterUppercaseLbl"));
    setTextById(`lbl${Cap}AutoFit`, t("posterAutoFitLbl"));
    setTextById(`lbl${Cap}AutoBreak`, t("posterAutoBreakLbl"));
    setTextById(`lbl${Cap}Font`, t("posterFontLbl"));
    setTextById(`lbl${Cap}TextColor`, t("posterTextColorLbl"));
    setTextById(`lbl${Cap}Align`, t("posterAlignLbl"));
    setTextById(`${p}AlignLeft`, t("posterAlignLeft"));
    setTextById(`${p}AlignFit`, t("posterAlignFit"));
    setTextById(`${p}AlignCenter`, t("posterAlignCenter"));
    setTextById(`lbl${Cap}TextScale`, t("posterTextScaleLbl"));
    setTextById(`lbl${Cap}MinFont`, t("posterMinFontLbl"));
    setTextById(`lbl${Cap}LetterSpacing`, t("posterLetterSpacingLbl"));
    setTextById(`lbl${Cap}BgType`, t("posterBgTypeLbl"));
    setTextById(`${p}BgTypeArtwork`, t("bgTypeArtwork"));
    setTextById(`${p}BgTypeGradient`, t("bgTypeGradient"));
    setTextById(`lbl${Cap}Blur`, t("posterBlurLbl"));
    setTextById(`lbl${Cap}OverlayTop`, t("posterOverlayTopLbl"));
    setTextById(`lbl${Cap}OverlayBottom`, t("posterOverlayBottomLbl"));
    setTextById(`lbl${Cap}OverlayColor`, t("posterOverlayColorLbl"));
    setTextById(`btn${Cap}ResetAutoArt`, t("posterResetAutoArtBtn"));
    setTextById(`lbl${Cap}PrimaryColor`, t("posterPrimaryColorLbl"));
    setTextById(`lbl${Cap}SecondaryColor`, t("posterSecondaryColorLbl"));
    setTextById(`lbl${Cap}GradStyle`, t("posterGradStyleLbl"));
    setTextById(`lbl${Cap}GradAngle`, t("posterGradAngleLbl"));
    setTextById(`lbl${Cap}Vignette`, t("posterVignetteLbl"));
    setTextById(`lbl${Cap}EmblemOpacity`, t("posterEmblemOpacityLbl"));
    setTextById(`lbl${Cap}ShowEmblem`, t("posterShowEmblemLbl"));
    setTextById(`lbl${Cap}ShowStatusDot`, t("posterShowStatusDotLbl"));

    setTextById(`lbl${Cap}EmojisBtn`, t("posterEmojisBtn"));
    setTextById(`btn${Cap}ClearEmojis`, t("clearBtn"));
    setTextById(`lbl${Cap}EmojiScale`, t("posterEmojiScaleLbl"));
    setTextById(`lbl${Cap}EmojiRot`, t("posterEmojiRotLbl"));
    setTextById(`lbl${Cap}EmojiZ`, t("posterEmojiZLbl"));
    setTextById(`${p}EmojiAboveBtn`, t("emojiAboveTextBtn"));
    setTextById(`${p}EmojiBelowBtn`, t("emojiBelowTextBtn"));

    setTextById(`lbl${Cap}Artwork`, t("posterArtworkLbl"));
    setTextById(`${p}ArtModeBg`, t("artModeUseBg"));
    setTextById(`${p}ArtModePalette`, t("artModeExtractColors"));
    setTextById(`lbl${Cap}Shuffle`, t("shuffleArtworkBtn"));
    setTextById(`${p}TmdbTypeMovie`, t("tmdbTypeMovie"));
    setTextById(`${p}TmdbTypeTv`, t("tmdbTypeTv"));

    populateGradientStyleSelect(document.getElementById(`${p}GradStyleSelect`));
    populateArtworkSourceSelect(p);
    updateArtworkControlsAvailability(p);
    updateArtworkStatusHint(p);
  }
  updateMasterFooterButtons();
}

async function fetchPosterPreviewBlobURL(payload) {
  const res = await apiFetch("api/poster/preview", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload)
  });
  if (!res.ok) throw new Error(await res.text());
  const blob = await res.blob();
  return URL.createObjectURL(blob);
}

function updateStudioVisibility(prefix) {
  const ctx = studioCtx[prefix];
  const cap = capPrefix(prefix);
  document.getElementById(`${prefix}AlignLeft`)?.classList.toggle("active", ctx.align === "left");
  document.getElementById(`${prefix}AlignFit`)?.classList.toggle("active", ctx.align === "fit");
  document.getElementById(`${prefix}AlignCenter`)?.classList.toggle("active", ctx.align === "center");

  document.getElementById(`${prefix}BgTypeArtwork`)?.classList.toggle("active", ctx.bgType === "artwork");
  document.getElementById(`${prefix}BgTypeGradient`)?.classList.toggle("active", ctx.bgType === "gradient");

  document.getElementById(`${prefix}ArtworkBgControls`)?.classList.toggle("hidden", ctx.bgType !== "artwork");
  document.getElementById(`${prefix}GradientBgControls`)?.classList.toggle("hidden", ctx.bgType !== "gradient");

  document.getElementById(`${prefix}ArtModeBg`)?.classList.toggle("active", ctx.artworkMode === "bg");
  document.getElementById(`${prefix}ArtModePalette`)?.classList.toggle("active", ctx.artworkMode === "palette");

  const resetBtn = document.getElementById(`btn${cap}ResetAutoArt`);
  if (resetBtn) resetBtn.disabled = !ctx.artworkURL;
}

function readStudioConfigFromControls(prefix) {
  const ctx = studioCtx[prefix];
  const scalePct = Number(elByPrefix(prefix, "TextScaleInput")?.value ?? 120);
  const minFontPx = Number(elByPrefix(prefix, "MinFontInput")?.value ?? 48);
  const spacingPx = Number(elByPrefix(prefix, "LetterSpacingInput")?.value ?? 2);
  const blurPct = Number(elByPrefix(prefix, "BlurInput")?.value ?? 45);
  const topPct = Number(elByPrefix(prefix, "OverlayTopOpacityInput")?.value ?? 100);
  const botPct = Number(elByPrefix(prefix, "OverlayBottomOpacityInput")?.value ?? 20);
  const angle = Number(elByPrefix(prefix, "GradAngleInput")?.value ?? 180);
  const vigPct = Number(elByPrefix(prefix, "VignetteInput")?.value ?? 28);
  const embPct = Number(elByPrefix(prefix, "EmblemOpacityInput")?.value ?? 100);

  setTextById(`${prefix}TextScaleVal`, `${Math.round(scalePct)}%`);
  setTextById(`${prefix}MinFontVal`, `${Math.round(minFontPx)}px`);
  setTextById(`${prefix}LetterSpacingVal`, `${Math.round(spacingPx)}px`);
  setTextById(`${prefix}BlurVal`, `${Math.round(blurPct)}%`);
  setTextById(`${prefix}OverlayTopVal`, `${Math.round(topPct)}%`);
  setTextById(`${prefix}OverlayBottomVal`, `${Math.round(botPct)}%`);
  setTextById(`${prefix}GradAngleVal`, `${Math.round(angle)}°`);
  setTextById(`${prefix}VignetteVal`, `${Math.round(vigPct)}%`);
  setTextById(`${prefix}EmblemOpacityVal`, `${Math.round(embPct)}%`);

  return normalizeClientPosterConfig({
    font_family: elByPrefix(prefix, "FontSelect")?.value || "bebas",
    text_color: elByPrefix(prefix, "TextColorInput")?.value || "#FFFFFF",
    uppercase: Boolean(elByPrefix(prefix, "UppercaseChk")?.checked),
    align: ctx.align,
    auto_fit_lines: Boolean(elByPrefix(prefix, "AutoFitChk")?.checked),
    text_scale: scalePct / 100,
    min_font_size: Math.round(minFontPx),
    letter_spacing: Math.round(spacingPx),
    auto_line_break: Boolean(elByPrefix(prefix, "AutoBreakChk")?.checked),
    background_type: ctx.bgType,
    artwork_url: ctx.artworkURL || "",
    blur_amount: blurPct / 100,
    overlay_top_color: elByPrefix(prefix, "OverlayColorInput")?.value || "#111318",
    overlay_top_opacity: topPct / 100,
    overlay_bottom_opacity: botPct / 100,
    primary_color: elByPrefix(prefix, "PrimaryColorInput")?.value || "#0F172A",
    secondary_color: elByPrefix(prefix, "SecondaryColorInput")?.value || "#1E3A5F",
    gradient_style: elByPrefix(prefix, "GradStyleSelect")?.value || "linear",
    gradient_angle: Math.round(angle),
    vignette: vigPct / 100,
    emblem_opacity: embPct / 100,
    show_emblem: Boolean(elByPrefix(prefix, "ShowEmblemChk")?.checked),
    show_status_dot: Boolean(elByPrefix(prefix, "ShowStatusDotChk")?.checked),
    emoji_layers: ctx.emojiLayers
  });
}

function getSelectedEmojiLayer(prefix) {
  const ctx = studioCtx[prefix];
  if (!ctx.selectedEmojiId) return null;
  return ctx.emojiLayers.find(l => l.id === ctx.selectedEmojiId) || null;
}

function syncEmojiInspectorUI(prefix) {
  const insp = elByPrefix(prefix, "EmojiInspector");
  if (!insp) return;
  const layer = getSelectedEmojiLayer(prefix);
  if (!layer) {
    insp.classList.add("hidden");
    return;
  }
  insp.classList.remove("hidden");
  const scPct = Math.round((layer.scale || 1) * 100);
  const rotDeg = Math.round(layer.rotation || 0);
  const scEl = elByPrefix(prefix, "EmojiScaleInput");
  const rotEl = elByPrefix(prefix, "EmojiRotInput");
  if (scEl) scEl.value = String(scPct);
  if (rotEl) rotEl.value = String(rotDeg);
  setTextById(`${prefix}EmojiScaleVal`, `${scPct}%`);
  setTextById(`${prefix}EmojiRotVal`, `${rotDeg}°`);
  const above = layer.above_text !== false;
  elByPrefix(prefix, "EmojiAboveBtn")?.classList.toggle("active", above);
  elByPrefix(prefix, "EmojiBelowBtn")?.classList.toggle("active", !above);
}

function bindEmojiOverlayInteractions(prefix, overlayEl) {
  if (!overlayEl || overlayEl.dataset.bound === "1") return;
  overlayEl.dataset.bound = "1";

  overlayEl.addEventListener("pointerdown", e => {
    const itemEl = e.target.closest(".emoji-stage-item");
    if (!itemEl) {
      studioCtx[prefix].selectedEmojiId = null;
      renderEmojiStudioUI(prefix);
      return;
    }
    const layerId = itemEl.dataset.layerId;
    const ctx = studioCtx[prefix];
    const layer = ctx.emojiLayers.find(l => l.id === layerId);
    if (!layer) return;

    e.preventDefault();
    e.stopPropagation();

    ctx.selectedEmojiId = layerId;
    overlayEl.querySelectorAll(".emoji-stage-item").forEach(el => {
      el.classList.toggle("selected", el.dataset.layerId === layerId);
    });
    const listEl = elByPrefix(prefix, "PlacedEmojiList");
    if (listEl) {
      listEl.querySelectorAll(".placed-emoji-chip").forEach(el => {
        el.classList.toggle("selected", el.dataset.layerId === layerId);
      });
    }
    syncEmojiInspectorUI(prefix);

    const rect = overlayEl.getBoundingClientRect();
    if (!rect.width || !rect.height) return;

    const pointerId = e.pointerId;
    const startClientX = e.clientX;
    const startClientY = e.clientY;
    const startX = layer.x;
    const startY = layer.y;
    let moved = false;

    itemEl.classList.add("dragging");
    try {
      itemEl.setPointerCapture(pointerId);
    } catch (_) {}

    const onMove = ev => {
      if (ev.pointerId !== pointerId) return;
      const dxPx = ev.clientX - startClientX;
      const dyPx = ev.clientY - startClientY;
      if (Math.abs(dxPx) > 2 || Math.abs(dyPx) > 2) moved = true;
      const nextX = Math.max(-0.45, Math.min(1.45, startX + dxPx / rect.width));
      const nextY = Math.max(-0.45, Math.min(1.45, startY + dyPx / rect.height));
      layer.x = Math.round(nextX * 10000) / 10000;
      layer.y = Math.round(nextY * 10000) / 10000;
      itemEl.style.left = `${layer.x * 100}%`;
      itemEl.style.top = `${layer.y * 100}%`;
    };

    const onEnd = ev => {
      if (ev.pointerId !== pointerId) return;
      itemEl.classList.remove("dragging");
      itemEl.removeEventListener("pointermove", onMove);
      itemEl.removeEventListener("pointerup", onEnd);
      itemEl.removeEventListener("pointercancel", onEnd);
      try {
        if (itemEl.hasPointerCapture(pointerId)) itemEl.releasePointerCapture(pointerId);
      } catch (_) {}
      if (moved) {
        markStudioDirty(prefix);
        refreshStudioPreview(prefix, true);
      }
    };

    itemEl.addEventListener("pointermove", onMove);
    itemEl.addEventListener("pointerup", onEnd);
    itemEl.addEventListener("pointercancel", onEnd);
  });
}

function renderEmojiStageOverlay(prefix) {
  const overlayEl = elByPrefix(prefix, "EmojiOverlay");
  if (!overlayEl) return;
  bindEmojiOverlayInteractions(prefix, overlayEl);
  const ctx = studioCtx[prefix];
  overlayEl.innerHTML = ctx.emojiLayers.map(layer => {
    const isSel = layer.id === ctx.selectedEmojiId ? " selected" : "";
    const wPct = (14 * (layer.scale || 1)).toFixed(3);
    const hPct = (9.3333 * (layer.scale || 1)).toFixed(3);
    const leftPct = (layer.x * 100).toFixed(3);
    const topPct = (layer.y * 100).toFixed(3);
    const rot = Math.round(layer.rotation || 0);
    const src = getEmojiIconURL(layer.emoji, "");
    return `<div class="emoji-stage-item${isSel}" data-layer-id="${escapeHtml(layer.id)}" style="left:${leftPct}%;top:${topPct}%;width:${wPct}%;height:${hPct}%;transform:translate(-50%,-50%) rotate(${rot}deg);"><img src="${src}" alt="${escapeHtml(layer.emoji)}" draggable="false" /></div>`;
  }).join("");
}

function renderEmojiStudioUI(prefix) {
  const ctx = studioCtx[prefix];
  const cap = capPrefix(prefix);
  const badge = elByPrefix(prefix, "EmojiCountBadge");
  if (badge) badge.textContent = `${ctx.emojiLayers.length}/${MAX_EMOJI_LAYERS}`;

  const clearBtn = document.getElementById(`btn${cap}ClearEmojis`);
  if (clearBtn) clearBtn.disabled = ctx.emojiLayers.length === 0;

  if (ctx.selectedEmojiId && !ctx.emojiLayers.some(l => l.id === ctx.selectedEmojiId)) {
    ctx.selectedEmojiId = ctx.emojiLayers.length > 0 ? ctx.emojiLayers[ctx.emojiLayers.length - 1].id : null;
  }

  const listEl = elByPrefix(prefix, "PlacedEmojiList");
  if (listEl) {
    listEl.innerHTML = ctx.emojiLayers.map(layer => {
      const isSel = layer.id === ctx.selectedEmojiId ? " selected" : "";
      const src = getEmojiIconURL(layer.emoji, "");
      const pct = Math.round((layer.scale || 1) * 100);
      return `<div class="placed-emoji-chip${isSel}" data-layer-id="${escapeHtml(layer.id)}" onclick="selectEmojiLayer('${prefix}', '${escapeHtml(layer.id)}')"><img src="${src}" alt="${escapeHtml(layer.emoji)}" /><span>${pct}%</span><button type="button" class="chip-del" aria-label="Remove" onclick="event.stopPropagation(); removeEmojiLayer('${prefix}', '${escapeHtml(layer.id)}')">×</button></div>`;
    }).join("");
  }

  syncEmojiInspectorUI(prefix);
  renderEmojiStageOverlay(prefix);
}

function toggleEmojiPicker(event, prefix) {
  if (event) event.stopPropagation();
  const picker = document.getElementById("emojiPickerPopover");
  const cap = capPrefix(prefix);
  const btn = document.getElementById(`btn${cap}OpenEmojiPicker`);
  if (!picker || !btn) return;

  const isOpen = !picker.classList.contains("hidden");
  if (isOpen && activeEmojiPickerPrefix === prefix) {
    closeEmojiPickerPopover();
    return;
  }

  activeEmojiPickerPrefix = prefix;
  populateEmojiPickerGrid(prefix);
  picker.classList.remove("hidden");

  const btnRect = btn.getBoundingClientRect();
  const popRect = picker.getBoundingClientRect();
  const pad = 12;
  const gap = 8;

  let top = btnRect.bottom + gap;
  if (top + popRect.height > window.innerHeight - pad && btnRect.top - gap - popRect.height >= pad) {
    top = btnRect.top - gap - popRect.height;
  }
  top = Math.max(pad, Math.min(top, window.innerHeight - popRect.height - pad));

  let left = btnRect.left;
  if (left + popRect.width > window.innerWidth - pad) {
    left = window.innerWidth - popRect.width - pad;
  }
  left = Math.max(pad, left);

  picker.style.top = `${Math.round(top)}px`;
  picker.style.left = `${Math.round(left)}px`;
}

function addEmojiLayer(prefix, emoji, code) {
  const ctx = studioCtx[prefix];
  if (ctx.emojiLayers.length >= MAX_EMOJI_LAYERS) {
    setActionStatus(t("maxEmojisErr", { max: MAX_EMOJI_LAYERS }), "err", false);
    return;
  }
  const idx = ctx.emojiLayers.length;
  const cols = 4;
  const col = idx % cols;
  const row = Math.floor(idx / cols);
  const x = Math.round((0.20 + col * 0.19) * 10000) / 10000;
  const y = Math.round((0.18 + row * 0.15) * 10000) / 10000;
  const id = `emj-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
  ctx.emojiLayers = [
    ...ctx.emojiLayers,
    { id, emoji, x, y, scale: 1.0, rotation: 0, above_text: true }
  ];
  ctx.selectedEmojiId = id;
  markStudioDirty(prefix);
  renderEmojiStudioUI(prefix);
  refreshStudioPreview(prefix, true);
}

function selectEmojiLayer(prefix, layerId) {
  studioCtx[prefix].selectedEmojiId = layerId;
  renderEmojiStudioUI(prefix);
}

function removeEmojiLayer(prefix, layerId) {
  const ctx = studioCtx[prefix];
  ctx.emojiLayers = ctx.emojiLayers.filter(l => l.id !== layerId);
  if (ctx.selectedEmojiId === layerId) {
    ctx.selectedEmojiId = ctx.emojiLayers.length > 0 ? ctx.emojiLayers[ctx.emojiLayers.length - 1].id : null;
  }
  markStudioDirty(prefix);
  renderEmojiStudioUI(prefix);
  refreshStudioPreview(prefix, true);
}

function clearAllEmojis(prefix) {
  const ctx = studioCtx[prefix];
  if (ctx.emojiLayers.length === 0) return;
  ctx.emojiLayers = [];
  ctx.selectedEmojiId = null;
  markStudioDirty(prefix);
  renderEmojiStudioUI(prefix);
  refreshStudioPreview(prefix, true);
}

function onEmojiInspectorInput(prefix) {
  const layer = getSelectedEmojiLayer(prefix);
  if (!layer) return;
  const scPct = Number(elByPrefix(prefix, "EmojiScaleInput")?.value ?? 100);
  const rotDeg = Number(elByPrefix(prefix, "EmojiRotInput")?.value ?? 0);
  layer.scale = Math.round(Math.max(0.25, Math.min(3.0, scPct / 100)) * 1000) / 1000;
  layer.rotation = Math.round(Math.max(-180, Math.min(180, rotDeg)) * 10) / 10;
  syncEmojiInspectorUI(prefix);
  renderEmojiStageOverlay(prefix);
  markStudioDirty(prefix);
  refreshStudioPreview(prefix, false);
}

function setSelectedEmojiZ(prefix, above) {
  const layer = getSelectedEmojiLayer(prefix);
  if (!layer) return;
  layer.above_text = Boolean(above);
  syncEmojiInspectorUI(prefix);
  markStudioDirty(prefix);
  refreshStudioPreview(prefix, true);
}

function applyConfigToControls(prefix, cfg) {
  const c = normalizeClientPosterConfig(cfg);
  const ctx = studioCtx[prefix];
  ctx.align = c.align || (c.auto_fit_lines ? "fit" : "left");
  ctx.bgType = c.background_type || "artwork";
  ctx.artworkURL = c.artwork_url || "";
  ctx.emojiLayers = normalizeClientEmojiLayers(c.emoji_layers);
  if (ctx.selectedEmojiId && !ctx.emojiLayers.some(l => l.id === ctx.selectedEmojiId)) {
    ctx.selectedEmojiId = null;
  }

  populatePosterFontSelect(elByPrefix(prefix, "FontSelect"), c.font_family);
  populateGradientStyleSelect(elByPrefix(prefix, "GradStyleSelect"));

  elByPrefix(prefix, "UppercaseChk").checked = c.uppercase !== false;
  elByPrefix(prefix, "AutoFitChk").checked = c.auto_fit_lines !== false;
  elByPrefix(prefix, "AutoBreakChk").checked = c.auto_line_break !== false;
  elByPrefix(prefix, "TextColorInput").value = c.text_color;

  elByPrefix(prefix, "TextScaleInput").value = String(Math.round(c.text_scale * 100));
  elByPrefix(prefix, "MinFontInput").value = String(c.min_font_size);
  elByPrefix(prefix, "LetterSpacingInput").value = String(Math.round(c.letter_spacing));
  elByPrefix(prefix, "BlurInput").value = String(Math.round(c.blur_amount * 100));
  elByPrefix(prefix, "OverlayTopOpacityInput").value = String(Math.round(c.overlay_top_opacity * 100));
  elByPrefix(prefix, "OverlayBottomOpacityInput").value = String(Math.round(c.overlay_bottom_opacity * 100));
  elByPrefix(prefix, "OverlayColorInput").value = c.overlay_top_color;

  elByPrefix(prefix, "PrimaryColorInput").value = c.primary_color;
  elByPrefix(prefix, "SecondaryColorInput").value = c.secondary_color;
  elByPrefix(prefix, "GradStyleSelect").value = c.gradient_style;
  elByPrefix(prefix, "GradAngleInput").value = String(c.gradient_angle);
  elByPrefix(prefix, "VignetteInput").value = String(Math.round(c.vignette * 100));
  elByPrefix(prefix, "EmblemOpacityInput").value = String(Math.round((c.emblem_opacity ?? 1.0) * 100));
  elByPrefix(prefix, "ShowEmblemChk").checked = c.show_emblem !== false;
  elByPrefix(prefix, "ShowStatusDotChk").checked = c.show_status_dot !== false;

  updateStudioVisibility(prefix);
  renderEmojiStudioUI(prefix);
  readStudioConfigFromControls(prefix);

  // Sync artwork strip active border if present.
  const strip = elByPrefix(prefix, "ArtworkStrip");
  if (strip) {
    strip.querySelectorAll(".artwork-thumb-btn").forEach(btn => {
      btn.classList.toggle("selected", Boolean(ctx.artworkURL) && btn.dataset.artworkUrl === ctx.artworkURL);
    });
  }
}

function updateTemplateToolbarUI(prefix) {
  const sel = elByPrefix(prefix, "TemplateSelect");
  const cap = capPrefix(prefix);
  const delBtn = document.getElementById(`btn${cap}DeleteTemplate`);
  const defBtn = document.getElementById(`btn${cap}SetDefaultTemplate`);
  const badge = elByPrefix(prefix, "TemplateCountBadge");
  const saveBtn = document.getElementById(`btn${cap}SaveTemplate`);

  const ms = getMasterPosterSettings();
  const userCount = (ms.templates || []).filter(tpl => !tpl.built_in).length;
  if (badge) badge.textContent = `${userCount}/${MAX_USER_TEMPLATES}`;
  if (saveBtn) saveBtn.disabled = userCount >= MAX_USER_TEMPLATES;

  const isUnsaved = !sel || sel.value === UNSAVED_TEMPLATE_ID;
  const tpl = !isUnsaved ? getAllPosterTemplates().find(x => x.id === sel.value) : null;
  if (delBtn) delBtn.disabled = !tpl || Boolean(tpl.built_in);
  if (defBtn) {
    const isDef = Boolean(tpl) && tpl.id === ms.default_template_id;
    defBtn.disabled = !tpl;
    defBtn.classList.toggle("is-default", isDef);
    defBtn.textContent = isDef ? `✓ ${t("defaultTemplateActiveLbl")}` : t("useTemplateDefaultBtn");
  }
}

function markStudioDirty(prefix) {
  const ctx = studioCtx[prefix];
  const cfg = readStudioConfigFromControls(prefix);
  saveUnsavedDraft(prefix, cfg);
  ctx.currentTemplateId = UNSAVED_TEMPLATE_ID;
  populatePosterTemplateSelect(elByPrefix(prefix, "TemplateSelect"), UNSAVED_TEMPLATE_ID, prefix);
  updateTemplateToolbarUI(prefix);
}

function onTemplateSelect(prefix, val) {
  const ctx = studioCtx[prefix];
  if (!val) return;
  if (val === UNSAVED_TEMPLATE_ID) {
    const draft = ctx.unsavedDraft || loadUnsavedDraft(prefix);
    ctx.currentTemplateId = UNSAVED_TEMPLATE_ID;
    if (draft) {
      applyConfigToControls(prefix, draft);
    }
    updateTemplateToolbarUI(prefix);
    refreshStudioPreview(prefix, true);
    return;
  }
  const tpl = getAllPosterTemplates().find(x => x.id === val);
  if (!tpl) return;
  // Switching to a named template loads immediately while keeping unsavedDraft intact for undo.
  ctx.currentTemplateId = tpl.id;
  applyConfigToControls(prefix, tpl.config);
  updateTemplateToolbarUI(prefix);
  refreshStudioPreview(prefix, true);
}

async function saveCurrentAsTemplate(prefix) {
  const input = elByPrefix(prefix, "TemplateNameInput");
  const name = (input ? input.value : "").trim();
  if (!name) return;
  const ms = getMasterPosterSettings();
  const existingUser = (ms.templates || []).filter(tpl => !tpl.built_in);
  if (existingUser.length >= MAX_USER_TEMPLATES) {
    setActionStatus(t("maxUserTemplatesErr", { max: MAX_USER_TEMPLATES }), "err", false);
    return;
  }
  const slug = name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "") || "custom";
  const newId = `user-${slug}-${Date.now().toString(36)}`;
  const cfg = readStudioConfigFromControls(prefix);
  const nextTemplates = [...existingUser, { id: newId, name, built_in: false, config: cfg }];
  const payload = {
    schema_version: 2,
    enabled_by_default: ms.enabled_by_default,
    default_template_id: ms.default_template_id,
    default_config: ms.default_config,
    templates: nextTemplates
  };
  const cap = capPrefix(prefix);
  const btn = document.getElementById(`btn${cap}SaveTemplate`);
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/poster/settings?skip_job=1", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    });
    if (!res.ok) {
      setActionStatus(await res.text(), "err", false);
      return;
    }
    const data = await res.json();
    if (data && data.poster_settings) state.poster_settings = data.poster_settings;
    if (input) input.value = "";
    clearUnsavedDraft(prefix);
    studioCtx[prefix].currentTemplateId = newId;
    populatePosterTemplateSelect(elByPrefix("master", "TemplateSelect"), prefix === "master" ? newId : studioCtx.master.currentTemplateId, "master");
    populatePosterTemplateSelect(elByPrefix("studio", "TemplateSelect"), prefix === "studio" ? newId : studioCtx.studio.currentTemplateId, "studio");
    updateTemplateToolbarUI("master");
    updateTemplateToolbarUI("studio");
  } finally {
    updateTemplateToolbarUI(prefix);
  }
}

async function deleteSelectedTemplate(prefix) {
  const sel = elByPrefix(prefix, "TemplateSelect");
  if (!sel || !sel.value || sel.value === UNSAVED_TEMPLATE_ID) return;
  const tpl = getAllPosterTemplates().find(x => x.id === sel.value);
  if (!tpl || tpl.built_in) return;
  const ms = getMasterPosterSettings();
  const nextTemplates = (ms.templates || []).filter(x => !x.built_in && x.id !== tpl.id);
  const nextDefaultId = ms.default_template_id === tpl.id ? "nexus-standard" : ms.default_template_id;
  const nextDefaultCfg = ms.default_template_id === tpl.id ? getDefaultPosterConfig() : ms.default_config;
  const payload = {
    schema_version: 2,
    enabled_by_default: ms.enabled_by_default,
    default_template_id: nextDefaultId,
    default_config: nextDefaultCfg,
    templates: nextTemplates
  };
  const res = await apiFetch("api/poster/settings?skip_job=1", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload)
  });
  if (!res.ok) {
    setActionStatus(await res.text(), "err", false);
    return;
  }
  const data = await res.json();
  if (data && data.poster_settings) state.poster_settings = data.poster_settings;
  if (studioCtx[prefix].currentTemplateId === tpl.id) {
    studioCtx[prefix].currentTemplateId = nextDefaultId;
    const nextTpl = getAllPosterTemplates().find(x => x.id === nextDefaultId);
    if (nextTpl) {
      applyConfigToControls(prefix, nextTpl.config);
      refreshStudioPreview(prefix, true);
    }
  }
  populatePosterTemplateSelect(elByPrefix("master", "TemplateSelect"), studioCtx.master.currentTemplateId || nextDefaultId, "master");
  populatePosterTemplateSelect(elByPrefix("studio", "TemplateSelect"), studioCtx.studio.currentTemplateId || nextDefaultId, "studio");
  updateTemplateToolbarUI("master");
  updateTemplateToolbarUI("studio");
}

async function setSelectedAsGlobalDefault(prefix) {
  const sel = elByPrefix(prefix, "TemplateSelect");
  if (!sel || !sel.value || sel.value === UNSAVED_TEMPLATE_ID) return;
  const tpl = getAllPosterTemplates().find(x => x.id === sel.value);
  if (!tpl) return;
  const ms = getMasterPosterSettings();
  const payload = {
    schema_version: 2,
    enabled_by_default: prefix === "master"
      ? Boolean(document.getElementById("masterPosterEnabledDefault")?.checked)
      : ms.enabled_by_default,
    default_template_id: tpl.id,
    default_config: normalizeClientPosterConfig(tpl.config),
    templates: (ms.templates || []).filter(x => !x.built_in)
  };
  const res = await apiFetch("api/poster/settings", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload)
  });
  if (!res.ok) {
    setActionStatus(await res.text(), "err", false);
    return;
  }
  const data = await res.json();
  if (data && data.poster_settings) state.poster_settings = data.poster_settings;
  applyConfigToControls(prefix, tpl.config);
  updateTemplateToolbarUI("master");
  updateTemplateToolbarUI("studio");
  globalPosterEpoch++;
  patchAllActiveCardPosters();
  refreshStudioPreview(prefix, true);
  setActionStatus(`✓ ${t("masterSettingsSaved")}`, "ok", false);
  startJobPolling();
}

function setStudioAlign(prefix, align) {
  const ctx = studioCtx[prefix];
  ctx.align = align;
  const autoChk = elByPrefix(prefix, "AutoFitChk");
  if (autoChk) {
    autoChk.checked = align === "fit";
  }
  updateStudioVisibility(prefix);
  markStudioDirty(prefix);
  refreshStudioPreview(prefix, true);
}

function onAutoFitToggle(prefix, checked) {
  const ctx = studioCtx[prefix];
  if (checked) {
    ctx.align = "fit";
  } else if (ctx.align === "fit") {
    ctx.align = "left";
  }
  updateStudioVisibility(prefix);
  markStudioDirty(prefix);
  refreshStudioPreview(prefix, true);
}

function setStudioBgType(prefix, bgType) {
  studioCtx[prefix].bgType = bgType === "gradient" ? "gradient" : "artwork";
  updateStudioVisibility(prefix);
  markStudioDirty(prefix);
  refreshStudioPreview(prefix, true);
}

function resetStudioAutoArtwork(prefix) {
  studioCtx[prefix].artworkURL = "";
  studioCtx[prefix].bgType = "artwork";
  const strip = elByPrefix(prefix, "ArtworkStrip");
  if (strip) strip.querySelectorAll(".artwork-thumb-btn").forEach(b => b.classList.remove("selected"));
  updateStudioVisibility(prefix);
  markStudioDirty(prefix);
  refreshStudioPreview(prefix, true);
}

function getArtworkHintText(prefix) {
  return studioCtx[prefix].artworkMode === "palette"
    ? t("posterArtworkHintPalette")
    : t("posterArtworkHintBg");
}

function updateArtworkStatusHint(prefix) {
  const statusEl = elByPrefix(prefix, "ArtworkStatus");
  const strip = elByPrefix(prefix, "ArtworkStrip");
  if (!statusEl) return;
  if (strip && strip.children.length > 0) {
    statusEl.textContent = getArtworkHintText(prefix);
  }
}

function setArtworkClickMode(prefix, mode) {
  studioCtx[prefix].artworkMode = mode === "palette" ? "palette" : "bg";
  updateStudioVisibility(prefix);
  updateArtworkStatusHint(prefix);
}

async function onArtworkThumbClick(prefix, url, btnEl) {
  if (!url) return;
  const ctx = studioCtx[prefix];
  const statusEl = elByPrefix(prefix, "ArtworkStatus");
  const strip = elByPrefix(prefix, "ArtworkStrip");
  if (strip) strip.querySelectorAll(".artwork-thumb-btn").forEach(b => b.classList.remove("selected"));
  if (btnEl) btnEl.classList.add("selected");

  if (ctx.artworkMode === "bg") {
    ctx.artworkURL = url;
    ctx.bgType = "artwork";
    updateStudioVisibility(prefix);
    markStudioDirty(prefix);
    refreshStudioPreview(prefix, true);
    if (statusEl) statusEl.textContent = `✓ ${t("posterBgApplied")}`;
    return;
  }

  if (statusEl) statusEl.innerHTML = `${spinnerHTML()} ${escapeHtml(t("posterExtracting"))}`;
  try {
    const res = await apiFetch("api/poster/extract-colors", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ url })
    });
    if (!res.ok) throw new Error(await res.text());
    const colors = await res.json();
    if (colors && colors.primary_color) {
      elByPrefix(prefix, "PrimaryColorInput").value = colors.primary_color;
    }
    if (colors && colors.secondary_color) {
      elByPrefix(prefix, "SecondaryColorInput").value = colors.secondary_color;
    }
    ctx.bgType = "gradient";
    updateStudioVisibility(prefix);
    markStudioDirty(prefix);
    refreshStudioPreview(prefix, true);
    if (statusEl) statusEl.textContent = `✓ ${t("posterColorsApplied")}`;
  } catch (e) {
    if (statusEl) statusEl.textContent = e.message || t("requestFailed");
  }
}

function populateArtworkSourceSelect(prefix) {
  const sel = elByPrefix(prefix, "ArtworkSourceSelect");
  if (!sel) return;
  const ctx = studioCtx[prefix];
  const hasTmdb = isTMDBValid();
  const hint = hasTmdb ? "" : t("tmdbKeyRequiredHint");
  const curVal = ctx.artworkSource || "collection";

  let html = `<option value="collection">${escapeHtml(t("artworkSourceCollection"))}</option>`;
  html += `<option disabled>──────────</option>`;
  for (const g of TMDB_GENRES) {
    const val = `genre:${g.slug}`;
    const label = `${t(g.key)} (TMDb)`;
    html += `<option value="${escapeHtml(val)}"${hasTmdb ? "" : ` disabled title="${escapeHtml(hint)}"`}>${escapeHtml(label)}</option>`;
  }
  sel.innerHTML = html;
  sel.title = hint;
  if (!hasTmdb && curVal.startsWith("genre:")) {
    ctx.artworkSource = "collection";
  }
  sel.value = ctx.artworkSource || "collection";
}

function updateArtworkControlsAvailability(prefix) {
  const ctx = studioCtx[prefix];
  const hasTmdb = isTMDBValid();
  const hint = hasTmdb ? "" : t("tmdbKeyRequiredHint");

  const movieBtn = elByPrefix(prefix, "TmdbTypeMovie");
  const tvBtn = elByPrefix(prefix, "TmdbTypeTv");
  const searchInput = elByPrefix(prefix, "TmdbSearchInput");
  const sel = elByPrefix(prefix, "ArtworkSourceSelect");

  if (movieBtn) {
    movieBtn.disabled = !hasTmdb;
    movieBtn.classList.toggle("active", ctx.searchType !== "tv");
    movieBtn.title = hint;
  }
  if (tvBtn) {
    tvBtn.disabled = !hasTmdb;
    tvBtn.classList.toggle("active", ctx.searchType === "tv");
    tvBtn.title = hint;
  }
  if (searchInput) {
    searchInput.disabled = !hasTmdb;
    searchInput.placeholder = t("tmdbSearchTitlePlaceholder");
    searchInput.title = hint;
    if (!hasTmdb) {
      searchInput.value = "";
      ctx.selectedTitle = null;
      ctx.searchResults = [];
      closeArtworkSearchPopover(prefix);
    }
  }
  if (sel) {
    sel.title = hint;
  }
  updateActiveTitleChip(prefix);
}

function updateActiveTitleChip(prefix) {
  const ctx = studioCtx[prefix];
  const chip = elByPrefix(prefix, "ActiveTitleChip");
  const textEl = elByPrefix(prefix, "ActiveTitleText");
  if (!chip || !textEl) return;
  if (ctx.selectedTitle && ctx.selectedTitle.id) {
    const item = ctx.selectedTitle;
    const label = item.year ? `${item.title} (${item.year})` : item.title;
    textEl.textContent = label;
    chip.title = label;
    chip.classList.remove("hidden");
  } else {
    textEl.textContent = "";
    chip.classList.add("hidden");
  }
}

function closeArtworkSearchPopover(prefix) {
  const pop = elByPrefix(prefix, "TmdbSearchPopover");
  if (pop) pop.classList.add("hidden");
}

function closeAllArtworkSearchPopovers() {
  closeArtworkSearchPopover("master");
  closeArtworkSearchPopover("studio");
}

function setArtworkSearchType(prefix, mediaType) {
  if (!isTMDBValid()) return;
  const ctx = studioCtx[prefix];
  const nextType = mediaType === "tv" ? "tv" : "movie";
  if (ctx.searchType === nextType) return;
  ctx.searchType = nextType;
  updateArtworkControlsAvailability(prefix);
  const input = elByPrefix(prefix, "TmdbSearchInput");
  if (input && input.value.trim()) {
    runArtworkTitleSearch(prefix, input.value.trim());
  }
}

function onArtworkSourceChange(prefix, val) {
  const ctx = studioCtx[prefix];
  if (val && val.startsWith("genre:") && !isTMDBValid()) {
    const sel = elByPrefix(prefix, "ArtworkSourceSelect");
    if (sel) sel.value = "collection";
    return;
  }
  ctx.selectedTitle = null;
  ctx.artworkSource = val || "collection";
  updateActiveTitleChip(prefix);
  closeArtworkSearchPopover(prefix);
  loadArtworkStrip(prefix, ctx.listId, false);
}

function clearArtworkTitleSearch(prefix) {
  const ctx = studioCtx[prefix];
  ctx.selectedTitle = null;
  const input = elByPrefix(prefix, "TmdbSearchInput");
  if (input) input.value = "";
  updateActiveTitleChip(prefix);
  closeArtworkSearchPopover(prefix);
  loadArtworkStrip(prefix, ctx.listId, false);
}

function onArtworkSearchFocus(prefix) {
  if (!isTMDBValid()) return;
  const ctx = studioCtx[prefix];
  const input = elByPrefix(prefix, "TmdbSearchInput");
  const q = (input ? input.value : "").trim();
  if (q && Array.isArray(ctx.searchResults) && ctx.searchResults.length > 0) {
    renderArtworkSearchPopover(prefix);
  } else if (q) {
    runArtworkTitleSearch(prefix, q);
  }
}

function onArtworkSearchKeydown(ev, prefix) {
  if (ev.key === "Escape") {
    ev.stopPropagation();
    closeArtworkSearchPopover(prefix);
  } else if (ev.key === "Enter") {
    ev.preventDefault();
    const input = elByPrefix(prefix, "TmdbSearchInput");
    const q = (input ? input.value : "").trim();
    if (q) runArtworkTitleSearch(prefix, q);
  }
}

function onArtworkSearchInput(prefix) {
  if (!isTMDBValid()) return;
  const ctx = studioCtx[prefix];
  if (ctx.searchTimer) {
    clearTimeout(ctx.searchTimer);
    ctx.searchTimer = null;
  }
  const input = elByPrefix(prefix, "TmdbSearchInput");
  const q = (input ? input.value : "").trim();
  if (!q) {
    ctx.searchResults = [];
    closeArtworkSearchPopover(prefix);
    return;
  }
  ctx.searchTimer = setTimeout(() => {
    ctx.searchTimer = null;
    runArtworkTitleSearch(prefix, q);
  }, 250);
}

async function runArtworkTitleSearch(prefix, query) {
  if (!isTMDBValid() || !query) return;
  const ctx = studioCtx[prefix];
  const pop = elByPrefix(prefix, "TmdbSearchPopover");
  if (!pop) return;
  const token = ++ctx.searchToken;
  pop.innerHTML = `<div class="artwork-search-msg">${spinnerHTML()} ${escapeHtml(t("tmdbSearchLoading"))}</div>`;
  pop.classList.remove("hidden");
  try {
    const res = await apiFetch(`api/tmdb/search?type=${encodeURIComponent(ctx.searchType)}&q=${encodeURIComponent(query)}`);
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (token !== ctx.searchToken) return;
    ctx.searchResults = Array.isArray(data && data.results) ? data.results.slice(0, 10) : [];
    renderArtworkSearchPopover(prefix);
  } catch (e) {
    if (token !== ctx.searchToken) return;
    pop.innerHTML = `<div class="artwork-search-msg">${escapeHtml(e.message || t("requestFailed"))}</div>`;
    pop.classList.remove("hidden");
  }
}

function renderArtworkSearchPopover(prefix) {
  const ctx = studioCtx[prefix];
  const pop = elByPrefix(prefix, "TmdbSearchPopover");
  if (!pop) return;
  const items = Array.isArray(ctx.searchResults) ? ctx.searchResults : [];
  if (items.length === 0) {
    pop.innerHTML = `<div class="artwork-search-msg">${escapeHtml(t("tmdbSearchEmpty"))}</div>`;
    pop.classList.remove("hidden");
    return;
  }
  pop.innerHTML = items.map((item, idx) => {
    const thumb = item.poster_url
      ? `<img class="artwork-search-thumb" src="${escapeHtml(item.poster_url)}" alt="" loading="eager" />`
      : `<span class="artwork-search-thumb empty">🎬</span>`;
    const yr = item.year ? `<span class="artwork-search-year">${escapeHtml(String(item.year))}</span>` : "";
    return `<button type="button" class="artwork-search-item" role="option" onclick="selectArtworkSearchTitle('${prefix}', ${idx})">${thumb}<span class="artwork-search-meta"><span class="artwork-search-title">${escapeHtml(item.title)}</span>${yr}</span></button>`;
  }).join("");
  pop.classList.remove("hidden");
}

function selectArtworkSearchTitle(prefix, index) {
  const ctx = studioCtx[prefix];
  const item = Array.isArray(ctx.searchResults) ? ctx.searchResults[index] : null;
  if (!item || !item.id) return;
  ctx.selectedTitle = {
    id: item.id,
    type: item.type || ctx.searchType || "movie",
    title: item.title,
    year: item.year || 0
  };
  updateActiveTitleChip(prefix);
  closeArtworkSearchPopover(prefix);
  loadArtworkStrip(prefix, ctx.listId, false);
}

async function loadArtworkStrip(prefix, listId, shuffle = false) {
  const strip = elByPrefix(prefix, "ArtworkStrip");
  const statusEl = elByPrefix(prefix, "ArtworkStatus");
  const shuffleBtn = document.getElementById(`btn${capPrefix(prefix)}ShuffleArtwork`);
  if (!strip) return;

  const ctx = studioCtx[prefix];
  const token = ++stripLoadTokens[prefix];
  const hasExisting = strip.children.length > 0;
  if (!hasExisting && statusEl) {
    statusEl.innerHTML = `${spinnerHTML()} ${escapeHtml(t("posterArtworkLoading"))}`;
  }
  if (shuffleBtn) shuffleBtn.disabled = true;

  try {
    let endpoint;
    if (ctx.selectedTitle && ctx.selectedTitle.id && isTMDBValid()) {
      endpoint = `api/tmdb/title-posters?type=${encodeURIComponent(ctx.selectedTitle.type)}&tmdb_id=${Number(ctx.selectedTitle.id)}&shuffle=${shuffle ? "1" : "0"}`;
    } else if (ctx.artworkSource && ctx.artworkSource.startsWith("genre:") && isTMDBValid()) {
      endpoint = `api/poster/artwork?list_id=${Number(listId)}&source=${encodeURIComponent(ctx.artworkSource)}&shuffle=${shuffle ? "1" : "0"}`;
    } else {
      endpoint = `api/poster/artwork?list_id=${Number(listId)}&shuffle=${shuffle ? "1" : "0"}`;
    }
    const res = await apiFetch(endpoint);
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    const urls = Array.isArray(data && data.urls) ? data.urls.slice(0, 18) : [];
    const total = Number(data && data.total) || urls.length;
    if (token !== stripLoadTokens[prefix]) return;
    if (prefix === "studio" && activePosterListId !== listId) return;

    if (urls.length === 0) {
      requestAnimationFrame(() => {
        if (token !== stripLoadTokens[prefix]) return;
        strip.innerHTML = "";
        if (statusEl) statusEl.textContent = t("posterArtworkEmpty");
        if (shuffleBtn) shuffleBtn.disabled = true;
      });
      return;
    }

    // Preload all 18 thumbnails in memory before swapping DOM in one animation frame (zero flicker).
    await Promise.all(urls.map(u => preloadImageURL(u, 4500)));
    if (token !== stripLoadTokens[prefix]) return;
    if (prefix === "studio" && activePosterListId !== listId) return;

    const activeUrl = studioCtx[prefix].artworkURL;
    requestAnimationFrame(() => {
      if (token !== stripLoadTokens[prefix]) return;
      if (strip.children.length === urls.length) {
        const btns = strip.querySelectorAll(".artwork-thumb-btn");
        urls.forEach((u, idx) => {
          const btn = btns[idx];
          if (!btn) return;
          btn.dataset.artworkUrl = u;
          btn.classList.toggle("selected", Boolean(activeUrl) && activeUrl === u);
          const img = btn.querySelector("img");
          if (img && img.src !== u) {
            img.src = u;
          }
        });
      } else {
        strip.innerHTML = urls.map(u => {
          const safeU = escapeHtml(u);
          const isSel = activeUrl && activeUrl === u ? " selected" : "";
          return `<button type="button" class="artwork-thumb-btn${isSel}" data-artwork-url="${safeU}" onclick="onArtworkThumbClick('${prefix}', this.dataset.artworkUrl, this)"><img src="${safeU}" alt="" loading="eager" decoding="async" /></button>`;
        }).join("");
      }
      if (statusEl) statusEl.textContent = getArtworkHintText(prefix);
      if (shuffleBtn) shuffleBtn.disabled = total <= 1;
    });
  } catch (_) {
    if (token !== stripLoadTokens[prefix]) return;
    if (!hasExisting && statusEl) statusEl.textContent = t("posterArtworkEmpty");
    if (shuffleBtn) shuffleBtn.disabled = false;
  }
}

function shuffleArtwork(prefix) {
  loadArtworkStrip(prefix, studioCtx[prefix].listId, true);
}

function onPosterStudioInput(prefix) {
  if (prefix === "studio") {
    const txtEl = document.getElementById("posterTextInput");
    const autoEl = document.getElementById("posterAutoTitleChk");
    if (document.activeElement === txtEl && autoEl && autoEl.checked) {
      autoEl.checked = false;
    } else if (document.activeElement === autoEl && autoEl && autoEl.checked && activePosterListId !== null) {
      if (txtEl) txtEl.value = getEffectiveRuleTitle(activePosterListId, getRule(activePosterListId));
    }
  }
  markStudioDirty(prefix);
  refreshStudioPreview(prefix, false);
}

function refreshStudioPreview(prefix, immediate = false) {
  const ctx = studioCtx[prefix];
  if (ctx.timer) clearTimeout(ctx.timer);
  const listId = ctx.listId;
  const run = async () => {
    const token = ++ctx.token;
    const cfg = readStudioConfigFromControls(prefix);
    let payload;
    if (prefix === "master") {
      payload = {
        list_id: 0,
        text: "Nexus Collection",
        config: cfg,
        sync_enabled: true,
        auto_sync_library: state.auto_sync_on_event !== false
      };
    } else {
      if (activePosterListId === null) return;
      const rule = getRule(listId);
      const autoTitle = Boolean(document.getElementById("posterAutoTitleChk")?.checked);
      const rawTxt = (document.getElementById("posterTextInput")?.value || "").trim();
      const effectiveTxt = autoTitle ? getEffectiveRuleTitle(listId, rule) : (rawTxt || getEffectiveRuleTitle(listId, rule));
      payload = {
        list_id: listId,
        text: effectiveTxt,
        poster_text: autoTitle ? "" : rawTxt,
        poster_auto_title: autoTitle,
        poster_use_default: false,
        config: cfg,
        sync_enabled: Boolean(rule.enabled),
        auto_sync_library: state.auto_sync_on_event !== false
      };
    }

    try {
      const objUrl = await fetchPosterPreviewBlobURL(payload);
      if (token !== ctx.token) {
        URL.revokeObjectURL(objUrl);
        return;
      }
      const img = document.getElementById(prefix === "master" ? "masterPreviewImg" : "posterPreviewImg");
      if (img) img.src = objUrl;
      if (ctx.objURL) URL.revokeObjectURL(ctx.objURL);
      ctx.objURL = objUrl;
    } catch (_) {}
  };
  if (immediate) {
    run();
  } else {
    ctx.timer = setTimeout(run, 90);
  }
}

function updateMasterFooterButtons() {
  const saveBtn = document.getElementById("btnMasterSettingsSave");
  const cancelBtn = document.getElementById("btnMasterSettingsCancel");
  const showSave = activeMasterTab === "poster" || activeMasterTab === "providers" || activeMasterTab === "datetime";
  if (saveBtn) saveBtn.classList.toggle("hidden", !showSave);
  if (cancelBtn) cancelBtn.textContent = showSave ? t("cancelBtn") : t("logClose");
}

function switchProviderSubTab(tab) {
  const buttons = Array.from(document.querySelectorAll("#providersSubNav [data-provider-tab]"));
  const validTabs = buttons.map(b => b.getAttribute("data-provider-tab")).filter(Boolean);
  const next = validTabs.includes(tab) ? tab : (validTabs[0] || "tmdb");
  activeProviderSubTab = next;
  for (const btn of buttons) {
    const isAct = btn.getAttribute("data-provider-tab") === next;
    btn.classList.toggle("active", isAct);
    btn.setAttribute("aria-selected", String(isAct));
  }
  const panes = Array.from(document.querySelectorAll("#masterPanelProviders [data-provider-pane]"));
  for (const pane of panes) {
    const isAct = pane.getAttribute("data-provider-pane") === next;
    pane.classList.toggle("hidden", !isAct);
  }
  if (next === "tmdb") {
    populateTMDBSettingsUI();
  }
}

function switchMasterTab(tab) {
  const normalizedTab = tab === "tmdb" ? "providers" : tab;
  const validTabs = ["general", "datetime", "uilanguage", "poster", "providers", "automate", "scheduler", "status", "logs", "whatsnew", "github", "about"];
  const valid = validTabs.includes(normalizedTab) ? normalizedTab : "poster";
  activeMasterTab = valid;
  closeEmojiPickerPopover();

  const tabMap = {
    general: ["masterTabGeneral", "masterPanelGeneral"],
    datetime: ["masterTabDateTime", "masterPanelDateTime"],
    uilanguage: ["masterTabUiLanguage", "masterPanelUiLanguage"],
    poster: ["masterTabPoster", "masterPanelPoster"],
    providers: ["masterTabProviders", "masterPanelProviders"],
    automate: ["masterTabAutomate", "masterPanelAutomate"],
    scheduler: ["masterTabScheduler", "masterPanelScheduler"],
    status: ["masterTabStatus", "masterPanelStatus"],
    logs: ["masterTabLogs", "masterPanelLogs"],
    whatsnew: ["masterTabWhatsNew", "masterPanelWhatsNew"],
    github: ["masterTabGithub", "masterPanelGithub"],
    about: ["masterTabAbout", "masterPanelAbout"]
  };
  for (const [key, [btnId, panelId]] of Object.entries(tabMap)) {
    const isAct = key === valid;
    document.getElementById(btnId)?.classList.toggle("active", isAct);
    document.getElementById(panelId)?.classList.toggle("hidden", !isAct);
  }
  if (valid === "general") renderGeneralPanel();
  if (valid === "datetime") populateDateTimeSettingsUI();
  if (valid === "uilanguage") renderUiBackdropControls();
  if (valid === "providers") switchProviderSubTab(activeProviderSubTab);
  if (valid === "automate") {
    renderAutomatePanel();
    startAutomateLiveTimers();
  } else {
    stopAutomateLiveTimers();
  }
  if (valid === "scheduler") renderSchedulerPanel();
  if (valid === "status") renderStatusPanel();
  if (valid === "logs") {
    renderLogsHeaderDebugSwitch();
    updateLogRunFilterChip();
    loadLogs();
  }
  if (valid === "whatsnew") loadWhatsNewSection();
  if (valid === "github") ensureIssueLogPreviewOpen();
  if (valid === "about") populateAboutPanel();
  updateMasterFooterButtons();
}

function getScheduleIntervalLabel(mins) {
  const map = {
    0: "kpiSchedManual",
    30: "schedEvery30m",
    60: "schedEvery1h",
    120: "schedEvery2h",
    180: "schedEvery3h",
    240: "schedEvery4h",
    300: "schedEvery5h",
    360: "schedEvery6h",
    720: "schedEvery12h",
    1440: "schedEvery24h"
  };
  return t(map[mins] || "schedEvery1h");
}

function renderSchedulerPanel() {
  const sc = state.scheduler || {};
  const currentMins = typeof sc.interval_minutes === "number" ? sc.interval_minutes : 60;

  const banner = document.getElementById("schedulerTakeoverBanner");
  if (banner) banner.classList.add("hidden");
  const card = document.getElementById("schedulerControlsCard");
  if (card) card.classList.remove("disabled-card");

  const badge = document.getElementById("schedulerStatusBadge");
  if (badge) {
    badge.textContent = getScheduleIntervalLabel(currentMins);
  }

  const sel = document.getElementById("schedulerIntervalSelect");
  if (sel) {
    const options = [0, 30, 60, 120, 180, 240, 300, 360, 720, 1440];
    sel.innerHTML = options.map(mins =>
      `<option value="${mins}" ${currentMins === mins ? "selected" : ""}>${escapeHtml(getScheduleIntervalLabel(mins))}</option>`
    ).join("");
    sel.disabled = false;
  }

  const nextEl = document.getElementById("schedulerNextRunText");
  if (nextEl) {
    if (currentMins === 0) {
      nextEl.textContent = t("kpiSchedManual");
    } else {
      nextEl.textContent = sc.next_run_at ? formatDateTime(sc.next_run_at) : "—";
    }
  }

  const lastEl = document.getElementById("schedulerLastRunText");
  if (lastEl) {
    if (state.last_full_sync) {
      let trigLabel = t("kpiLastSyncManual");
      if (state.last_sync_trigger === "scheduled") trigLabel = t("kpiLastSyncScheduled");
      else if (state.last_sync_trigger === "event") trigLabel = t("kpiLastSyncEvent");
      lastEl.textContent = `${formatDateTime(state.last_full_sync)} (${trigLabel})`;
    } else {
      lastEl.textContent = t("kpiLastSyncNever");
    }
  }

  const syncBtn = document.getElementById("btnSchedulerSyncNow");
  if (syncBtn) {
    syncBtn.disabled = Boolean(state.job && state.job.running);
  }
}

function updateAutomateLabTabVisibility() {
  const debugSim = isDebugSimulateEnabled();
  const labTab = document.getElementById("automateSubTabLab");
  if (labTab) {
    labTab.classList.toggle("hidden", !debugSim);
  }
  const histLabPill = document.getElementById("histFilterLab");
  if (histLabPill) {
    histLabPill.classList.toggle("hidden", !debugSim);
  }
  if (!debugSim && activeAutomateSubTab === "lab") {
    activeAutomateSubTab = "lists";
  }
  if (!debugSim && activeAutomateHistoryFilter === "simulated") {
    activeAutomateHistoryFilter = "all";
    document.getElementById("histFilterAll")?.classList.add("active");
    document.getElementById("histFilterLab")?.classList.remove("active");
  }
}

function switchAutomateSubTab(subTab) {
  const debugSim = isDebugSimulateEnabled();
  const allowed = debugSim ? ["lists", "config", "history", "lab"] : ["lists", "config", "history"];
  activeAutomateSubTab = allowed.includes(subTab) ? subTab : "lists";
  updateAutomateLabTabVisibility();

  const tabPairs = [
    ["lists", "automateSubTabLists", "automateListsPane"],
    ["config", "automateSubTabConfig", "automateConfigPane"],
    ["history", "automateSubTabHistory", "automateHistoryPane"],
    ["lab", "automateSubTabLab", "automateLabPane"]
  ];
  for (const [key, btnId, paneId] of tabPairs) {
    const act = activeAutomateSubTab === key;
    document.getElementById(btnId)?.classList.toggle("active", act);
    document.getElementById(btnId)?.setAttribute("aria-selected", String(act));
    document.getElementById(paneId)?.classList.toggle("hidden", !act);
  }

  if (activeAutomateSubTab === "lists") {
    renderAutomateListsTab();
  } else if (activeAutomateSubTab === "config") {
    populateArrConfigUI();
  } else if (activeAutomateSubTab === "history") {
    renderAutomateHistoryTab();
  } else if (activeAutomateSubTab === "lab") {
    renderAutomateLabTab();
  }
  autoResolveArrConfigProbes();
}

function renderAutomateDryRunCard() {
  const card = document.getElementById("automateDryRunCard");
  if (!card) return;
  const debugSim = isDebugSimulateEnabled();
  card.classList.toggle("hidden", !debugSim);
  if (!debugSim) return;

  const dryOn = Boolean(state.automate_dry_run);
  card.classList.toggle("live-mode", !dryOn);
  const sw = document.getElementById("swAutomateDryRun");
  if (sw) {
    sw.classList.toggle("on", dryOn);
    sw.setAttribute("aria-checked", String(dryOn));
  }
  const badge = document.getElementById("automateDryRunBadge");
  if (badge) {
    badge.textContent = dryOn ? t("automateDryRunOn") : t("automateDryRunOff");
    badge.classList.toggle("warn", dryOn);
    badge.classList.toggle("ok", !dryOn);
  }
}

async function toggleAutomateDryRun() {
  if (!isDebugSimulateEnabled()) return;
  const prev = Boolean(state.automate_dry_run);
  const next = !prev;
  state.automate_dry_run = next;
  renderAutomateDryRunCard();
  try {
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ automate_dry_run: next })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    const data = await res.json();
    if (typeof data.automate_dry_run === "boolean") {
      state.automate_dry_run = data.automate_dry_run;
    }
    renderAutomateDryRunCard();
    if (isLogsPanelOpen()) {
      await loadLogs();
    }
  } catch (e) {
    state.automate_dry_run = prev;
    renderAutomateDryRunCard();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function renderAutomatePanel() {
  renderAutomateDryRunCard();
  updateAutomateLabTabVisibility();
  switchAutomateSubTab(activeAutomateSubTab);
}

function getEffectiveArrProbe(kind) {
  const srv = state && state[kind];
  return arrLiveProbes[kind] || (srv && srv.probe) || null;
}

function populateArrSelectOptions(kind, selectedProfileId, selectedRootFolder) {
  const cap = kind === "sonarr" ? "Sonarr" : "Radarr";
  const profSel = document.getElementById(`${kind}DefaultProfileSelect`);
  const rootSel = document.getElementById(`${kind}DefaultRootSelect`);
  const probe = getEffectiveArrProbe(kind);
  const profiles = (probe && Array.isArray(probe.quality_profiles)) ? probe.quality_profiles : [];
  const roots = (probe && Array.isArray(probe.root_folders)) ? probe.root_folders : [];

  if (profSel) {
    const opts = [`<option value="0">${escapeHtml(t("arrSelectPlaceholder"))}</option>`];
    let foundSel = false;
    for (const p of profiles) {
      const sel = Number(selectedProfileId) === Number(p.id);
      if (sel) foundSel = true;
      opts.push(`<option value="${Number(p.id)}" ${sel ? "selected" : ""}>${escapeHtml(p.name)}</option>`);
    }
    if (!foundSel && Number(selectedProfileId) > 0) {
      opts.push(`<option value="${Number(selectedProfileId)}" selected>#${Number(selectedProfileId)}</option>`);
    }
    profSel.innerHTML = opts.join("");
  }

  if (rootSel) {
    const opts = [`<option value="">${escapeHtml(t("arrSelectPlaceholder"))}</option>`];
    let foundRoot = false;
    for (const rf of roots) {
      const sel = selectedRootFolder && selectedRootFolder === rf.path;
      if (sel) foundRoot = true;
      opts.push(`<option value="${escapeHtml(rf.path)}" ${sel ? "selected" : ""}>${escapeHtml(rf.path)}</option>`);
    }
    if (!foundRoot && selectedRootFolder) {
      opts.push(`<option value="${escapeHtml(selectedRootFolder)}" selected>${escapeHtml(selectedRootFolder)}</option>`);
    }
    rootSel.innerHTML = opts.join("");
  }
  void cap;
}

function updateArrStatusDisplay(kind, probe, errorText = "") {
  const badge = document.getElementById(`${kind}ConnBadge`);
  const detail = document.getElementById(`${kind}TestDetail`);
  const srv = (state && state[kind]) || {};
  const label = kind === "sonarr" ? "Sonarr" : "Radarr";
  const itemWord = kind === "sonarr" ? t("arrSeriesWord") : t("arrMoviesWord");

  if (badge) {
    badge.classList.remove("conn-ok", "conn-err");
    if (errorText) {
      badge.textContent = t("arrConnFailed");
      badge.classList.add("conn-err");
    } else if (probe && probe.connected) {
      badge.textContent = t("arrConnConnectedBadge", {
        server: label,
        version: probe.version || "v3",
        count: Number(probe.indexed_count || 0).toLocaleString(currentLang),
        media: itemWord
      });
      badge.classList.add("conn-ok");
    } else if (srv.has_api_key && srv.url) {
      badge.textContent = t("arrConnSaved");
    } else {
      badge.textContent = t("statusNotConfigured");
    }
  }
  if (detail) {
    detail.classList.remove("ok", "err");
    if (errorText) {
      detail.textContent = errorText;
      detail.classList.add("err");
    } else if (probe && probe.connected) {
      const tagState = probe.has_nexus_tag ? t("arrTagFound") : t("arrTagWillApply");
      detail.textContent = tagState;
      detail.classList.add("ok");
    } else {
      detail.textContent = "";
    }
  }
}

function populateGlobalLimitSelect(selectId, selectedVal) {
  const sel = document.getElementById(selectId);
  if (!sel) return;
  const val = Math.max(1, Math.min(25, Number(selectedVal || 10) || 10));
  const opts = [];
  for (let i = 1; i <= 25; i++) {
    opts.push(`<option value="${i}" ${i === val ? "selected" : ""}>${i}</option>`);
  }
  sel.innerHTML = opts.join("");
}

function parseHHMMToMinutes(raw) {
  const m = /^(\d{2}):(\d{2})$/.exec(String(raw || "").trim());
  if (!m) return null;
  const hh = Number(m[1]);
  const mm = Number(m[2]);
  if (hh < 0 || hh > 23 || mm < 0 || mm > 59) return null;
  return hh * 60 + mm;
}

function updateQuietHoursHint() {
  const startVal = document.getElementById("quietHoursStartInput")?.value || "15:00";
  const endVal = document.getElementById("quietHoursEndInput")?.value || "00:00";
  const hintEl = document.getElementById("quietHoursValidationHint");
  if (!hintEl) return;
  const s = parseHHMMToMinutes(startVal);
  const e = parseHHMMToMinutes(endVal);
  if (s === null || e === null) {
    hintEl.classList.add("err");
    hintEl.textContent = t("automateQuietInvalidFmt");
    return;
  }
  const mins = (e - s + 1440) % 1440;
  const hrs = (mins / 60).toFixed(mins % 60 === 0 ? 0 : 1);
  if (mins < 180 || mins > 540) {
    hintEl.classList.add("err");
    hintEl.textContent = t("automateQuietInvalidDur", { hours: hrs });
  } else {
    hintEl.classList.remove("err");
    hintEl.textContent = t("automateQuietValidDur", { hours: hrs });
  }
}

function populateSiloProfilesDropdown() {
  const sel = document.getElementById("watchedProfileSelect");
  const noteEl = document.getElementById("watchedProfileNote");
  const profiles = Array.isArray(state?.automate_silo_profiles) ? state.automate_silo_profiles : [];
  const ws = state?.automate_watched || {};
  const mode = document.getElementById("watchedModeSelect")?.value || ws.mode || "admin_only";

  if (sel) {
    if (profiles.length === 0) {
      sel.innerHTML = `<option value="">${escapeHtml(t("automateProfilesNone"))}</option>`;
    } else {
      const selectedId = ws.selected_profile_id || "";
      sel.innerHTML = profiles.map(p => {
        const cap = p.same_account ? t("automateProfileSameAcct") : t("automateProfileExtAcct");
        const label = `${p.username} / ${p.profile_name} (${cap})`;
        return `<option value="${escapeHtml(p.profile_id)}" ${selectedId === p.profile_id ? "selected" : ""}>${escapeHtml(label)}</option>`;
      }).join("");
    }
  }
  if (noteEl) {
    if (mode === "all_profiles") {
      noteEl.textContent = t("automateWatchedNoteAll");
    } else if (mode === "single_profile") {
      noteEl.textContent = t("automateWatchedNoteSingle");
    } else {
      noteEl.textContent = t("automateWatchedNoteAdmin");
    }
  }
}

function onWatchedModeChange(mode) {
  const profWrap = document.getElementById("watchedProfileField");
  if (profWrap) {
    profWrap.classList.toggle("hidden", mode !== "single_profile");
  }
  populateSiloProfilesDropdown();
}

async function refreshSiloProfilesUI() {
  const btn = document.getElementById("btnRefreshSiloProfiles");
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/automate/silo-profiles");
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    state.automate_silo_profiles = Array.isArray(data?.profiles) ? data.profiles : [];
    populateSiloProfilesDropdown();
    setActionStatus(`✓ ${t("automateProfilesRefreshed", { count: state.automate_silo_profiles.length })}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function saveAutomatePacerConfig() {
  const btn = document.getElementById("btnSavePacerConfig");
  const settle = Number(document.getElementById("pacerSettleMinutesSelect")?.value || 25);
  const pauseEnabled = Boolean(document.getElementById("quietHoursEnabledChk")?.checked);
  const startLocal = (document.getElementById("quietHoursStartInput")?.value || "15:00").trim();
  const endLocal = (document.getElementById("quietHoursEndInput")?.value || "00:00").trim();
  const sMin = parseHHMMToMinutes(startLocal);
  const eMin = parseHHMMToMinutes(endLocal);
  const dur = (sMin !== null && eMin !== null) ? ((eMin - sMin + 1440) % 1440) : -1;
  if (dur < 180 || dur > 540) {
    updateQuietHoursHint();
    setActionStatus(t("automateQuietInvalidDur", { hours: dur >= 0 ? (dur / 60).toFixed(1) : "?" }), "err", false);
    return;
  }
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        automate_config: {
          settle_minutes: settle,
          pause_enabled: pauseEnabled,
          pause_start_local: startLocal,
          pause_end_local: endLocal
        }
      })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.automate_config) state.automate_config = data.automate_config;
    await loadState(false, { skipJobPollKick: true });
    setActionStatus(`✓ ${t("automatePacerSaved")}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function saveAutomateWatchedConfig() {
  const btn = document.getElementById("btnSaveWatchedConfig");
  const mode = (document.getElementById("watchedModeSelect")?.value || "admin_only").trim();
  const selProf = (document.getElementById("watchedProfileSelect")?.value || "").trim();
  const graceMinutes = Number(document.getElementById("watchedGraceSelect")?.value ?? 1440);
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        automate_watched: {
          mode,
          selected_profile_id: selProf,
          grace_period_minutes: graceMinutes,
          grace_period_hours: Math.floor(graceMinutes / 60)
        }
      })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.automate_watched) state.automate_watched = data.automate_watched;
    setActionStatus(`✓ ${t("automateWatchedSaved")}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function populateArrConfigUI() {
  for (const kind of ["radarr", "sonarr"]) {
    const srv = (state && state[kind]) || {};
    arrClearKeyFlags[kind] = false;
    const enChk = document.getElementById(`${kind}EnabledChk`);
    const urlIn = document.getElementById(`${kind}UrlInput`);
    const sslChk = document.getElementById(`${kind}InsecureSslChk`);
    const keyIn = document.getElementById(`${kind}ApiKeyInput`);
    const clrBtn = document.getElementById(`btn${kind === "sonarr" ? "Sonarr" : "Radarr"}ClearKey`);

    if (enChk) enChk.checked = Boolean(srv.enabled);
    if (urlIn) urlIn.value = srv.url || "";
    if (sslChk) sslChk.checked = Boolean(srv.allow_insecure_ssl);
    if (keyIn) {
      keyIn.value = "";
      keyIn.placeholder = srv.has_api_key ? t("arrApiKeySavedPlaceholder") : t("arrApiKeyPlaceholder");
    }
    if (clrBtn) clrBtn.classList.toggle("hidden", !srv.has_api_key);

    if (kind === "radarr") {
      populateGlobalLimitSelect("radarrGlobalDailyLimitSelect", srv.global_daily_movie_limit || 10);
    } else {
      populateGlobalLimitSelect("sonarrGlobalDailyLimitSelect", srv.global_daily_show_limit || 10);
    }

    const probe = getEffectiveArrProbe(kind);
    populateArrSelectOptions(kind, srv.default_quality_profile_id || 0, srv.default_root_folder || "");
    updateArrStatusDisplay(kind, probe, probe && !probe.connected ? (probe.error || "") : "");
  }

  const autoCfg = state?.automate_config || {};
  const minDiskEl = document.getElementById("radarrMinDiskInput");
  if (minDiskEl) {
    minDiskEl.value = typeof autoCfg.min_free_disk_gb === "number" ? autoCfg.min_free_disk_gb : 100;
  }
  const settleEl = document.getElementById("pacerSettleMinutesSelect");
  if (settleEl) {
    settleEl.value = String(autoCfg.settle_minutes || 25);
  }
  const qChk = document.getElementById("quietHoursEnabledChk");
  if (qChk) qChk.checked = Boolean(autoCfg.pause_enabled);
  const qStart = document.getElementById("quietHoursStartInput");
  if (qStart) qStart.value = autoCfg.pause_start_local || "15:00";
  const qEnd = document.getElementById("quietHoursEndInput");
  if (qEnd) qEnd.value = autoCfg.pause_end_local || "00:00";
  updateQuietHoursHint();

  const ws = state?.automate_watched || {};
  const wMode = document.getElementById("watchedModeSelect");
  if (wMode) wMode.value = ws.mode || "admin_only";
  populateGracePeriodSelectOptions();
  const wGrace = document.getElementById("watchedGraceSelect");
  if (wGrace) {
    const mins = typeof ws.grace_period_minutes === "number"
      ? ws.grace_period_minutes
      : (typeof ws.grace_period_hours === "number" ? ws.grace_period_hours * 60 : 1440);
    wGrace.value = String(mins);
  }
  onWatchedModeChange(ws.mode || "admin_only");

  const disableCard = document.getElementById("automateDisableGlobalCard");
  const disableChk = document.getElementById("chkDisableGlobalQuota");
  const debugSim = isDebugSimulateEnabled();
  if (disableCard) {
    disableCard.classList.toggle("hidden", !debugSim);
  }
  if (disableChk) {
    disableChk.checked = debugSim && Boolean(state && state.disable_global_quota);
  }
}

async function autoResolveArrConfigProbes() {
  if (automateAutoProbeInFlight || !state) return;
  const targets = ["radarr", "sonarr"].filter(kind => {
    const srv = state[kind];
    return srv && srv.has_api_key && srv.url && !getEffectiveArrProbe(kind);
  });
  if (targets.length === 0) return;
  automateAutoProbeInFlight = true;
  try {
    await loadState(false, { skipJobPollKick: true, refreshArrConfig: true });
    for (const kind of targets) {
      const srv = state[kind];
      if (srv && srv.has_api_key && srv.url && !getEffectiveArrProbe(kind)) {
        try {
          const res = await apiFetch(`api/automate/${kind}/test`, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: "{}"
          });
          if (res.ok) {
            const data = await res.json();
            if (data && data.probe) {
              arrLiveProbes[kind] = data.probe;
            }
          }
        } catch (_) {}
      }
    }
    if (activeMasterTab === "automate") {
      if (activeAutomateSubTab === "config") {
        populateArrConfigUI();
      } else if (activeAutomateSubTab === "lists") {
        patchAutomateListsSelectOptions();
      }
    }
  } finally {
    automateAutoProbeInFlight = false;
  }
}

async function toggleDisableGlobalQuota(checked) {
  if (!isDebugSimulateEnabled()) return;
  const prev = Boolean(state.disable_global_quota);
  state.disable_global_quota = Boolean(checked);
  renderAutomateGlobalQuotaBadge();
  try {
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ disable_global_quota: Boolean(checked) })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    const data = await res.json();
    if (typeof data.disable_global_quota === "boolean") {
      state.disable_global_quota = data.disable_global_quota;
    }
    const chk = document.getElementById("chkDisableGlobalQuota");
    if (chk) chk.checked = Boolean(state.disable_global_quota);
    renderAutomateGlobalQuotaBadge();
  } catch (e) {
    state.disable_global_quota = prev;
    const chk = document.getElementById("chkDisableGlobalQuota");
    if (chk) chk.checked = prev;
    renderAutomateGlobalQuotaBadge();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function clearArrApiKey(kind) {
  arrClearKeyFlags[kind] = true;
  const keyIn = document.getElementById(`${kind}ApiKeyInput`);
  if (keyIn) {
    keyIn.value = "";
    keyIn.placeholder = t("arrApiKeyPlaceholder");
  }
  const clrBtn = document.getElementById(`btn${kind === "sonarr" ? "Sonarr" : "Radarr"}ClearKey`);
  if (clrBtn) clrBtn.classList.add("hidden");
}

async function testArrConnection(kind) {
  const cap = kind === "sonarr" ? "Sonarr" : "Radarr";
  const btn = document.getElementById(`btn${cap}Test`);
  const detail = document.getElementById(`${kind}TestDetail`);
  const urlEl = document.getElementById(`${kind}UrlInput`);
  const sslEl = document.getElementById(`${kind}InsecureSslChk`);
  const keyEl = document.getElementById(`${kind}ApiKeyInput`);
  const profSel = document.getElementById(`${kind}DefaultProfileSelect`);
  const rootSel = document.getElementById(`${kind}DefaultRootSelect`);

  if (btn) btn.disabled = true;
  if (detail) {
    detail.classList.remove("ok", "err");
    detail.innerHTML = `${spinnerHTML()} ${escapeHtml(t("arrTesting"))}`;
  }

  try {
    const payload = {
      url: (urlEl?.value || "").trim(),
      allow_insecure_ssl: Boolean(sslEl?.checked),
      api_key: (keyEl?.value || "").trim(),
      clear_api_key: Boolean(arrClearKeyFlags[kind])
    };
    const res = await apiFetch(`api/automate/${kind}/test`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    });
    const rawText = await res.text();
    let data = null;
    try { data = JSON.parse(rawText); } catch (_) {}
    if (data && data.normalized_url && urlEl) {
      urlEl.value = data.normalized_url;
    }
    if (!res.ok || !data || !data.ok) {
      const errMsg = (data && data.probe && data.probe.error) || rawText || t("requestFailed");
      arrLiveProbes[kind] = data && data.probe ? data.probe : null;
      updateArrStatusDisplay(kind, null, errMsg);
      return;
    }
    arrLiveProbes[kind] = data.probe;
    const curProf = Number(profSel?.value || state[kind]?.default_quality_profile_id || 0);
    const curRoot = rootSel?.value || state[kind]?.default_root_folder || "";
    populateArrSelectOptions(kind, curProf, curRoot);
    updateArrStatusDisplay(kind, data.probe, "");
  } catch (e) {
    updateArrStatusDisplay(kind, null, e.message || t("requestFailed"));
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function saveArrConfig(kind) {
  const cap = kind === "sonarr" ? "Sonarr" : "Radarr";
  const btn = document.getElementById(`btn${cap}Save`);
  if (btn) btn.disabled = true;
  try {
    const urlEl = document.getElementById(`${kind}UrlInput`);
    const sslEl = document.getElementById(`${kind}InsecureSslChk`);
    const keyEl = document.getElementById(`${kind}ApiKeyInput`);
    const enEl = document.getElementById(`${kind}EnabledChk`);
    const profSel = document.getElementById(`${kind}DefaultProfileSelect`);
    const rootSel = document.getElementById(`${kind}DefaultRootSelect`);
    const globalLimitEl = document.getElementById(kind === "sonarr" ? "sonarrGlobalDailyLimitSelect" : "radarrGlobalDailyLimitSelect");
    const minDiskEl = document.getElementById("radarrMinDiskInput");

    const patch = {
      enabled: Boolean(enEl?.checked),
      url: (urlEl?.value || "").trim(),
      allow_insecure_ssl: Boolean(sslEl?.checked),
      default_quality_profile_id: Number(profSel?.value || 0),
      default_root_folder: (rootSel?.value || "").trim(),
      clear_api_key: Boolean(arrClearKeyFlags[kind])
    };
    if (globalLimitEl) {
      const lim = Math.max(1, Math.min(25, Number(globalLimitEl.value || 10) || 10));
      if (kind === "sonarr") {
        patch.global_daily_show_limit = lim;
      } else {
        patch.global_daily_movie_limit = lim;
      }
    }
    const typedKey = (keyEl?.value || "").trim();
    if (typedKey) {
      patch.api_key = typedKey;
      patch.clear_api_key = false;
    }

    const body = {};
    body[kind] = patch;
    if (kind === "radarr" && minDiskEl) {
      const minGB = Math.max(0, Math.round(Number(minDiskEl.value || 0) || 0));
      body.automate_config = { min_free_disk_gb: minGB };
    }
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body)
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    const data = await res.json();
    if (data && data[kind]) {
      state[kind] = data[kind];
      if (!data[kind].probe) {
        arrLiveProbes[kind] = null;
      }
    }
    if (data?.automate_config) {
      state.automate_config = data.automate_config;
    }
    if (kind === "radarr" && data?.radarr?.global_daily_movie_limit) {
      state.automate_global_movie_quota_limit = data.radarr.global_daily_movie_limit;
    }
    if (kind === "sonarr" && data?.sonarr?.global_daily_show_limit) {
      state.automate_global_show_quota_limit = data.sonarr.global_daily_show_limit;
    }
    arrClearKeyFlags[kind] = false;
    populateArrConfigUI();
    await autoResolveArrConfigProbes();
    setActionStatus(`✓ ${t("arrConfigSaved", { server: cap })}`, "ok", false);
  } catch (e) {
    updateArrStatusDisplay(kind, null, e.message || t("requestFailed"));
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function buildAutomateProfileOptionsHTML(mediatype, selectedId) {
  const radProbe = getEffectiveArrProbe("radarr");
  const sonProbe = getEffectiveArrProbe("sonarr");
  const moviesOnly = state.sonarr_paused !== false || mediatype === "movie";
  const defLabel = moviesOnly ? t("automateUseRadarrDefault") : t("automateUseDefault");
  const opts = [`<option value="0" ${Number(selectedId) === 0 ? "selected" : ""}>${escapeHtml(defLabel)}</option>`];
  const seen = new Set();

  const addProfiles = (profiles, prefixLabel) => {
    for (const p of (profiles || [])) {
      const val = Number(p.id);
      if (!val || seen.has(val)) continue;
      seen.add(val);
      const lbl = prefixLabel ? `${prefixLabel}: ${p.name}` : p.name;
      opts.push(`<option value="${val}" ${Number(selectedId) === val ? "selected" : ""}>${escapeHtml(lbl)}</option>`);
    }
  };

  if (moviesOnly) {
    addProfiles(radProbe?.quality_profiles, "");
  } else if (mediatype === "show") {
    addProfiles(sonProbe?.quality_profiles, "");
  } else {
    addProfiles(radProbe?.quality_profiles, "Radarr");
    addProfiles(sonProbe?.quality_profiles, "Sonarr");
  }
  if (Number(selectedId) > 0 && !seen.has(Number(selectedId))) {
    opts.push(`<option value="${Number(selectedId)}" selected>#${Number(selectedId)}</option>`);
  }
  return opts.join("");
}

function buildAutomateRootOptionsHTML(mediatype, selectedPath) {
  const radProbe = getEffectiveArrProbe("radarr");
  const sonProbe = getEffectiveArrProbe("sonarr");
  const moviesOnly = state.sonarr_paused !== false || mediatype === "movie";
  const defLabel = moviesOnly ? t("automateUseRadarrDefault") : t("automateUseDefault");
  const opts = [`<option value="" ${!selectedPath ? "selected" : ""}>${escapeHtml(defLabel)}</option>`];
  const seen = new Set();

  const addRoots = (roots, prefixLabel) => {
    for (const rf of (roots || [])) {
      if (!rf.path || seen.has(rf.path)) continue;
      seen.add(rf.path);
      const lbl = prefixLabel ? `${prefixLabel}: ${rf.path}` : rf.path;
      opts.push(`<option value="${escapeHtml(rf.path)}" ${selectedPath === rf.path ? "selected" : ""}>${escapeHtml(lbl)}</option>`);
    }
  };

  if (moviesOnly) {
    addRoots(radProbe?.root_folders, "");
  } else if (mediatype === "show") {
    addRoots(sonProbe?.root_folders, "");
  } else {
    addRoots(radProbe?.root_folders, "Radarr");
    addRoots(sonProbe?.root_folders, "Sonarr");
  }
  if (selectedPath && !seen.has(selectedPath)) {
    opts.push(`<option value="${escapeHtml(selectedPath)}" selected>${escapeHtml(selectedPath)}</option>`);
  }
  return opts.join("");
}

function renderAutomateLastRunSummary() {
  const box = document.getElementById("automateLastRunSummary");
  if (!box) return;
  const rawRun = state && state.last_automate_run;
  const run = (rawRun && (isDebugSimulateEnabled() || (!rawRun.simulated && !rawRun.dry_run))) ? rawRun : null;
  if (!run || !run.timestamp) {
    box.innerHTML = `
      <div class="automate-summary-head">
        <span class="automate-summary-title">${escapeHtml(t("automateLastRunTitle"))}</span>
      </div>
      <div class="automate-summary-meta">${escapeHtml(t("automateLastRunNone"))}</div>
    `;
    return;
  }

  const isDry = Boolean(run.dry_run);
  const modeText = isDry ? t("automateModeDryRun") : t("automateModeLive");
  const modeCls = isDry ? "automate-mode-dry" : "automate-mode-live";
  const totalsText = isDry
    ? t("automateSummarySimulatedTotals", { ordered: Number(run.total_ordered || 0), skipped: Number(run.total_skipped || 0) })
    : t("automateSummaryTotals", { ordered: Number(run.total_ordered || 0), skipped: Number(run.total_skipped || 0) });

  const listRows = Array.isArray(run.list_results) ? run.list_results.map(lr => {
    const titlesHtml = Array.isArray(lr.ordered_titles) && lr.ordered_titles.length > 0
      ? escapeHtml(lr.ordered_titles.join(", "))
      : `<span class="automate-summary-skipped">${escapeHtml(t("automateSummaryNoTitles"))}</span>`;
    const skipStr = t("automateSummarySkippedDetail", {
      silo: Number(lr.skipped_in_silo || 0),
      arr: Number(lr.skipped_in_arr || 0),
      quota: Number(lr.skipped_quota || 0),
      sonarr: Number(lr.skipped_sonarr || 0)
    });
    const errHtml = lr.error ? `<div class="automate-summary-err">${escapeHtml(lr.error)}</div>` : "";
    return `
      <div class="automate-summary-row">
        <div class="automate-summary-row-top">
          <strong>#${Number(lr.automate_id || 0)} · ${escapeHtml(lr.list_name || "")}</strong>
          <span class="automate-summary-skipped">${escapeHtml(t("automateQuotaStatus", { used: Number(lr.quota_used_24h || 0), limit: Number(lr.daily_limit || 3) }))}</span>
        </div>
        <div class="automate-summary-titles">${titlesHtml}</div>
        <div class="automate-summary-skipped">${escapeHtml(skipStr)}</div>
        ${errHtml}
      </div>
    `;
  }).join("") : "";

  const errBanner = run.error ? `<div class="automate-summary-err">${escapeHtml(run.error)}</div>` : "";
  const noticeBanner = (!run.error && run.notice) ? `<div class="automate-summary-notice">${escapeHtml(run.notice)}</div>` : "";

  box.innerHTML = `
    <div class="automate-summary-head">
      <div class="automate-summary-title-row">
        <span class="automate-summary-title">${escapeHtml(t("automateLastRunTitle"))}</span>
        <span class="badge ${modeCls}">${escapeHtml(modeText)}</span>
        <span class="automate-summary-meta">${escapeHtml(formatDateTime(run.timestamp))}</span>
      </div>
      <span class="automate-summary-meta">${escapeHtml(totalsText)}</span>
    </div>
    ${errBanner}
    ${noticeBanner}
    ${listRows ? `<div class="automate-summary-list">${listRows}</div>` : ""}
  `;
}

async function runAutomateNow() {
  const btn = document.getElementById("btnRunAutomateNow");
  if (automateRunInFlight) return;
  automateRunInFlight = true;
  if (btn) {
    btn.disabled = true;
    btn.innerHTML = `${spinnerHTML()} ${escapeHtml(t("automateRunning"))}`;
  }
  try {
    const res = await apiFetch("api/automate/run", { method: "POST" });
    const raw = await res.text();
    let data = null;
    try { data = JSON.parse(raw); } catch (_) {}
    if (data && data.last_automate_run) {
      state.last_automate_run = data.last_automate_run;
    }
    if (!res.ok || (data && data.ok === false)) {
      const errMsg = (data && data.error) || raw || t("requestFailed");
      renderAutomateListsTab();
      setActionStatus(errMsg, "err", false);
      return;
    }
    await loadState(false);
    renderAutomateListsTab();
    const sum = data && (data.summary || data.last_automate_run);
    const ordered = Number(sum?.total_ordered || 0);
    const notice = String(data?.notice || sum?.notice || "").trim();
    if (ordered === 0 && notice) {
      setActionStatus(notice, "warn", false);
    } else {
      const msg = sum?.dry_run
        ? t("automateRunCompletedDry", { count: ordered })
        : t("automateRunCompletedLive", { count: ordered });
      setActionStatus(`✓ ${msg}`, "ok", false);
    }
    if (isLogsPanelOpen()) {
      await loadLogs();
    }
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    automateRunInFlight = false;
    renderAutomateListsTab();
  }
}

function getDefaultAutomateMedia(meta) {
  if (!meta) return "both";
  const mt = String(meta.mediatype || "").toLowerCase().trim();
  if (mt === "movie" || mt === "movies") return "movies";
  if (mt === "show" || mt === "shows" || mt === "series") return "shows";
  if (Number(meta.movies || 0) > 0 && Number(meta.shows || 0) === 0) return "movies";
  if (Number(meta.shows || 0) > 0 && Number(meta.movies || 0) === 0) return "shows";
  return "both";
}

function buildAutomateGetModeOptionsHTML(selectedMode) {
  const mode = String(selectedMode || "list_order").trim() || "list_order";
  const opts = [
    ["list_order", t("automateGetListOrder")],
    ["random", t("automateGetRandom")],
    ["popularity_desc", t("automateGetPopularityDesc")],
    ["imdb_desc", t("automateGetImdbDesc")],
    ["tmdb_desc", t("automateGetTmdbDesc")],
    ["score_desc", t("automateGetScoreDesc")],
    ["release_desc", t("automateGetReleaseDesc")],
    ["release_asc", t("automateGetReleaseAsc")],
    ["added_desc", t("automateGetAddedDesc")],
    ["added_asc", t("automateGetAddedAsc")]
  ];
  return opts.map(([val, lbl]) => `<option value="${val}" ${mode === val ? "selected" : ""}>${escapeHtml(lbl)}</option>`).join("");
}

function buildAutomateMediaOptionsHTML(selectedMedia) {
  const m = String(selectedMedia || "both").trim() || "both";
  const opts = [
    ["movies", t("automateMediaMovies")],
    ["shows", t("automateMediaShows")],
    ["both", t("automateMediaBoth")]
  ];
  return opts.map(([val, lbl]) => `<option value="${val}" ${m === val ? "selected" : ""}>${escapeHtml(lbl)}</option>`).join("");
}

function buildAutomatePriorityOptionsHTML(selectedPrio) {
  const pr = Math.max(1, Math.min(5, Number(selectedPrio || 3) || 3));
  const opts = [];
  for (let i = 5; i >= 1; i--) {
    const lbl = i === 5 ? `5 (${t("automatePriorityHighest")})` : (i === 1 ? `1 (${t("automatePriorityLowest")})` : String(i));
    opts.push(`<option value="${i}" ${pr === i ? "selected" : ""}>${escapeHtml(lbl)}</option>`);
  }
  return opts.join("");
}

function renderAutomateGlobalQuotaBadge() {
  const el = document.getElementById("automateGlobalQuotaBadge");
  if (!el) return;
  const isDisabled = Boolean(isDebugSimulateEnabled() && state && state.disable_global_quota);
  el.classList.toggle("beta-disabled", isDisabled);
  if (isDisabled) {
    el.textContent = t("automateGlobalQuotaDisabledBeta");
  } else {
    const used = Number(state?.automate_global_movie_quota_used || 0);
    const limit = Number(state?.automate_global_movie_quota_limit || state?.radarr?.global_daily_movie_limit || 10);
    el.textContent = t("automateGlobalQuotaStatus", { used, limit });
  }
}

function renderAutomateToolbarStatusBadges() {
  const quietEl = document.getElementById("automateQuietHoursBadge");
  if (quietEl) {
    const qActive = Boolean(state?.automate_quiet_hours_active);
    quietEl.classList.toggle("hidden", !qActive);
    if (qActive) {
      const untilTxt = state?.automate_quiet_hours_until ? formatDateTime(state.automate_quiet_hours_until) : "";
      quietEl.textContent = untilTxt
        ? t("automateQuietActiveUntil", { time: untilTxt })
        : t("automateQuietActive");
    }
  }
  const pacerEl = document.getElementById("automatePacerStatusBadge");
  if (pacerEl) {
    const pacer = state?.automate_pacer || {};
    if (pacer.disk_guard_blocked) {
      pacerEl.textContent = t("automatePacerDiskBlocked");
    } else if (Number(pacer.current_list_id || 0) > 0) {
      const targetList = (state?.lists || []).find(l => Number(l.id) === Number(pacer.current_list_id));
      const nm = targetList?.name || `#${pacer.current_list_id}`;
      pacerEl.textContent = t("automatePacerActiveList", { name: nm });
    } else if (pacer.next_list_eligible_at) {
      pacerEl.textContent = t("automatePacerNextAt", { time: formatDateTime(pacer.next_list_eligible_at) });
    } else {
      pacerEl.textContent = t("automatePacerIdle");
    }
  }
  const wdEl = document.getElementById("automateWatchdogBadge");
  if (wdEl) {
    const wd = state?.last_watchdog_report;
    wdEl.textContent = wd && wd.timestamp
      ? t("automateWatchdogLast", { time: formatDateTime(wd.timestamp) })
      : t("automateWatchdogReady");
  }
}

function formatAutomateCompleteCountdown(count, targetIso) {
  let diffMs = 0;
  if (targetIso) {
    const ts = Date.parse(targetIso);
    if (!isNaN(ts)) {
      const baseNow = isDebugSimulateEnabled() && state?.lab_clock_offset_sec
        ? Date.now() + Number(state.lab_clock_offset_sec) * 1000
        : Date.now();
      diffMs = Math.max(0, ts - baseNow);
    }
  }
  const totalMins = Math.floor(diffMs / 60000);
  const hours = String(Math.floor(totalMins / 60)).padStart(2, "0");
  const minutes = String(totalMins % 60).padStart(2, "0");
  return t("automateJobsCompleteCountdown", { count, hours, minutes });
}

function tickAutomateCountdowns() {
  document.querySelectorAll(".automate-countdown-text[data-target-iso]").forEach(el => {
    const count = Number(el.dataset.count || 0);
    const targetIso = el.dataset.targetIso || "";
    el.textContent = formatAutomateCompleteCountdown(count, targetIso);
  });
}

function getOrderPriorityRank(status) {
  switch (String(status || "").toLowerCase()) {
    case "downloading": return 6;
    case "importing": return 5;
    case "indexing": return 4;
    case "searching":
    case "ordered": return 3;
    case "pending_delete": return 2;
    case "complete":
    case "complete_unmatched": return 1;
    default: return 0;
  }
}

function pickPriorityBannerOrder(orders) {
  if (!Array.isArray(orders) || orders.length === 0) return null;
  let best = orders[0];
  let bestPrio = getOrderPriorityRank(best.status);
  for (let i = 1; i < orders.length; i++) {
    const o = orders[i];
    const p = getOrderPriorityRank(o.status);
    if (p > bestPrio) {
      best = o;
      bestPrio = p;
    } else if (p === bestPrio) {
      if (p === 6 && Number(o.progress_pct || 0) > Number(best.progress_pct || 0)) {
        best = o;
      } else if (p === 2 && (o.delete_eligible_at || "") < (best.delete_eligible_at || "")) {
        best = o;
      } else if ((o.updated_at || "") > (best.updated_at || "")) {
        best = o;
      }
    }
  }
  return best;
}

function formatOrderChipLabel(ord) {
  const st = String(ord.status || "").toLowerCase();
  const yr = ord.year ? ` (${ord.year})` : "";
  const titleStr = `${ord.title || ""}${yr}`;
  let stBadge = st;
  if (st === "downloading") {
    const pct = Math.round(Number(ord.progress_pct || 0));
    stBadge = ord.time_left ? `${pct}% (${ord.time_left})` : `${pct}%`;
  } else if (st === "complete_unmatched") {
    stBadge = t("automateChipUnmatched");
  } else if (st === "complete") {
    stBadge = t("automateChipComplete");
  } else if (st === "pending_delete") {
    stBadge = t("automateChipPendingDel");
  } else if (st === "searching" || st === "ordered") {
    stBadge = t("automateChipSearching");
  } else if (st === "importing") {
    stBadge = t("automateChipImporting");
  } else if (st === "indexing") {
    stBadge = t("automateChipIndexing");
  } else if (st === "unavailable") {
    stBadge = t("automateChipUnavailable");
  } else if (st === "failed") {
    stBadge = t("automateChipFailed");
  } else if (st === "deleted") {
    stBadge = t("automateChipDeleted");
  }
  const rep = Number(ord.replaced_from_tmdb_id || 0) > 0 ? " ↻" : "";
  return `<span class="automate-order-chip st-${escapeHtml(st)}"><strong>${escapeHtml(titleStr)}</strong><span>${escapeHtml(stBadge)}${rep}</span></span>`;
}

function buildAutomateLiveStatusBoxHTML(rule) {
  const listId = Number(rule.list_id);
  const configured = Boolean(rule.automate_configured);
  const dailyLimit = Number(rule.automate_daily_limit || 3) > 0 ? Number(rule.automate_daily_limit) : 3;
  const rt = (state && state.automate_list_runtime && state.automate_list_runtime[listId]) || {};
  const quotaMap = (state && state.automate_quota_used) || {};
  const quotaUsed = Number(rt.quota_used_24h ?? quotaMap[listId] ?? 0);
  const completeCount = Number(rt.complete_today_count || 0);
  const activeCount = Number(rt.active_count || 0);
  const debugSim = isDebugSimulateEnabled();
  const rawOrders = Array.isArray(rt.orders) && rt.orders.length > 0
    ? rt.orders
    : (Array.isArray(state?.automate_orders) ? state.automate_orders.filter(o => Number(o.list_id) === listId) : []);
  const orders = rawOrders.filter(o => debugSim || !o.simulated);

  const bannerOrd = pickPriorityBannerOrder(orders);
  const isActiveOrd = bannerOrd && ["ordered", "searching", "downloading", "importing", "indexing"].includes(bannerOrd.status);

  let boxCls = "";
  let statusMsg = "";
  let pct = null;
  let showSpinner = false;

  if (bannerOrd) {
    statusMsg = bannerOrd.status_detail || t("automateLiveStatusSearching");
    if (bannerOrd.status === "downloading" && bannerOrd.time_left) {
      statusMsg += ` · ${bannerOrd.time_left}`;
    }
    if (isActiveOrd) {
      boxCls = "is-active";
      showSpinner = true;
      if (["downloading", "importing", "indexing"].includes(bannerOrd.status)) {
        pct = Math.max(0, Math.min(100, Number(bannerOrd.progress_pct || 0)));
      }
    } else if (bannerOrd.status === "unavailable" || bannerOrd.status === "failed") {
      boxCls = "is-unavailable";
    } else if (bannerOrd.status === "complete" || bannerOrd.status === "complete_unmatched" || bannerOrd.status === "pending_delete") {
      boxCls = "is-complete";
    }
  } else if (rt.latest_status_message) {
    statusMsg = rt.latest_status_message;
  } else if (!configured) {
    statusMsg = t("automateLiveStatusPending");
  } else {
    statusMsg = t("automateLiveStatusIdle");
  }

  const allComplete = configured && activeCount === 0 && (completeCount >= dailyLimit || (Boolean(rt.exhausted_candidates) && (completeCount > 0 || quotaUsed >= dailyLimit)));
  if (allComplete) {
    boxCls = "is-complete";
  }

  let targetIso = "";
  if (quotaUsed >= dailyLimit && rt.next_quota_reset_at) {
    targetIso = rt.next_quota_reset_at;
  } else if (rt.next_pacer_at) {
    targetIso = rt.next_pacer_at;
  } else if (rt.next_quota_reset_at) {
    targetIso = rt.next_quota_reset_at;
  }

  const progressHTML = pct !== null
    ? `<div class="automate-live-progress"><div class="automate-live-progress-bar" style="width:${pct.toFixed(0)}%"></div></div>`
    : "";
  const completeCountForBanner = completeCount > 0 ? completeCount : dailyLimit;
  const completeBannerHTML = allComplete
    ? `<div class="automate-complete-banner"><span class="automate-countdown-text" data-count="${completeCountForBanner}" data-target-iso="${escapeHtml(targetIso)}">${escapeHtml(formatAutomateCompleteCountdown(completeCountForBanner, targetIso))}</span></div>`
    : "";
  const chipsHTML = orders.length > 0
    ? `<div class="automate-order-chips">${orders.map(formatOrderChipLabel).join("")}</div>`
    : "";

  let readyCnt = 0;
  let pendingDelCnt = 0;
  let watchedDeletedCnt = 0;
  for (const o of orders) {
    const st = String(o.status || "").toLowerCase();
    if (st === "complete" || st === "complete_unmatched") readyCnt++;
    else if (st === "pending_delete") pendingDelCnt++;
    else if (st === "deleted") watchedDeletedCnt++;
  }
  const breakdownParts = [];
  if (readyCnt > 0) breakdownParts.push(t("automateStatusReadyCount", { count: readyCnt }));
  if (pendingDelCnt > 0) breakdownParts.push(t("automateStatusPendingDelCount", { count: pendingDelCnt }));
  if (watchedDeletedCnt > 0) breakdownParts.push(t("automateStatusWatchedDeletedCount", { count: watchedDeletedCnt }));
  if (activeCount > 0) breakdownParts.push(t("automateStatusActiveCount", { count: activeCount }));
  const breakdownStr = breakdownParts.join(" · ");

  return `
    <div id="automateLiveStatus-${listId}" class="automate-live-status-box ${boxCls}">
      <div class="automate-live-status-top">
        <span class="automate-live-status-msg">${showSpinner ? `${spinnerHTML()} ` : ""}${escapeHtml(statusMsg)}</span>
        <div class="automate-live-status-pills">
          <span class="badge automate-live-complete-pill" title="${escapeHtml(breakdownStr)}">${escapeHtml(t("automateCompleteCounter", { done: completeCount, limit: dailyLimit }))}</span>
        </div>
      </div>
      ${breakdownStr ? `<div class="automate-live-breakdown">${escapeHtml(breakdownStr)}</div>` : ""}
      ${progressHTML}
      ${completeBannerHTML}
      ${chipsHTML}
    </div>
  `;
}

function patchAutomateListsSelectOptions() {
  const lists = state.lists || [];
  const rules = state.rules || {};
  const listMap = new Map(lists.map(l => [l.id, l]));
  for (const rule of Object.values(rules)) {
    if (!rule || !rule.automate_enabled) continue;
    const meta = listMap.get(rule.list_id) || {};
    const mediaType = meta.mediatype || "mixed";
    const profEl = document.getElementById(`autoProfile-${rule.list_id}`);
    if (profEl && document.activeElement !== profEl) {
      const cur = Number(profEl.value || rule.automate_quality_profile_id || 0);
      profEl.innerHTML = buildAutomateProfileOptionsHTML(mediaType, cur);
    }
    const rootEl = document.getElementById(`autoRoot-${rule.list_id}`);
    if (rootEl && document.activeElement !== rootEl) {
      const cur = rootEl.value || rule.automate_root_folder || "";
      rootEl.innerHTML = buildAutomateRootOptionsHTML(mediaType, cur);
    }
  }
}

function patchAutomateListsLiveUI() {
  const gridEl = document.getElementById("automateListsContainer");
  const rules = state.rules || {};
  const activeRules = Object.values(rules)
    .filter(r => r && r.automate_enabled)
    .sort((a, b) => (Number(a.automate_id || 0) - Number(b.automate_id || 0)) || (a.list_id - b.list_id));

  renderAutomateGlobalQuotaBadge();
  renderAutomateToolbarStatusBadges();
  renderAutomateLastRunSummary();

  if (!gridEl || gridEl.children.length !== activeRules.length) {
    renderAutomateListsTab();
    return;
  }

  const quotaMap = (state && state.automate_quota_used) || {};
  for (const rule of activeRules) {
    const card = document.getElementById(`automateListCard-${Number(rule.list_id)}`);
    if (!card) {
      renderAutomateListsTab();
      return;
    }
    const dailyLimit = Number(rule.automate_daily_limit || 3) > 0 ? Number(rule.automate_daily_limit) : 3;
    const quotaUsed = Number(quotaMap[rule.list_id] || 0);
    const pill = document.getElementById(`automateQuotaPill-${Number(rule.list_id)}`);
    if (pill) {
      pill.textContent = t("automateQuotaStatus", { used: quotaUsed, limit: dailyLimit });
    }
    const liveBox = document.getElementById(`automateLiveStatus-${Number(rule.list_id)}`);
    if (liveBox) {
      liveBox.outerHTML = buildAutomateLiveStatusBoxHTML(rule);
    }
  }
}

function startAutomateLiveTimers() {
  stopAutomateLiveTimers();
  automateCountdownTimer = setInterval(() => {
    tickAutomateCountdowns();
  }, 1000);
  automateLivePollTimer = setInterval(async () => {
    const modal = document.getElementById("masterSettingsModal");
    if (!modal || !modal.classList.contains("open") || activeMasterTab !== "automate") {
      stopAutomateLiveTimers();
      return;
    }
    if (state && (state.automate_has_active_orders || activeAutomateSubTab === "history" || activeAutomateSubTab === "lab")) {
      try {
        await loadState(false, { skipJobPollKick: true });
      } catch (_) {}
    }
  }, 3500);
}

function stopAutomateLiveTimers() {
  if (automateCountdownTimer) {
    clearInterval(automateCountdownTimer);
    automateCountdownTimer = null;
  }
  if (automateLivePollTimer) {
    clearInterval(automateLivePollTimer);
    automateLivePollTimer = null;
  }
}

function renderAutomateListsTab() {
  const lists = state.lists || [];
  const rules = state.rules || {};
  const listMap = new Map(lists.map(l => [l.id, l]));
  const activeRules = Object.values(rules)
    .filter(r => r && r.automate_enabled)
    .sort((a, b) => (Number(a.automate_id || 0) - Number(b.automate_id || 0)) || (a.list_id - b.list_id));

  const maxLists = getAutomateMaxLists();
  const summaryEl = document.getElementById("automateSlotsSummary");
  if (summaryEl) {
    summaryEl.textContent = t("automateSlotsActiveCount", { used: activeRules.length, max: maxLists });
  }

  renderAutomateGlobalQuotaBadge();
  renderAutomateToolbarStatusBadges();

  const sonarrNote = document.getElementById("automateSonarrPausedNote");
  if (sonarrNote) {
    sonarrNote.classList.toggle("hidden", state.sonarr_paused === false);
    sonarrNote.textContent = t("automateSonarrPausedNote");
  }

  const nextRunEl = document.getElementById("automateNextRunInfo");
  if (nextRunEl) {
    const pacer = state.automate_pacer || {};
    if (pacer.next_list_eligible_at) {
      nextRunEl.textContent = `${t("automateNextRunLbl")} ${formatDateTime(pacer.next_list_eligible_at)}`;
    } else {
      nextRunEl.textContent = t("automateNextRunPending");
    }
  }

  const runBtn = document.getElementById("btnRunAutomateNow");
  if (runBtn) {
    const hasConfigured = activeRules.some(r => r && r.automate_configured);
    runBtn.disabled = automateRunInFlight || !hasConfigured;
    runBtn.innerHTML = automateRunInFlight
      ? `${spinnerHTML()} ${escapeHtml(t("automateRunning"))}`
      : escapeHtml(t("automateRunNowBtn"));
  }

  renderAutomateLastRunSummary();

  const emptyEl = document.getElementById("automateListsEmpty");
  const gridEl = document.getElementById("automateListsContainer");
  if (!gridEl) return;

  if (activeRules.length === 0) {
    if (emptyEl) emptyEl.classList.remove("hidden");
    gridEl.innerHTML = "";
    return;
  }
  if (emptyEl) emptyEl.classList.add("hidden");

  const quotaMap = (state && state.automate_quota_used) || {};
  const debugSim = isDebugSimulateEnabled();

  gridEl.innerHTML = activeRules.map(rule => {
    const lid = Number(rule.list_id);
    const meta = listMap.get(rule.list_id) || {};
    const isWatchlist = rule.list_id === WATCHLIST_LIST_ID || meta.category === "watchlist";
    const title = (rule.custom_title || "").trim() || (isWatchlist ? t("badgeWatchlist") : (meta.name || `MDBList #${lid}`));
    const mediaType = meta.mediatype || "mixed";
    const mediaLabel = mediaType === "movie" ? t("mediaMovie") : (mediaType === "show" ? t("mediaShow") : t("mediaMixed"));
    const configured = Boolean(rule.automate_configured);
    const dailyLimit = Math.max(1, Math.min(10, Number(rule.automate_daily_limit || 3) || 3));
    const quotaUsed = Number(quotaMap[rule.list_id] || 0);
    const getMode = rule.automate_get_mode || "list_order";
    const autoMedia = rule.automate_media || getDefaultAutomateMedia(meta);
    const prio = Number(rule.automate_priority || 3) || 3;
    const minVotes = Number(rule.automate_min_votes || 0) || "";
    const minImdb = Number(rule.automate_min_imdb || 0) || "";
    const yearMin = Number(rule.automate_year_min || 0) || "";
    const yearMax = Number(rule.automate_year_max || 0) || "";
    const isHL = highlightedAutomateListId === rule.list_id;

    const betaActionsHTML = debugSim ? `
      <div class="automate-beta-actions">
        <div class="automate-beta-actions-left">
          <span class="badge beta-debug-pill">BETA / DEBUG</span>
          <span>${escapeHtml(t("automateBetaCleanupHint"))}</span>
        </div>
        <button type="button" id="btnAutoBetaDelete-${lid}" class="sm btn-beta-delete" onclick="openBetaDeleteTaggedModal(${lid})">
          ${escapeHtml(t("automateDeleteTaggedBtn"))}
        </button>
      </div>
    ` : "";

    return `
      <div id="automateListCard-${lid}" class="studio-section automate-list-card ${isHL ? "highlighted" : ""}">
        <div class="automate-list-card-head">
          <div class="automate-list-title-wrap">
            <span class="automate-id-pill">#${Number(rule.automate_id || 0)}</span>
            <span class="automate-list-title">${escapeHtml(title)}</span>
            <span class="badge type">${escapeHtml(mediaLabel)}</span>
            <span class="badge ${configured ? "automate-active" : "automate-pending"}">${escapeHtml(configured ? t("automateStatusActive") : t("automateStatusPending"))}</span>
            <span id="automateQuotaPill-${lid}" class="badge automate-quota-pill">${escapeHtml(t("automateQuotaStatus", { used: quotaUsed, limit: dailyLimit }))}</span>
          </div>
        </div>
        ${buildAutomateLiveStatusBoxHTML(rule)}
        <div class="automate-rule-fields">
          <div class="field">
            <label for="autoGetMode-${lid}">${escapeHtml(t("automateGetModeLbl"))}</label>
            <select id="autoGetMode-${lid}" class="full-width">
              ${buildAutomateGetModeOptionsHTML(getMode)}
            </select>
          </div>
          <div class="field">
            <label for="autoMedia-${lid}">${escapeHtml(t("automateMediaLbl"))}</label>
            <select id="autoMedia-${lid}" class="full-width">
              ${buildAutomateMediaOptionsHTML(autoMedia)}
            </select>
          </div>
          <div class="field">
            <label for="autoProfile-${lid}">${escapeHtml(t("automateQualityProfileLbl"))}</label>
            <select id="autoProfile-${lid}" class="full-width">
              ${buildAutomateProfileOptionsHTML(mediaType, rule.automate_quality_profile_id || 0)}
            </select>
          </div>
          <div class="field">
            <label for="autoRoot-${lid}">${escapeHtml(t("automateRootFolderLbl"))}</label>
            <select id="autoRoot-${lid}" class="full-width">
              ${buildAutomateRootOptionsHTML(mediaType, rule.automate_root_folder || "")}
            </select>
          </div>
          <div class="field">
            <label for="autoLimit-${lid}">${escapeHtml(t("automateDailyLimitLbl"))}</label>
            <input type="number" id="autoLimit-${lid}" min="1" max="10" value="${dailyLimit}" />
          </div>
          <div class="field">
            <label for="autoPriority-${lid}">${escapeHtml(t("automatePriorityLbl"))}</label>
            <select id="autoPriority-${lid}" class="full-width">
              ${buildAutomatePriorityOptionsHTML(prio)}
            </select>
          </div>
        </div>
        <div class="automate-filter-row">
          <div class="field">
            <label for="autoMinVotes-${lid}">${escapeHtml(t("automateMinVotesLbl"))}</label>
            <input type="number" id="autoMinVotes-${lid}" min="0" placeholder="0" value="${minVotes}" />
          </div>
          <div class="field">
            <label for="autoMinImdb-${lid}">${escapeHtml(t("automateMinImdbLbl"))}</label>
            <input type="number" id="autoMinImdb-${lid}" min="0" max="10" step="0.1" placeholder="0.0" value="${minImdb}" />
          </div>
          <div class="field">
            <label for="autoYearMin-${lid}">${escapeHtml(t("automateYearMinLbl"))}</label>
            <input type="number" id="autoYearMin-${lid}" min="1900" max="2100" placeholder="Any" value="${yearMin}" />
          </div>
          <div class="field">
            <label for="autoYearMax-${lid}">${escapeHtml(t("automateYearMaxLbl"))}</label>
            <input type="number" id="autoYearMax-${lid}" min="1900" max="2100" placeholder="Any" value="${yearMax}" />
          </div>
        </div>
        <div class="automate-rule-footer" style="margin-top:8px;">
          <div class="automate-rule-checks">
            <label class="chk-row">
              <input type="checkbox" id="autoDeleteWatched-${lid}" ${rule.automate_delete_watched ? "checked" : ""} />
              <span>${escapeHtml(t("automateDeleteWatchedLbl"))}</span>
            </label>
            <label class="chk-row">
              <input type="checkbox" id="autoUnmonitorCompleted-${lid}" ${rule.automate_unmonitor_completed !== false ? "checked" : ""} />
              <span>${escapeHtml(t("automateUnmonitorCompletedLbl"))}</span>
            </label>
          </div>
          <div class="automate-toolbar-right">
            <button type="button" id="btnAutoPreview-${lid}" class="sm" onclick="openCandidatePreviewModal(${lid})">
              ${escapeHtml(t("automatePreviewBtn"))}
            </button>
            <button type="button" id="btnAutoSave-${lid}" class="sm primary" onclick="saveAutomateListRule(${lid})">
              ${escapeHtml(configured ? t("automateSaveRulesBtn") : t("automateEnableBtn"))}
            </button>
          </div>
        </div>
        ${betaActionsHTML}
      </div>
    `;
  }).join("");

  if (highlightedAutomateListId !== null) {
    const targetCard = document.getElementById(`automateListCard-${highlightedAutomateListId}`);
    if (targetCard) {
      setTimeout(() => targetCard.scrollIntoView({ behavior: "smooth", block: "center" }), 60);
    }
    highlightedAutomateListId = null;
  }
}

async function saveAutomateListRule(listId) {
  const btn = document.getElementById(`btnAutoSave-${listId}`);
  if (btn) btn.disabled = true;
  try {
    const getModeVal = (document.getElementById(`autoGetMode-${listId}`)?.value || "list_order").trim();
    const mediaVal = (document.getElementById(`autoMedia-${listId}`)?.value || "both").trim();
    const profVal = Number(document.getElementById(`autoProfile-${listId}`)?.value || 0);
    const rootVal = (document.getElementById(`autoRoot-${listId}`)?.value || "").trim();
    const limitRaw = Number(document.getElementById(`autoLimit-${listId}`)?.value || 3);
    const limitVal = Number.isFinite(limitRaw) && limitRaw >= 1 ? Math.min(10, Math.round(limitRaw)) : 3;
    const prioVal = Number(document.getElementById(`autoPriority-${listId}`)?.value || 3);
    const minVotesVal = Math.max(0, Math.round(Number(document.getElementById(`autoMinVotes-${listId}`)?.value || 0) || 0));
    const minImdbVal = Math.max(0, Math.min(10, Number(document.getElementById(`autoMinImdb-${listId}`)?.value || 0) || 0));
    const yearMinVal = Math.max(0, Math.round(Number(document.getElementById(`autoYearMin-${listId}`)?.value || 0) || 0));
    const yearMaxVal = Math.max(0, Math.round(Number(document.getElementById(`autoYearMax-${listId}`)?.value || 0) || 0));
    const delWatched = Boolean(document.getElementById(`autoDeleteWatched-${listId}`)?.checked);
    const unmonitorCompleted = Boolean(document.getElementById(`autoUnmonitorCompleted-${listId}`)?.checked);

    const res = await apiFetch("api/automate/rule", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        list_id: listId,
        automate_enabled: true,
        automate_get_mode: getModeVal,
        automate_media: mediaVal,
        automate_quality_profile_id: profVal,
        automate_root_folder: rootVal,
        automate_daily_limit: limitVal,
        automate_priority: prioVal,
        automate_min_votes: minVotesVal,
        automate_min_imdb: minImdbVal,
        automate_year_min: yearMinVal,
        automate_year_max: yearMaxVal,
        automate_delete_watched: delWatched,
        automate_unmonitor_completed: unmonitorCompleted,
        configure: true
      })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    const data = await res.json();
    if (data && data.rule) {
      if (!state.rules) state.rules = {};
      state.rules[listId] = data.rule;
    }
    if (data && data.scheduler) {
      state.scheduler = data.scheduler;
    }
    renderAutomateListsTab();
    renderSchedulerPanel();
    render();
    setActionStatus(`✓ ${t("automateRuleSaved")}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function openCandidatePreviewModal(listId) {
  const modal = document.getElementById("candidatePreviewModal");
  const subEl = document.getElementById("candidatePreviewSub");
  const bodyEl = document.getElementById("candidatePreviewBody");
  if (subEl) subEl.textContent = t("automatePreviewLoading");
  if (bodyEl) bodyEl.innerHTML = `<div class="beta-delete-empty">${spinnerHTML()} ${escapeHtml(t("automatePreviewLoading"))}</div>`;
  if (modal) modal.classList.add("open");

  const getMode = (document.getElementById(`autoGetMode-${listId}`)?.value || "list_order").trim();
  const media = (document.getElementById(`autoMedia-${listId}`)?.value || "both").trim();
  const minVotes = Number(document.getElementById(`autoMinVotes-${listId}`)?.value || 0) || 0;
  const minImdb = Number(document.getElementById(`autoMinImdb-${listId}`)?.value || 0) || 0;
  const yearMin = Number(document.getElementById(`autoYearMin-${listId}`)?.value || 0) || 0;
  const yearMax = Number(document.getElementById(`autoYearMax-${listId}`)?.value || 0) || 0;
  const qs = `get_mode=${encodeURIComponent(getMode)}&media=${encodeURIComponent(media)}&min_votes=${minVotes}&min_imdb=${minImdb}&year_min=${yearMin}&year_max=${yearMax}`;

  try {
    const res = await apiFetch(`api/automate/lists/${Number(listId)}/preview?${qs}`);
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    const cands = Array.isArray(data?.candidates) ? data.candidates : [];
    if (subEl) subEl.textContent = t("automatePreviewSub", { count: cands.length });
    if (bodyEl) {
      if (cands.length === 0) {
        bodyEl.innerHTML = `<div class="beta-delete-empty">${escapeHtml(t("automatePreviewEmpty"))}</div>`;
      } else {
        bodyEl.innerHTML = cands.map((c, idx) => {
          const yr = c.year ? ` (${c.year})` : "";
          const imdbTxt = c.imdb_rating > 0 ? `IMDb ${c.imdb_rating.toFixed(1)}` : "";
          const votesTxt = c.votes > 0 ? `${Number(c.votes).toLocaleString(currentLang)} votes` : "";
          const metaStr = [imdbTxt, votesTxt, `TMDB #${c.tmdb_id}`].filter(Boolean).join(" · ");
          return `
            <div class="candidate-preview-row">
              <div>
                <strong>${idx + 1}. ${escapeHtml(c.title)}${escapeHtml(yr)}</strong>
                <div class="candidate-preview-meta">${escapeHtml(metaStr)}</div>
              </div>
              <span class="badge">${escapeHtml(c.release_date || "released")}</span>
            </div>
          `;
        }).join("");
      }
    }
  } catch (e) {
    if (subEl) subEl.textContent = e.message || t("requestFailed");
    if (bodyEl) bodyEl.innerHTML = `<div class="beta-delete-empty">${escapeHtml(e.message || t("requestFailed"))}</div>`;
  }
}

function closeCandidatePreviewModal() {
  document.getElementById("candidatePreviewModal")?.classList.remove("open");
}

function setAutomateHistoryFilter(filter) {
  activeAutomateHistoryFilter = filter || "all";
  const btnMap = {
    all: "histFilterAll",
    ordered: "histFilterOrdered",
    replaced: "histFilterReplaced",
    watched_cleanup: "histFilterWatched",
    watchdog: "histFilterWatchdog",
    errors: "histFilterErrors",
    simulated: "histFilterLab"
  };
  for (const [key, id] of Object.entries(btnMap)) {
    document.getElementById(id)?.classList.toggle("active", activeAutomateHistoryFilter === key);
  }
  renderAutomateHistoryTab();
}

async function refreshAutomateHistoryTab() {
  await loadState(false, { skipJobPollKick: true });
  renderAutomateHistoryTab();
}

function renderAutomateHistoryTab() {
  const wrap = document.getElementById("automateHistoryTableWrap");
  if (!wrap) return;
  const debugSim = isDebugSimulateEnabled();
  const all = Array.isArray(state?.automate_history) ? state.automate_history.slice().reverse() : [];
  const filtered = all.filter(ent => {
    if (!debugSim && (Boolean(ent.simulated) || ent.kind === "simulated")) {
      return false;
    }
    if (activeAutomateHistoryFilter === "all") return true;
    if (activeAutomateHistoryFilter === "errors") {
      return ent.kind === "failed" || ent.kind === "unavailable" || ent.kind === "blocked";
    }
    if (activeAutomateHistoryFilter === "simulated") {
      return Boolean(ent.simulated) || ent.kind === "simulated";
    }
    return ent.kind === activeAutomateHistoryFilter;
  });

  if (filtered.length === 0) {
    wrap.innerHTML = `<div class="beta-delete-empty">${escapeHtml(t("automateHistoryEmpty"))}</div>`;
    return;
  }

  const rowsHTML = filtered.map(ent => {
    const titleTxt = ent.title ? `${ent.title}${ent.year ? ` (${ent.year})` : ""}` : "—";
    const simBadge = ent.simulated ? ` <span class="badge beta-debug-pill">SIM</span>` : "";
    return `
      <tr>
        <td>${escapeHtml(formatDateTime(ent.timestamp))}</td>
        <td><span class="badge">${escapeHtml(ent.kind || "event")}</span>${simBadge}</td>
        <td>${escapeHtml(ent.list_name || (ent.list_id ? `#${ent.list_id}` : "—"))}</td>
        <td>${escapeHtml(titleTxt)}</td>
        <td>${escapeHtml(ent.detail || "")}</td>
      </tr>
    `;
  }).join("");

  wrap.innerHTML = `
    <table class="automate-history-table">
      <thead>
        <tr>
          <th>${escapeHtml(t("automateHistColTime"))}</th>
          <th>${escapeHtml(t("automateHistColEvent"))}</th>
          <th>${escapeHtml(t("automateHistColList"))}</th>
          <th>${escapeHtml(t("automateHistColTitle"))}</th>
          <th>${escapeHtml(t("automateHistColDetail"))}</th>
        </tr>
      </thead>
      <tbody>${rowsHTML}</tbody>
    </table>
  `;
}

function renderAutomateLabTab() {
  if (!isDebugSimulateEnabled()) return;
  renderAutomateDryRunCard();
  const disableCard = document.getElementById("automateDisableGlobalCard");
  const disableChk = document.getElementById("chkDisableGlobalQuota");
  if (disableCard) disableCard.classList.remove("hidden");
  if (disableChk) disableChk.checked = Boolean(state.disable_global_quota);

  const vNowEl = document.getElementById("labVirtualNowText");
  const offEl = document.getElementById("labClockOffsetBadge");
  const offsetSec = Number(state.lab_clock_offset_sec || 0);
  if (vNowEl) vNowEl.textContent = state.lab_virtual_now ? formatDateTime(state.lab_virtual_now) : formatDateTime(new Date().toISOString());
  if (offEl) offEl.textContent = t("automateLabOffsetLbl", { seconds: offsetSec });

  const lists = state.lists || [];
  const rules = Object.values(state.rules || {}).filter(r => r && r.automate_enabled);
  const listMap = new Map(lists.map(l => [l.id, l]));
  const listOpts = rules.map(r => {
    const meta = listMap.get(r.list_id) || {};
    const nm = (r.custom_title || "").trim() || meta.name || `#${r.list_id}`;
    return `<option value="${Number(r.list_id)}">#${Number(r.automate_id || 0)} · ${escapeHtml(nm)}</option>`;
  }).join("") || `<option value="0">${escapeHtml(t("automateNoActiveListsOpt"))}</option>`;

  const simSel = document.getElementById("labSimListSelect");
  if (simSel && simSel.innerHTML !== listOpts) simSel.innerHTML = listOpts;
  const delSel = document.getElementById("labDeleteListSelect");
  if (delSel && delSel.innerHTML !== listOpts) delSel.innerHTML = listOpts;
}

async function labShiftClock(action, deltaSeconds) {
  if (!isDebugSimulateEnabled()) return;
  try {
    const res = await apiFetch("api/automate/lab/clock", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action, delta_seconds: deltaSeconds })
    });
    if (!res.ok) throw new Error(await res.text());
    await loadState(false, { skipJobPollKick: true });
    renderAutomateLabTab();
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function labSimulate(action) {
  if (!isDebugSimulateEnabled()) return;
  const listId = Number(document.getElementById("labSimListSelect")?.value || 0);
  const resEl = document.getElementById("labSimResultText");
  if (resEl) resEl.textContent = t("automateRunning");
  try {
    const res = await apiFetch("api/automate/lab/simulate", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action, list_id: listId })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (resEl) resEl.textContent = data?.message || "OK";
    await loadState(false, { skipJobPollKick: true });
    renderAutomateLabTab();
    await loadLabLogs();
  } catch (e) {
    if (resEl) resEl.textContent = e.message || t("requestFailed");
  }
}

async function labRunWatchdogNow() {
  if (!isDebugSimulateEnabled()) return;
  await labSimulate("run_watchdog");
}

async function labClearSimulatedData() {
  if (!isDebugSimulateEnabled()) return;
  const btn = document.getElementById("btnLabClearSimulated");
  const resEl = document.getElementById("labSimResultText");
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/automate/lab/clear-simulated", { method: "POST" });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    const total = Number(data?.orders_purged || 0) + Number(data?.history_purged || 0);
    await loadState(false, { skipJobPollKick: true });
    renderAutomateListsTab();
    renderAutomateLabTab();
    if (activeAutomateSubTab === "history") renderAutomateHistoryTab();
    const msg = t("automateLabClearedSimulatedToast", { count: total });
    if (resEl) resEl.textContent = msg;
    setActionStatus(`✓ ${msg}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function openBetaDeleteFromLab() {
  const listId = Number(document.getElementById("labDeleteListSelect")?.value || 0);
  if (!listId) return;
  openBetaDeleteTaggedModal(listId);
}

async function openBetaDeleteAllTaggedModal() {
  if (!isDebugSimulateEnabled()) return;
  if (!confirm(t("automateLabDeleteAllConfirm"))) return;
  const btn = document.getElementById("btnLabDeleteAll");
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/automate/lab/delete-all-tagged", { method: "POST" });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    const cnt = Number(data?.deleted_count || 0);
    await loadState(false);
    renderAutomateListsTab();
    renderAutomateLabTab();
    render();
    setActionStatus(`✓ ${t("automateBetaDeleteSuccess", { count: cnt })}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function loadLabLogs() {
  const wrap = document.getElementById("labLogsWrap");
  if (!wrap) return;
  try {
    const res = await apiFetch("api/logs");
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    const lines = Array.isArray(data?.entries) ? data.entries : (Array.isArray(data) ? data : []);
    const filtered = lines.filter(e => {
      const m = String(e.module || "").toUpperCase();
      return m === "AUTOMATE" || m === "WATCHDOG" || m === "LAB";
    }).slice(-60).reverse();
    if (filtered.length === 0) {
      wrap.innerHTML = `<div class="beta-delete-empty">${escapeHtml(t("automateLabLogsEmpty"))}</div>`;
      return;
    }
    wrap.innerHTML = filtered.map(e =>
      `<div class="automate-lab-log-row">[${escapeHtml(e.level || "INFO")}] ${escapeHtml(e.module || "")}: ${escapeHtml(e.message || "")}${e.detail ? ` — ${escapeHtml(e.detail)}` : ""}</div>`
    ).join("");
  } catch (e) {
    wrap.innerHTML = `<div class="beta-delete-empty">${escapeHtml(e.message || t("requestFailed"))}</div>`;
  }
}

async function openBetaDeleteTaggedModal(listId) {
  if (!isDebugSimulateEnabled()) return;
  const triggerBtn = document.getElementById(`btnAutoBetaDelete-${listId}`);
  if (triggerBtn) triggerBtn.disabled = true;

  betaDeleteCtx = { listId, movies: [], step: 1, deleting: false };
  const modal = document.getElementById("betaDeleteModal");
  const subEl = document.getElementById("betaDeleteSubtitle");
  const listEl = document.getElementById("betaDeleteListWrap");
  const step2El = document.getElementById("betaDeleteStep2");
  const statusEl = document.getElementById("betaDeleteStatus");
  const btnAll = document.getElementById("btnBetaDeleteAll");
  const btnConfirm = document.getElementById("btnBetaDeleteConfirm");
  const btnCancel = document.getElementById("btnBetaDeleteCancel");

  if (subEl) subEl.textContent = t("automateBetaLoadingTagged");
  if (listEl) listEl.innerHTML = `<div class="beta-delete-empty">${spinnerHTML()} ${escapeHtml(t("automateBetaLoadingTagged"))}</div>`;
  if (step2El) step2El.classList.add("hidden");
  if (statusEl) { statusEl.classList.add("hidden"); statusEl.innerHTML = ""; }
  if (btnAll) btnAll.classList.add("hidden");
  if (btnConfirm) btnConfirm.classList.add("hidden");
  if (btnCancel) btnCancel.disabled = false;
  if (modal) modal.classList.add("open");

  try {
    const res = await apiFetch(`api/automate/lists/${Number(listId)}/tagged-movies`);
    if (!res.ok) {
      throw new Error(await res.text());
    }
    const data = await res.json();
    const movies = Array.isArray(data?.movies) ? data.movies : [];
    betaDeleteCtx.movies = movies;

    if (movies.length === 0) {
      if (subEl) subEl.textContent = t("automateBetaNoneFound");
      if (listEl) listEl.innerHTML = `<div class="beta-delete-empty">${escapeHtml(t("automateBetaNoneFound"))}</div>`;
      return;
    }

    if (subEl) subEl.textContent = t("automateBetaFoundSummary", { count: movies.length });
    if (listEl) {
      listEl.innerHTML = movies.map(m => {
        const label = m.year ? `${m.title} (${m.year})` : m.title;
        return `<div class="beta-delete-item"><span>${escapeHtml(label)}</span><span class="badge beta-debug-pill">nexus-automate</span></div>`;
      }).join("");
    }
    if (btnAll) {
      btnAll.textContent = t("automateBetaDeleteAllBtn", { count: movies.length });
      btnAll.disabled = false;
      btnAll.classList.remove("hidden");
    }
  } catch (e) {
    if (subEl) subEl.textContent = e.message || t("requestFailed");
    if (listEl) listEl.innerHTML = `<div class="beta-delete-empty">${escapeHtml(e.message || t("requestFailed"))}</div>`;
  } finally {
    if (triggerBtn) triggerBtn.disabled = false;
  }
}

function advanceBetaDeleteConfirm() {
  if (!betaDeleteCtx.movies || betaDeleteCtx.movies.length === 0 || betaDeleteCtx.deleting) return;
  betaDeleteCtx.step = 2;
  document.getElementById("betaDeleteStep2")?.classList.remove("hidden");
  document.getElementById("btnBetaDeleteAll")?.classList.add("hidden");
  const btnConfirm = document.getElementById("btnBetaDeleteConfirm");
  if (btnConfirm) {
    btnConfirm.disabled = false;
    btnConfirm.classList.remove("hidden");
  }
}

async function executeBetaDeleteTagged() {
  if (!betaDeleteCtx.listId || betaDeleteCtx.deleting) return;
  betaDeleteCtx.deleting = true;
  const btnConfirm = document.getElementById("btnBetaDeleteConfirm");
  const btnCancel = document.getElementById("btnBetaDeleteCancel");
  const statusEl = document.getElementById("betaDeleteStatus");
  if (btnConfirm) btnConfirm.disabled = true;
  if (btnCancel) btnCancel.disabled = true;
  if (statusEl) {
    statusEl.classList.remove("hidden");
    statusEl.innerHTML = `${spinnerHTML()} ${escapeHtml(t("automateBetaDeletingProgress"))}`;
  }

  try {
    const res = await apiFetch(`api/automate/lists/${Number(betaDeleteCtx.listId)}/delete-tagged`, {
      method: "POST"
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    const data = await res.json();
    const deletedCount = Number(data?.deleted_count || 0);
    await loadState(false);
    renderAutomateListsTab();
    if (activeAutomateSubTab === "lab") renderAutomateLabTab();
    render();
    closeBetaDeleteModal();
    setActionStatus(`✓ ${t("automateBetaDeleteSuccess", { count: deletedCount })}`, "ok", false);
  } catch (e) {
    if (statusEl) {
      statusEl.textContent = e.message || t("requestFailed");
    }
    if (btnConfirm) btnConfirm.disabled = false;
    if (btnCancel) btnCancel.disabled = false;
  } finally {
    betaDeleteCtx.deleting = false;
  }
}

function closeBetaDeleteModal() {
  if (betaDeleteCtx.deleting) return;
  document.getElementById("betaDeleteModal")?.classList.remove("open");
  betaDeleteCtx = { listId: null, movies: [], step: 1, deleting: false };
}

function formatStatusTimestampParts(isoStr) {
  if (!isoStr) return { time: "—", date: "—" };
  const d = new Date(isoStr);
  if (isNaN(d.getTime())) return { time: "—", date: "—" };
  return {
    time: formatNexusDateTime(isoStr, { mode: "time" }),
    date: formatNexusDateTime(isoStr, { mode: "date", showRelative: false })
  };
}

function renderStatusCredentialRow(cred) {
  const st = cred && cred.status ? cred.status : "not_configured";
  const isOptional = cred && cred.tier === "optional";
  const isValid = st === "valid";
  const isInvalid = st === "invalid";

  let rowCls = "";
  let icoCls = "missing";
  let badgeCls = "missing";
  let badgeText = isOptional ? t("statusNotConfigured") : t("statusMissingShort");

  if (isValid) {
    icoCls = "valid";
    badgeCls = "valid";
    badgeText = t("statusValidated");
  } else if (isInvalid) {
    rowCls = isOptional ? "invalid-warn" : "invalid-required";
    icoCls = "invalid";
    badgeCls = "invalid";
    badgeText = t("statusValidationFailed");
  }

  let infoMarkup = "";
  if (isInvalid) {
    const tipText = t("statusCredentialInvalidTooltip", { provider: getCredentialShortName(cred) });
    infoMarkup = `
      <span class="status-info-wrap">
        <button type="button" class="status-info-btn" aria-label="${escapeHtml(tipText)}">i</button>
        <span class="status-info-tooltip" role="tooltip">${escapeHtml(tipText)}</span>
      </span>
    `;
  }

  return `
    <div class="status-cred-row ${rowCls}">
      <div class="status-cred-left">
        <span class="status-cred-ico ${icoCls}">${statusIconSVG(isValid ? "valid" : (isInvalid ? "invalid" : "missing"))}</span>
        <div class="status-cred-meta">
          <span class="status-cred-name">${escapeHtml(getCredentialDisplayName(cred))}</span>
        </div>
      </div>
      <div class="status-cred-right">
        <span class="status-cred-badge ${badgeCls}">${escapeHtml(badgeText)}</span>
        ${infoMarkup}
      </div>
    </div>
  `;
}

function renderStatusPanel() {
  const bannerEl = document.getElementById("statusSummaryBanner");
  const iconEl = document.getElementById("statusSummaryIcon");
  const textEl = document.getElementById("statusSummaryText");
  const btnEl = document.getElementById("btnValidateAllCredentials");
  const reqListEl = document.getElementById("statusRequiredList");
  const optListEl = document.getElementById("statusOptionalList");
  if (!bannerEl || !reqListEl || !optListEl) return;

  const creds = Array.isArray(state && state.credentials) && state.credentials.length > 0
    ? state.credentials
    : [
        { id: "mdblist", name: "MDBList API Key", tier: "required", configured: Boolean(state.has_mdblist_key), valid: isMDBListValid(), status: getCredentialStatus("mdblist") },
        { id: "silo", name: "Silo Server API Key", tier: "required", configured: Boolean(state.has_silo_key), valid: getCredentialStatus("silo") === "valid", status: getCredentialStatus("silo") },
        { id: "tmdb", name: "The Movie Database (TMDb)", tier: "optional", configured: Boolean(state.has_tmdb_key), valid: isTMDBValid(), status: getCredentialStatus("tmdb") }
      ];

  const requiredCreds = creds.filter(c => c && c.tier === "required");
  const optionalCreds = creds.filter(c => c && c.tier === "optional");
  const invalidRequired = requiredCreds.filter(c => c.status !== "valid");
  const invalidOptional = optionalCreds.filter(c => c.status === "invalid");

  const { time, date } = formatStatusTimestampParts(state.credentials_checked_at);
  bannerEl.classList.remove("ok", "degraded", "error");
  if (invalidRequired.length > 0) {
    bannerEl.classList.add("error");
    if (iconEl) iconEl.innerHTML = statusIconSVG("invalid");
    if (textEl) textEl.textContent = t("statusSummaryRequiredIssue", { time, date });
  } else if (invalidOptional.length > 0) {
    bannerEl.classList.add("degraded");
    if (iconEl) iconEl.innerHTML = statusIconSVG("invalid");
    if (textEl) textEl.textContent = t("statusSummaryOptionalWarning", { time, date });
  } else {
    bannerEl.classList.add("ok");
    if (iconEl) iconEl.innerHTML = statusIconSVG("valid");
    if (textEl) textEl.textContent = t("statusSummaryAllValid", { time, date });
  }

  if (btnEl) {
    btnEl.disabled = credentialsValidating;
    btnEl.innerHTML = credentialsValidating
      ? `${spinnerHTML()} ${escapeHtml(t("statusValidating"))}`
      : escapeHtml(t("statusValidateAllBtn"));
  }

  reqListEl.innerHTML = requiredCreds.map(renderStatusCredentialRow).join("");
  optListEl.innerHTML = optionalCreds.map(renderStatusCredentialRow).join("");
}

function populateAboutPanel() {
  const rawVer = String(state.plugin_version || "1.5.0-beta.3").trim();
  const badge = document.getElementById("aboutVersionBadge");
  if (badge) badge.textContent = rawVer.startsWith("v") ? rawVer : `v${rawVer}`;
}

function populateTMDBSettingsUI() {
  const cfg = getEffectiveTMDBSettings();
  const intEl = document.getElementById("tmdbSlideIntervalInput");
  const fadeEl = document.getElementById("tmdbFadeDurationInput");
  if (intEl) intEl.value = String(cfg.slide_interval_sec);
  if (fadeEl) fadeEl.value = String(cfg.fade_duration_sec);
  setTextById("tmdbSlideIntervalVal", `${cfg.slide_interval_sec}s`);
  setTextById("tmdbFadeDurationVal", `${cfg.fade_duration_sec}s`);

  document.getElementById("tmdbKbZoomOut")?.classList.toggle("active", cfg.ken_burns_mode === "zoom_out");
  document.getElementById("tmdbKbZoomIn")?.classList.toggle("active", cfg.ken_burns_mode === "zoom_in");
  document.getElementById("tmdbKbOff")?.classList.toggle("active", cfg.ken_burns_mode === "off");

  const keyBadge = document.getElementById("tmdbKeyStatusBadge");
  const fetchBtn = document.getElementById("btnTmdbFetchBackdrops");
  const poolEl = document.getElementById("tmdbBackdropPoolStatus");
  const resetBtn = document.getElementById("btnTmdbResetDefaults");
  const kbOutBtn = document.getElementById("tmdbKbZoomOut");
  const kbInBtn = document.getElementById("tmdbKbZoomIn");
  const kbOffBtn = document.getElementById("tmdbKbOff");
  const tmdbStatus = getCredentialStatus("tmdb");
  const hasKey = tmdbStatus === "valid";
  const hint = hasKey ? "" : t("tmdbKeyRequiredHint");
  if (keyBadge) {
    keyBadge.classList.remove("ok", "warn");
    if (tmdbStatus === "valid") {
      keyBadge.textContent = t("tmdbKeyConfigured");
      keyBadge.classList.add("ok");
    } else if (tmdbStatus === "invalid") {
      keyBadge.textContent = t("statusValidationFailed");
      keyBadge.classList.add("warn");
    } else {
      keyBadge.textContent = t("tmdbKeyNotConfigured");
    }
    keyBadge.title = hint;
  }
  if (fetchBtn) {
    fetchBtn.disabled = !hasKey;
    fetchBtn.title = hint;
  }
  for (const ctl of [intEl, fadeEl, kbOutBtn, kbInBtn, kbOffBtn, resetBtn]) {
    if (ctl) {
      ctl.disabled = !hasKey;
      ctl.title = hint;
    }
  }
  const count = hasKey && Array.isArray(state.hero_backdrops) ? state.hero_backdrops.length : 0;
  if (poolEl) {
    poolEl.textContent = count > 0
      ? t("tmdbPoolCount", { count })
      : t("tmdbPoolEmpty");
  }
}

function onTMDBSettingsInput() {
  const cur = getEffectiveTMDBSettings();
  const intVal = Number(document.getElementById("tmdbSlideIntervalInput")?.value ?? cur.slide_interval_sec);
  const fadeVal = Number(document.getElementById("tmdbFadeDurationInput")?.value ?? cur.fade_duration_sec);
  tmdbDraft = {
    slide_interval_sec: Math.max(5, Math.min(30, Math.round(intVal))),
    fade_duration_sec: Math.max(1, Math.min(10, Math.round(fadeVal))),
    ken_burns_mode: cur.ken_burns_mode
  };
  tmdbDirty = true;
  setTextById("tmdbSlideIntervalVal", `${tmdbDraft.slide_interval_sec}s`);
  setTextById("tmdbFadeDurationVal", `${tmdbDraft.fade_duration_sec}s`);
  applyLiveHeroMotionConfig();
}

function setTMDBKenBurnsMode(mode) {
  const cur = getEffectiveTMDBSettings();
  const nextKb = ["zoom_out", "zoom_in", "off"].includes(mode) ? mode : "zoom_out";
  tmdbDraft = {
    slide_interval_sec: cur.slide_interval_sec,
    fade_duration_sec: cur.fade_duration_sec,
    ken_burns_mode: nextKb
  };
  tmdbDirty = true;
  populateTMDBSettingsUI();
  applyLiveHeroMotionConfig();
}

function resetTMDBDefaults() {
  tmdbDraft = { slide_interval_sec: 15, fade_duration_sec: 5, ken_burns_mode: "zoom_out" };
  tmdbDirty = true;
  populateTMDBSettingsUI();
  applyLiveHeroMotionConfig();
}

async function fetchNewTMDBBackdrops() {
  const btn = document.getElementById("btnTmdbFetchBackdrops");
  const poolEl = document.getElementById("tmdbBackdropPoolStatus");
  if (btn) btn.disabled = true;
  if (poolEl) poolEl.innerHTML = `${spinnerHTML()} ${escapeHtml(t("tmdbFetchingBackdrops"))}`;
  try {
    const res = await apiFetch("api/tmdb/backdrops/refresh", { method: "POST" });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    const data = await res.json();
    if (Array.isArray(data && data.hero_backdrops)) {
      state.hero_backdrops = data.hero_backdrops;
    }
    populateTMDBSettingsUI();
    renderHeroBackdrop(true);
    setActionStatus(`✓ ${t("tmdbBackdropsRefreshed", { count: (state.hero_backdrops || []).length })}`, "ok", false);
  } catch (e) {
    if (poolEl) poolEl.textContent = e.message || t("requestFailed");
  } finally {
    if (btn) btn.disabled = !isTMDBValid();
  }
}

function openMasterSettingsModal(initialTab = "poster") {
  const ms = getMasterPosterSettings();
  studioCtx.master.listId = 0;
  studioCtx.master.artworkMode = "bg";
  studioCtx.master.artworkSource = "collection";
  studioCtx.master.selectedTitle = null;
  studioCtx.master.searchResults = [];
  studioCtx.master.selectedEmojiId = null;
  const masterSearchIn = document.getElementById("masterTmdbSearchInput");
  if (masterSearchIn) masterSearchIn.value = "";
  closeArtworkSearchPopover("master");
  tmdbDraft = { ...getEffectiveTMDBSettings() };
  tmdbDirty = false;
  dateTimeDraft = { ...normalizeDateTimeSettingsClient(state?.date_time_settings) };
  dateTimeDirty = false;
  closeEmojiPickerPopover();
  applyPosterStudioTranslations();
  applyMasterSettingsTranslations();

  const elEn = document.getElementById("masterPosterEnabledDefault");
  if (elEn) elEn.checked = ms.enabled_by_default !== false;

  const storedDraft = loadUnsavedDraft("master");
  const baseTpl = getAllPosterTemplates().find(x => x.id === ms.default_template_id);
  const differsFromTpl = !baseTpl || !posterConfigsEqual(ms.default_config, baseTpl.config);

  let initialSelId = ms.default_template_id || "nexus-standard";
  if (differsFromTpl) {
    saveUnsavedDraft("master", ms.default_config);
    initialSelId = UNSAVED_TEMPLATE_ID;
  } else if (storedDraft) {
    studioCtx.master.unsavedDraft = storedDraft;
  }
  studioCtx.master.currentTemplateId = initialSelId;

  applyConfigToControls("master", ms.default_config);
  populatePosterTemplateSelect(document.getElementById("masterTemplateSelect"), initialSelId, "master");
  const tplIn = document.getElementById("masterTemplateNameInput");
  if (tplIn) tplIn.value = "";
  updateTemplateToolbarUI("master");

  switchMasterTab(initialTab);
  document.getElementById("masterSettingsModal").classList.add("open");
  refreshStudioPreview("master", true);
  loadArtworkStrip("master", 0, false);
}

function closeMasterSettingsModal() {
  stopAutomateLiveTimers();
  closeEmojiPickerPopover();
  closeArtworkSearchPopover("master");
  const modal = document.getElementById("masterSettingsModal");
  if (modal) modal.classList.remove("open");
  if (studioCtx.master.timer) {
    clearTimeout(studioCtx.master.timer);
    studioCtx.master.timer = null;
  }
  if (tmdbDirty) {
    tmdbDraft = null;
    tmdbDirty = false;
    applyLiveHeroMotionConfig();
  } else {
    tmdbDraft = null;
  }
  dateTimeDraft = null;
  dateTimeDirty = false;
}

async function saveMasterSettings() {
  const btn = document.getElementById("btnMasterSettingsSave");
  if (btn) btn.disabled = true;
  try {
    let savedPoster = false;
    let savedDateTime = false;
    if (dateTimeDirty || activeMasterTab === "datetime") {
      const dtPayload = readDateTimeSettingsFromUI();
      const dtRes = await apiFetch("api/settings/datetime", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(dtPayload)
      });
      if (!dtRes.ok) {
        setActionStatus(await dtRes.text(), "err", false);
        return;
      }
      const dtData = await dtRes.json();
      if (dtData && dtData.date_time_settings) {
        state.date_time_settings = dtData.date_time_settings;
      } else {
        state.date_time_settings = dtPayload;
      }
      dateTimeDraft = null;
      dateTimeDirty = false;
      savedDateTime = true;
    }

    if (tmdbDirty || (activeMasterTab === "providers" && activeProviderSubTab === "tmdb")) {
      const tmdbPayload = getEffectiveTMDBSettings();
      const tRes = await apiFetch("api/tmdb/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(tmdbPayload)
      });
      if (!tRes.ok) {
        setActionStatus(await tRes.text(), "err", false);
        return;
      }
      const tData = await tRes.json();
      if (tData && tData.tmdb_settings) state.tmdb_settings = tData.tmdb_settings;
      tmdbDraft = null;
      tmdbDirty = false;
      applyLiveHeroMotionConfig();
    }

    const ms = getMasterPosterSettings();
    const cfg = readStudioConfigFromControls("master");
    const enabledChk = Boolean(document.getElementById("masterPosterEnabledDefault")?.checked);
    const posterChanged = activeMasterTab === "poster" ||
      enabledChk !== (ms.enabled_by_default !== false) ||
      !posterConfigsEqual(ms.default_config, cfg);

    if (posterChanged) {
      const selTplId = document.getElementById("masterTemplateSelect")?.value || ms.default_template_id || "nexus-standard";
      const matchedTpl = selTplId !== UNSAVED_TEMPLATE_ID ? getAllPosterTemplates().find(x => x.id === selTplId) : null;
      const nextDefaultId = matchedTpl && posterConfigsEqual(matchedTpl.config, cfg)
        ? matchedTpl.id
        : (ms.default_template_id || "nexus-standard");
      const payload = {
        schema_version: 2,
        enabled_by_default: enabledChk,
        default_template_id: nextDefaultId,
        default_config: cfg,
        templates: (ms.templates || []).filter(x => !x.built_in)
      };
      const res = await apiFetch("api/poster/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload)
      });
      if (!res.ok) {
        setActionStatus(await res.text(), "err", false);
        return;
      }
      const data = await res.json();
      if (data && data.poster_settings) state.poster_settings = data.poster_settings;
      globalPosterEpoch++;
      savedPoster = true;
    }

    closeMasterSettingsModal();
    if (savedDateTime) {
      refreshAllVisibleTimestamps();
    }
    if (savedPoster) {
      patchAllActiveCardPosters();
      startJobPolling();
    }
    setActionStatus(`✓ ${t("masterSettingsSaved")}`, "ok", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function regenerateAllPosters() {
  const btn = document.getElementById("btnRegenerateAllPosters");
  if (btn) btn.disabled = true;
  try {
    const ms = getMasterPosterSettings();
    const cfg = readStudioConfigFromControls("master");
    const selTplId = document.getElementById("masterTemplateSelect")?.value || ms.default_template_id || "nexus-standard";
    const matchedTpl = selTplId !== UNSAVED_TEMPLATE_ID ? getAllPosterTemplates().find(x => x.id === selTplId) : null;
    const nextDefaultId = matchedTpl && posterConfigsEqual(matchedTpl.config, cfg)
      ? matchedTpl.id
      : (ms.default_template_id || "nexus-standard");
    const payload = {
      schema_version: 2,
      enabled_by_default: Boolean(document.getElementById("masterPosterEnabledDefault")?.checked),
      default_template_id: nextDefaultId,
      default_config: cfg,
      templates: (ms.templates || []).filter(x => !x.built_in)
    };
    const saveRes = await apiFetch("api/poster/settings?skip_job=1", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    });
    if (!saveRes.ok) {
      setActionStatus(await saveRes.text(), "err", false);
      return;
    }
    const data = await saveRes.json();
    if (data && data.poster_settings) state.poster_settings = data.poster_settings;

    const regRes = await apiFetch("api/poster/regenerate", { method: "POST" });
    if (!regRes.ok) {
      setActionStatus(await regRes.text(), "err", false);
      return;
    }
    globalPosterEpoch++;
    closeMasterSettingsModal();
    state.job = { running: true, kind: "posters", detail: "" };
    applyJobUI();
    startJobPolling();
  } finally {
    if (btn) btn.disabled = false;
  }
}

function openPosterModal(listId) {
  activePosterListId = listId;
  studioCtx.studio.listId = listId;
  studioCtx.studio.artworkMode = "bg";
  studioCtx.studio.artworkSource = "collection";
  studioCtx.studio.selectedTitle = null;
  studioCtx.studio.searchResults = [];
  studioCtx.studio.selectedEmojiId = null;
  const studioSearchIn = document.getElementById("studioTmdbSearchInput");
  if (studioSearchIn) studioSearchIn.value = "";
  closeArtworkSearchPopover("studio");
  closeEmojiPickerPopover();

  const rule = getRule(listId);
  const master = getMasterPosterSettings();
  const colTitle = getEffectiveRuleTitle(listId, rule);
  applyPosterStudioTranslations();

  setTextById("posterModalSub", colTitle);

  const autoTitle = isPosterAutoTitle(rule);
  document.getElementById("posterAutoTitleChk").checked = autoTitle;
  document.getElementById("posterTextInput").value = autoTitle ? colTitle : ((rule.poster_text || "").trim() || colTitle);

  let initialCfg = master.default_config;
  const selTplId = rule.poster_template_id || master.default_template_id || "nexus-standard";
  if (!isPosterUseDefault(rule) && rule.poster_custom) {
    initialCfg = rule.poster_custom;
  } else if (rule.poster_template_id) {
    const foundTpl = getAllPosterTemplates().find(x => x.id === rule.poster_template_id);
    if (foundTpl) initialCfg = foundTpl.config;
  }

  const storedDraft = loadUnsavedDraft("studio");
  const baseTpl = getAllPosterTemplates().find(x => x.id === selTplId);
  const differsFromTpl = !isPosterUseDefault(rule) && (!baseTpl || !posterConfigsEqual(initialCfg, baseTpl.config));

  let dropdownId = selTplId;
  if (differsFromTpl) {
    saveUnsavedDraft("studio", initialCfg);
    dropdownId = UNSAVED_TEMPLATE_ID;
  } else if (storedDraft) {
    studioCtx.studio.unsavedDraft = storedDraft;
  }
  studioCtx.studio.currentTemplateId = dropdownId;

  applyConfigToControls("studio", initialCfg);
  populatePosterTemplateSelect(document.getElementById("studioTemplateSelect"), dropdownId, "studio");
  const tplIn = document.getElementById("studioTemplateNameInput");
  if (tplIn) tplIn.value = "";
  updateTemplateToolbarUI("studio");

  document.getElementById("posterModal").classList.add("open");
  refreshStudioPreview("studio", true);
  loadArtworkStrip("studio", listId, false);
}

function closePosterModal() {
  closeEmojiPickerPopover();
  closeArtworkSearchPopover("studio");
  const modal = document.getElementById("posterModal");
  if (modal) modal.classList.remove("open");
  activePosterListId = null;
  if (studioCtx.studio.timer) {
    clearTimeout(studioCtx.studio.timer);
    studioCtx.studio.timer = null;
  }
}

async function savePosterModal() {
  if (activePosterListId === null) return;
  const listId = activePosterListId;
  const btn = document.getElementById("btnPosterModalSave");
  if (btn) btn.disabled = true;
  try {
    const r = getRule(listId);
    const ms = getMasterPosterSettings();
    const cfg = readStudioConfigFromControls("studio");
    const autoTitle = Boolean(document.getElementById("posterAutoTitleChk")?.checked);
    const rawTxt = (document.getElementById("posterTextInput")?.value || "").trim();
    const selTplId = document.getElementById("studioTemplateSelect")?.value || ms.default_template_id;
    const effectiveTplId = selTplId === UNSAVED_TEMPLATE_ID
      ? (ms.default_template_id || "nexus-standard")
      : selTplId;

    r.poster_enabled = true;
    r.poster_auto_title = autoTitle;
    r.poster_text = autoTitle ? "" : (rawTxt || getEffectiveRuleTitle(listId, r));

    const matchesMasterDefault =
      effectiveTplId === ms.default_template_id &&
      posterConfigsEqual(ms.default_config, cfg);

    if (matchesMasterDefault) {
      r.poster_use_default = true;
      r.poster_template_id = ms.default_template_id;
      r.poster_custom = null;
    } else {
      r.poster_use_default = false;
      r.poster_template_id = effectiveTplId;
      r.poster_custom = cfg;
    }

    cardPosterVersion.set(listId, (cardPosterVersion.get(listId) || 0) + 1);
    await saveRule(r);
    cardPosterVersion.set(listId, (cardPosterVersion.get(listId) || 0) + 1);
    closePosterModal();
    preloadAndSwapCardPoster(listId, getCardPosterSrc(listId, r));
    patchVisibleCardsFromState();
    if (r.enabled) {
      await syncNow(listId);
    }
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function init() {
  initSafariSessionKeepAlive();
  if (isPluginProxyContext()) {
    try { await getPluginSessionManager().preflight(); } catch (_) {}
  }
  try {
    const [idxRes, enRes] = await Promise.all([apiFetch("locales/index.json"), apiFetch("locales/en.json")]);
    if (idxRes.ok) availableLocales = await idxRes.json();
    if (enRes.ok) baseStrings = await enRes.json();
  } catch (_) {}

  const langSel = document.getElementById("langSelect");
  langSel.innerHTML = availableLocales.map(l => `<option value="${escapeHtml(l.tag)}">${escapeHtml(l.name)}</option>`).join("");

  const saved = localStorage.getItem(STORAGE_KEY);
  const browserLang = navigator.language || document.documentElement.getAttribute("data-host-lang") || "en";
  await loadLocaleBundle(saved || browserLang);
  applyStaticTranslations();
  renderKPIs();
  renderTabs();
  renderStatusFilter();
  render();

  const discoverResEl = document.getElementById("discoverResults");
  if (discoverResEl) {
    discoverResEl.addEventListener("scroll", () => scheduleLazyDiscoverPosters(120), { passive: true });
  }

  await loadState(true);
  if (!saved && state.host_language && state.host_language !== "en" && state.host_language !== currentLang) {
    await loadLocaleBundle(state.host_language);
    applyStaticTranslations();
  }
  renderKPIs();
  renderTabs();
  renderStatusFilter();
  render();
  setTimeout(async () => {
    await loadState(false);
    renderKPIs();
    renderTabs();
    render();
  }, 1500);
}

init();
