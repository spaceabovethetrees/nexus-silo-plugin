const STORAGE_KEY = "nexus_lang";
const HERO_STORAGE_KEY = "nexus_hero_bg";
const LAST_SETTINGS_TAB_KEY = "nexus_last_settings_tab";
const WATCHLIST_LIST_ID = -1;
const NEXUS_TALK_LIST_ID = -2;
let availableLocales = [{ tag: "en", name: "English", dir: "ltr" }];
const embeddedEnBase = (typeof window !== "undefined" && window.__NEXUS_EN_BASE && typeof window.__NEXUS_EN_BASE === "object")
  ? { ...window.__NEXUS_EN_BASE }
  : {};
let baseStrings = { ...embeddedEnBase };
let activeStrings = { ...embeddedEnBase };
let currentLang = "en";
const cardPosterVersion = new Map();
const listSaveQueues = new Map();
let globalPosterEpoch = 1;
let state = { plugin_version: "1.7.0-beta.2", lists: [], rules: {}, libraries: [], rate_limit: {}, scheduler: { enabled: true, interval_minutes: 60, next_run_at: "", automate_takeover: false }, next_scheduled_sync_at: "", sabnzbd: { enabled: false, url: "", allow_insecure_ssl: false, has_api_key: false, three_tier_priority: true }, fail_safe: { active: false, sabnzbd_ok: false, radarr_ok: false, sonarr_ok: false, missing_providers: [], paused_nzo_count: 0, message: "" }, radarr: { enabled: false, url: "", allow_insecure_ssl: false, has_api_key: false, default_quality_profile_id: 0, default_root_folder: "", global_daily_movie_limit: 10 }, sonarr: { enabled: false, url: "", allow_insecure_ssl: false, has_api_key: false, default_quality_profile_id: 0, default_root_folder: "", global_daily_show_limit: 10 }, automate_active_count: 0, automate_max_lists: 15, next_automate_id: 1, automate_quota_used: {}, automate_global_movie_quota_used: 0, automate_global_movie_quota_limit: 10, automate_global_show_quota_used: 0, automate_global_show_quota_limit: 10, automate_orders: [], automate_has_active_orders: false, automate_list_runtime: {}, automate_config: { pause_enabled: false, pause_start_local: "17:00", pause_end_local: "01:00", start_hour: 17, duration_hours: 8, settle_minutes: 25, min_free_disk_gb: 100, min_keep_days: 0, unwatched_expire_days: 0 }, automate_pacer: { current_list_id: 0 }, automate_watched: { mode: "admin_only", selected_profile_id: "", grace_period_hours: 24, grace_period_minutes: 1440 }, date_time_settings: { timezone: "auto", first_day_of_week: "monday", time_format: "24h", short_date_format: "DD/MM/YYYY", long_date_format: "dddd, D MMMM, YYYY", show_relative_dates: true }, automate_history: [], automate_silo_profiles: [], automate_quiet_hours_active: false, automate_quiet_hours_until: "", last_watchdog_report: null, automate_stats: { show_front_card: false, last_active_at: "", windows: {}, lists: [] }, nexus_talk_status: { connected: false, two_way_verified: false, active_orders: 0, total_ordered: 0, total_delivered: 0 }, is_prerelease: true, sonarr_paused: true, last_automate_run: null, recent_automate_runs: [], job: {}, auto_sync_on_event: true, open_mdblist_in_browser: true, debug_logging: false, cache_epoch: 0, has_tmdb_key: false, credentials: [], credentials_checked_at: "", tmdb_settings: { slide_interval_sec: 15, fade_duration_sec: 5, ken_burns_mode: "zoom_out" }, poster_settings: null, silo_public_url: "", profile: null, stats: null, achievements: null, hero_backdrops: [], watchlist_id: WATCHLIST_LIST_ID, nexus_talk_list_id: NEXUS_TALK_LIST_ID, telegram: { configured: false, has_bot_token: false, authorized_chats: [], two_way_verified: false }, nexus_talk: { presets: [], max_presets: 10, default_preset_id: "", notifications: { notify_new_download: true, notify_failed: true, notify_deletion_warning: true, notify_daily_summary: false, respect_quiet_hours: true, silent_status_updates: true, silent_all_messages: false }, item_count: 0 }, share_providers: [] };
let unifiedAutomatePollTimer = null;
let automatePollInFlight = null;
let actionStatusHideTimer = null;
const savedPillTimers = new Map();
let posterCatalog = { loaded: false, promise: null, builtin_poster_templates: [], poster_fonts: [], poster_emojis: [] };

function resolvePluginPath(relPath) {
  const p = String(window.location.pathname || "");
  let prefix = "";
  if (p.includes("/plugin-content/")) {
    if (/\/index\.html$/i.test(p)) {
      prefix = p.replace(/index\.html$/i, "");
    } else {
      prefix = p.endsWith("/") ? p : p + "/";
    }
  }
  return prefix + String(relPath || "").replace(/^\/+/, "");
}

function formatExternalMDBListHref(rawUrl) {
  const target = String(rawUrl || "").trim() || "https://mdblist.com/";
  if (state && state.open_mdblist_in_browser === false) {
    return target;
  }
  return resolvePluginPath(`api/mdblist/open?url=${encodeURIComponent(target)}`);
}

function safeUiCall(label, fn) {
  try {
    return fn();
  } catch (err) {
    if (typeof console !== "undefined" && console.error) {
      console.error(`[Nexus UI] ${label} failed:`, err);
    }
    return undefined;
  }
}

function isFreeTierAccount() {
  if (state && state.is_supporter === true) return false;
  const profile = state && state.profile;
  if (!profile) return false;
  if (Boolean(profile.is_supporter) || Number(profile.reward_tier || 0) > 0) return false;
  const plan = String(profile.plan || "").trim().toLowerCase();
  return !plan || plan === "free";
}
let activeGeneralSubTab = "overview";
let activeNexusListSubTab = "overview";
let activeAutomateSubTab = "overview";
let activeNexusTalkSubTab = "presets";
let activeAutomateHistoryFilter = "all";
let activeNexusTalkHistoryFilter = "all";
let highlightedAutomateListId = null;
let automateRunInFlight = false;
let automateCountdownTimer = null;
let automateAutoProbeInFlight = false;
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
  if (sessionRedirecting) return;
  const now = Date.now();
  if (!fromTabReturn && now - lastSessionCheckAt < 15000) return;
  if (fromTabReturn && now - lastSessionCheckAt < 1500) return;
  lastSessionCheckAt = now;

  if (isPluginProxyContext()) {
    const mgr = getPluginSessionManager();
    if (now >= mgr.expiresAt - 90000) {
      await refreshPluginSession();
    }
  }
  try {
    const res = await apiFetch("api/ping");
    if (fromTabReturn && res && res.ok && stateLoadedOnce) {
      const awayMs = lastTabHiddenAt > 0 ? (now - lastTabHiddenAt) : 0;
      if (awayMs >= 5000 || lastTabHiddenAt === 0) {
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
    if (ev.persisted || document.visibilityState === "visible") {
      validateAndRefreshPluginSession(true);
    }
  });
}

async function fetchWithTimeout(url, fetchOpts, timeoutMs) {
  if (typeof AbortController !== "function" || (fetchOpts && fetchOpts.signal)) {
    return fetch(url, fetchOpts);
  }
  const ctrl = new AbortController();
  const timer = setTimeout(() => {
    try { ctrl.abort(); } catch (_) {}
  }, timeoutMs);
  try {
    return await fetch(url, Object.assign({}, fetchOpts, { signal: ctrl.signal }));
  } finally {
    clearTimeout(timer);
  }
}

async function apiFetch(relPath, opts) {
  const fetchOpts = Object.assign({ cache: "no-store", credentials: "same-origin" }, opts || {});
  const method = String(fetchOpts.method || "GET").toUpperCase();
  const isRead = method === "GET" || method === "HEAD";
  const timeoutMs = Number(fetchOpts.timeoutMs) || (isRead ? 10000 : 180000);
  const url = resolvePluginPath(relPath);

  const execOnce = () => fetchWithTimeout(url, fetchOpts, timeoutMs);
  let res;
  try {
    res = await execOnce();
  } catch (err) {
    if (isRead && !fetchOpts.noRetry) {
      await new Promise(r => setTimeout(r, 1500));
      res = await execOnce();
    } else {
      throw err;
    }
  }
  if (isRead && !fetchOpts.noRetry && (res.status === 502 || res.status === 503 || res.status === 504)) {
    await new Promise(r => setTimeout(r, 1500));
    res = await execOnce();
  }
  if (res.status === 401) {
    const recovered = await refreshPluginSession();
    if (recovered) {
      res = await execOnce();
    }
    if (res.status === 401) {
      redirectToSiloPluginList();
    }
  }
  return res;
}

function hasTranslation(key) {
  return Boolean(
    (activeStrings && typeof activeStrings[key] === "string" && activeStrings[key] !== "") ||
    (baseStrings && typeof baseStrings[key] === "string" && baseStrings[key] !== "")
  );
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

function setTranslatedTextById(id, key, vars) {
  const el = document.getElementById(id);
  if (!el) return;
  if (!hasTranslation(key) && String(el.textContent || "").trim()) return;
  el.textContent = t(key, vars);
}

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
    if (activeMasterTab === "interface") renderDateTimePreview();
    if (activeMasterTab === "automate") renderAutomatePanel();
    if (activeMasterTab === "nexuslist") {
      renderSchedulerPanel();
      if (typeof populateMDBListSettingsUI === "function") populateMDBListSettingsUI();
    }
    if (activeMasterTab === "statistics" && typeof renderStatisticsPanel === "function") {
      renderStatisticsPanel(false);
    }
    if (activeMasterTab === "providers" && activeProviderSubTab === "status") renderStatusPanel();
  }
}

function applyStaticTranslations() {
  setTranslatedTextById("backLink", "back");
  const prevOpen = isIssueLogPreviewOpen();
  setTranslatedTextById("btnToggleLogPreview", prevOpen ? "btnHideLogPreview" : "btnShowLogPreview");

  setTranslatedTextById("brandSubtitle", "brandSubtitle");
  setTranslatedTextById("lblAutoEvent", "generalAutoSyncTitle");
  setTranslatedTextById("btnMasterSettings", "settingsBtn");
  setTranslatedTextById("btnFrontStatusStatistics", "frontStatusStatsBtn");
  setTranslatedTextById("btnRefresh", "refresh");
  setTranslatedTextById("btnSyncAll", "generalSyncNowBtn");
  safeUiCall("applyPosterStudioTranslations", () => applyPosterStudioTranslations());
  safeUiCall("applyMasterSettingsTranslations", () => applyMasterSettingsTranslations());

  setTranslatedTextById("lblKpiActive", "kpiActive");
  setTranslatedTextById("lblKpiMatched", "kpiMatched");
  setTranslatedTextById("lblKpiLastSync", "kpiLastSync");
  setTranslatedTextById("lblPlan", "plan");
  const searchEl = document.getElementById("searchInput");
  if (searchEl && (hasTranslation("searchPlaceholder") || !searchEl.placeholder)) {
    searchEl.placeholder = t("searchPlaceholder");
  }

  setTranslatedTextById("btnConfirmCancel", "cancelBtn");
  setTranslatedTextById("btnConfirmOk", "confirmDeleteBtn");

  setTranslatedTextById("lblLogTitle", "logTitle");
  setTranslatedTextById("lblLogSubtitle", "logSubtitle");
  setTranslatedTextById("lblLogDebugToggle", "logDebugToggleLabel");
  setTranslatedTextById("btnLogRefresh", "logRefresh");
  setTranslatedTextById("btnLogExportLog", "logExportLog");
  setTranslatedTextById("btnLogExportJson", "logExportJson");
  setTranslatedTextById("btnLogClear", "logClear");
  const logSearchEl = document.getElementById("logSearchInput");
  if (logSearchEl && (hasTranslation("logSearch") || !logSearchEl.placeholder)) {
    logSearchEl.placeholder = t("logSearch");
  }
  renderLogsHeaderDebugSwitch();
  updateLogRunFilterChip();

  setTranslatedTextById("discoverTitle", "discoverTitle");
  setTranslatedTextById("discoverSubtitle", "discoverSubtitle");
  const discCloseEl = document.getElementById("btnDiscoverPopClose");
  if (discCloseEl && (hasTranslation("discoverClose") || !discCloseEl.title)) {
    discCloseEl.title = t("discoverClose");
  }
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
  const automateActiveCount = lists.filter(l => rules[l.id] && rules[l.id].automate_enabled).length;
  const inactiveCount = Math.max(0, lists.length - activeCount);
  const sel = document.getElementById("statusFilter");
  const prev = sel.value || "all";
  sel.innerHTML = `
    <option value="all">${escapeHtml(t("statusFilterAll", { count: lists.length }))}</option>
    <option value="active">${escapeHtml(t("statusFilterActive", { count: activeCount }))}</option>
    <option value="automate_active">${escapeHtml(t("statusFilterAutomateActive", { count: automateActiveCount }))}</option>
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


function getCredentialEntry(id) {
  const creds = Array.isArray(state && state.credentials) ? state.credentials : [];
  return creds.find(c => c && c.id === id) || null;
}

function getCredentialStatus(id) {
  const ent = getCredentialEntry(id);
  if (ent && ent.status) return ent.status;
  if (id === "mdblist") return state && state.has_mdblist_key ? "valid" : "not_configured";
  if (id === "silo") return state && state.has_silo_key ? "valid" : "not_configured";
  if (id === "sabnzbd") return (state?.sabnzbd?.enabled && state?.sabnzbd?.url && state?.sabnzbd?.has_api_key) ? "valid" : "not_configured";
  if (id === "tmdb") return state && state.has_tmdb_key ? "valid" : "not_configured";
  if (id === "telegram") return state?.telegram?.has_bot_token ? "valid" : "not_configured";
  if (id === "radarr") return (state?.radarr?.url && state?.radarr?.has_api_key) ? "valid" : "not_configured";
  if (id === "sonarr") return (state?.sonarr?.url && state?.sonarr?.has_api_key) ? "valid" : "not_configured";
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
  const coreReqs = creds.filter(c => c && (c.id === "mdblist" || c.id === "silo"));
  if (coreReqs.length === 2) {
    return coreReqs.every(c => c.status === "valid");
  }
  return Boolean(state && state.has_mdblist_key && state.has_silo_key);
}

function getCredentialDisplayName(cred) {
  if (!cred) return "";
  if (cred.id === "mdblist") return t("credNameMdblist");
  if (cred.id === "silo") return t("credNameSilo");
  if (cred.id === "sabnzbd") return "SABnzbd";
  if (cred.id === "tmdb") return t("credNameTmdb");
  if (cred.id === "telegram") return "Telegram Bot";
  if (cred.id === "radarr") return "Radarr";
  if (cred.id === "sonarr") return "Sonarr";
  return cred.name || cred.id || "";
}

function getCredentialShortName(cred) {
  if (!cred) return "";
  if (cred.id === "mdblist") return "MDBList";
  if (cred.id === "silo") return "Silo";
  if (cred.id === "sabnzbd") return "SABnzbd";
  if (cred.id === "tmdb") return "TMDb";
  if (cred.id === "telegram") return "Telegram";
  if (cred.id === "radarr") return "Radarr";
  if (cred.id === "sonarr") return "Sonarr";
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

function showSavedPill(pillId) {
  const el = document.getElementById(pillId);
  if (!el) return;
  el.textContent = `✓ ${t("savedBadgeLabel")}`;
  el.classList.remove("hidden");
  if (savedPillTimers.has(pillId)) clearTimeout(savedPillTimers.get(pillId));
  savedPillTimers.set(pillId, setTimeout(() => {
    savedPillTimers.delete(pillId);
    el.classList.add("hidden");
  }, 1800));
}

