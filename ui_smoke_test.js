#!/usr/bin/env node
"use strict";

const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const rootDir = process.cwd();
const indexHTML = fs.readFileSync(path.join(rootDir, "ui/index.html"), "utf8");
const enLocale = JSON.parse(fs.readFileSync(path.join(rootDir, "ui/locales/en.json"), "utf8"));

const scriptPaths = [...indexHTML.matchAll(/<script\b[^>]*\bsrc="(\.\/js\/[^"]+\.js)"[^>]*>\s*<\/script>/g)]
  .map((m) => path.join(rootDir, "ui", m[1].replace(/^\.\//, "")));
assert(scriptPaths.length >= 7, `Expected >= 7 JS modules in ui/index.html, got ${scriptPaths.length}`);

function createMockElement(id, tagName = "div") {
  const classes = new Set();
  const attrs = new Map();
  let inner = "";
  let text = "";
  const el = {
    id,
    tagName: tagName.toUpperCase(),
    value: "",
    checked: false,
    disabled: false,
    placeholder: "",
    title: "",
    href: "",
    src: "",
    style: {},
    children: [],
    dataset: {},
    classList: {
      add(...xs) { xs.forEach((x) => classes.add(x)); },
      remove(...xs) { xs.forEach((x) => classes.delete(x)); },
      toggle(x, force) {
        if (force === undefined) {
          if (classes.has(x)) classes.delete(x);
          else classes.add(x);
          return classes.has(x);
        }
        if (force) classes.add(x);
        else classes.delete(x);
        return Boolean(force);
      },
      contains(x) { return classes.has(x); },
    },
    get className() { return [...classes].join(" "); },
    set className(val) {
      classes.clear();
      String(val || "").split(/\s+/).filter(Boolean).forEach((c) => classes.add(c));
    },
    get innerHTML() { return inner; },
    set innerHTML(val) { inner = String(val || ""); },
    get textContent() { return text; },
    set textContent(val) { text = String(val || ""); },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    removeAttribute(k) { attrs.delete(k); },
    addEventListener() {},
    removeEventListener() {},
    appendChild(child) { el.children.push(child); return child; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    closest() { return null; },
    focus() {},
    select() {},
  };
  return el;
}

function buildHarness(pathname, options = {}) {
  const elements = new Map();
  for (const m of indexHTML.matchAll(/\bid="([^"]+)"/g)) {
    elements.set(m[1], createMockElement(m[1]));
  }
  const docEl = createMockElement("__documentElement", "html");
  docEl.setAttribute("data-host-lang", "en");
  const storage = new Map();
  const fetchedURLs = [];

  const mockDocument = {
    documentElement: docEl,
    hidden: false,
    body: createMockElement("__body", "body"),
    getElementById(id) {
      return elements.get(id) || null;
    },
    createElement(tag) {
      return createMockElement("", tag);
    },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    addEventListener() {},
    execCommand() { return true; },
  };

  const mockWindow = {
    __NEXUS_EN_BASE: enLocale,
    location: {
      pathname,
      origin: "https://silo.example",
      href: `https://silo.example${pathname}`,
    },
    addEventListener() {},
    open() {},
  };

  const mockState = {
    plugin_version: "1.7.0-beta.2",
    is_prerelease: true,
    has_tmdb_key: true,
    is_supporter: true,
    lists: [
      { id: -1, category: "watchlist", name: "Watchlist", items: 3, mediatype: "movie" },
      { id: 101, category: "my", name: "Cinema Picks", items: 12, mediatype: "movie" },
    ],
    rules: {
      "-2": { list_id: -2, enabled: true, custom_title: "Nexus Talk", automate_enabled: false },
      "-1": { list_id: -1, enabled: true, custom_title: "Watchlist", automate_enabled: false },
    },
    libraries: [{ id: "lib-1", name: "Movies", type: "movies" }],
    credentials: [
      { provider: "mdblist", status: "valid", valid: true },
      { provider: "silo", status: "valid", valid: true },
      { provider: "sabnzbd", status: "valid", valid: true },
      { provider: "tmdb", status: "valid", valid: true },
    ],
    sabnzbd: { enabled: true, url: "http://sabnzbd.local:8080", has_api_key: true, three_tier_priority: true },
    fail_safe: { active: false, sabnzbd_ok: true, radarr_ok: true, sonarr_ok: true, missing_providers: [], paused_nzo_count: 0, message: "" },
    telegram: {
      configured: true,
      has_bot_token: true,
      bot_username: "home_nexus_bot",
      bot_name: "Home Nexus",
      two_way_verified: true,
      two_way_verified_at: "2026-12-04T20:00:00Z",
      poller_running: true,
      authorized_chats: [{ chat_id: 2002, title: "Home Sofa", username: "homeuser", type: "private" }],
    },
    nexus_talk_status: {
      connected: true,
      bot_username: "home_nexus_bot",
      two_way_verified: true,
      active_orders: 0,
      last_delivery_title: "Inception",
      last_delivery_at: "2026-12-05T10:00:00Z",
      total_ordered: 3,
      total_delivered: 2,
    },
    nexus_talk: {
      presets: [
        { id: "nt-4k", name: "4K Movie", radarr_quality_profile_id: 1, radarr_root_folder: "/movies" },
      ],
      max_presets: 10,
      default_preset_id: "nt-4k",
      notifications: {
        notify_new_download: true,
        notify_failed: true,
        notify_deletion_warning: true,
        notify_daily_summary: false,
        respect_quiet_hours: true,
        silent_status_updates: true,
        silent_all_messages: false,
      },
      item_count: 2,
    },
    share_providers: [
      { name: "imdb", label: "IMDb", media_types: ["movie"], status: "active" },
      { name: "tmdb", label: "TMDb", media_types: ["movie"], status: "active" },
      { name: "rottentomatoes", label: "Rotten Tomatoes", media_types: ["movie"], status: "active" },
      { name: "letterboxd", label: "Letterboxd", media_types: ["movie"], status: "active" },
    ],
    scheduler: { enabled: true, interval_minutes: 60 },
    radarr: { enabled: true, url: "http://radarr.local:7878", has_api_key: true, default_quality_profile_id: 1, default_root_folder: "/movies" },
    sonarr: { enabled: false },
  };

  const sandbox = {
    window: mockWindow,
    document: mockDocument,
    navigator: { language: "en-US", clipboard: { writeText: async () => {} } },
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
      removeItem: (k) => storage.delete(k),
    },
    sessionStorage: {
      getItem: () => null,
      setItem: () => {},
      removeItem: () => {},
    },
    Intl,
    URL,
    URLSearchParams,
    Blob,
    Map,
    Set,
    Math,
    Date,
    performance,
    Promise,
    JSON,
    console,
    setTimeout: () => 1,
    clearTimeout: () => {},
    setInterval: () => 1,
    clearInterval: () => {},
    fetch: async (url) => {
      fetchedURLs.push(String(url));
      if (options.failLocales && String(url).includes("locales/")) {
        return { ok: false, status: 500, json: async () => ({}), text: async () => "HTTP 500" };
      }
      if (String(url).includes("locales/index.json")) {
        return { ok: true, status: 200, json: async () => [{ tag: "en", name: "English", dir: "ltr" }] };
      }
      if (String(url).includes("locales/en.json")) {
        return { ok: true, status: 200, json: async () => enLocale };
      }
      if (String(url).includes("api/state")) {
        return { ok: true, status: 200, json: async () => mockState };
      }
      if (String(url).includes("api/logs")) {
        return { ok: true, status: 200, json: async () => ({ entries: [] }) };
      }
      if (String(url).includes("api/posters/catalog")) {
        return { ok: true, status: 200, json: async () => ({ builtin_poster_templates: [], poster_fonts: [], poster_emojis: [] }) };
      }
      if (String(url).includes("api/arr/probe")) {
        return { ok: true, status: 200, json: async () => ({ radarr: { ok: true, quality_profiles: [{ id: 1, name: "HD-1080p" }], root_folders: [{ path: "/movies" }] } }) };
      }
      if (String(url).includes("api/events")) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            ok: true,
            total: 1,
            items: [{ event_id: 1, module: "nexus_talk", category: "delivered", title: "Inception", year: 2010, list_id: -2, list_name: "Nexus Talk", summary: "Delivered Inception", timestamp: "2026-12-05T10:00:00Z" }]
          })
        };
      }
      if (String(url).includes("api/statistics")) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            ok: true,
            module: "all",
            window: "30d",
            windows: { "30d": { runs_count: 4, ordered_count: 3, delivered_count: 2 } },
            lists: [],
            quality_tiers: {},
            recent_events: []
          })
        };
      }
      if (String(url).includes("api/backups")) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            backups: [{ file: "nexus-backup-2026-12-05-060000.zip", created_at: "2026-12-05T05:00:00Z", trigger: "scheduled", trigger_label: "Scheduled 06:00", size_bytes: 20480 }],
            retention_days: 14
          })
        };
      }
      return { ok: true, status: 200, json: async () => ({ ok: true }) };
    },
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  for (const scriptFile of scriptPaths) {
    vm.runInContext(fs.readFileSync(scriptFile, "utf8"), sandbox, { filename: scriptFile });
  }
  return { sandbox, elements, fetchedURLs, evalCode: (code) => vm.runInContext(code, sandbox) };
}

(async function main() {
  // 1. Verify Silo plugin-content path resolution never strips /plugins/<id>/
  for (const p of [
    "/api/v2/plugin-content/plugins/24/",
    "/api/v2/plugin-content/plugins/24",
    "/api/v2/plugin-content/plugins/24/index.html",
  ]) {
    const { sandbox } = buildHarness(p);
    assert.strictEqual(
      sandbox.resolvePluginPath("api/state"),
      "/api/v2/plugin-content/plugins/24/api/state",
      `path resolution failed for ${p}`
    );
    assert.strictEqual(
      sandbox.resolvePluginPath("/locales/en.json"),
      "/api/v2/plugin-content/plugins/24/locales/en.json",
      `locale resolution failed for ${p}`
    );
  }
  const direct = buildHarness("/ui/");
  assert.strictEqual(direct.sandbox.resolvePluginPath("api/state"), "api/state");

  // 2. Simulate full Silo boot where locales/en.json returns HTTP 500 -> window.__NEXUS_EN_BASE prevents raw keys!
  const silo = buildHarness("/api/v2/plugin-content/plugins/24/", { failLocales: true });
  await silo.sandbox.init();
  await silo.sandbox.loadLogs();
  assert(
    silo.fetchedURLs.some((u) => u.startsWith("/api/v2/plugin-content/plugins/24/api/state")),
    `Expected prefixed api/state fetch, got ${JSON.stringify(silo.fetchedURLs)}`
  );
  assert(
    silo.fetchedURLs.some((u) => u.startsWith("/api/v2/plugin-content/plugins/24/api/logs")),
    `Expected prefixed api/logs fetch, got ${JSON.stringify(silo.fetchedURLs)}`
  );
  assert.strictEqual(silo.elements.get("btnMasterSettings").textContent, enLocale.settingsBtn);
  assert.notStrictEqual(silo.elements.get("btnMasterSettings").textContent, "settingsBtn");
  assert.strictEqual(silo.sandbox.t("masterSettingsTitle"), enLocale.masterSettingsTitle);
  assert.strictEqual(silo.sandbox.t("notFetched"), enLocale.notFetched);

  // 3. Verify v1.7.0 Settings structure, Nexus List rebrand, Interface TMDB card, 6 Providers, Statistics, Logs & Feedback.
  for (const deadId of [
    "dryRunTopbarPill", "swGeneralDebugSimulate", "automateSubTabLab", "betaDeleteModal", "histFilterLab",
    "masterTabDateTime", "masterTabUiLanguage", "masterTabScheduler", "swGeneralDebugLogging",
    "automateSubTabServers", "radarrEnabledChk", "sonarrEnabledChk", "auditExportModuleSelect"
  ]) {
    assert.strictEqual(silo.elements.get(deadId), undefined, `Expected purged DOM element ${deadId} to be absent`);
  }
  for (const tabId of [
    "masterTabGeneral", "masterTabInterface", "masterTabProviders", "masterTabNexusList",
    "masterTabAutomate", "masterTabNexusTalk", "masterTabPoster", "masterTabStatistics",
    "masterTabLogs", "masterTabGithub", "masterTabWhatsNew", "masterTabAbout"
  ]) {
    assert(silo.elements.get(tabId), `Expected 12-section Settings tab ${tabId} to exist`);
  }
  assert(silo.elements.get("generalSubTabOverview") && silo.elements.get("generalSubTabBackup") && silo.elements.get("btnBackupNow"), "Expected General Overview & Backup controls");
  assert(silo.elements.get("interfaceTmdbCard") && silo.elements.get("interfaceTmdbRequiredBadge"), "Expected Interface HD Backdrops & Ken Burns card");
  assert(silo.elements.get("providerSubTabStatus") && silo.elements.get("providerPaneStatus") && silo.elements.get("providerSubTabSabnzbd") && silo.elements.get("providerSubTabRadarr") && silo.elements.get("providerSubTabSonarr"), "Expected 7-tab Providers section");
  assert(silo.elements.get("swSabnzbdEnabled") && silo.elements.get("swRadarrEnabled") && silo.elements.get("swSonarrEnabled"), "Expected SABnzbd, Radarr & Sonarr ON/OFF switches in Providers");
  assert(silo.elements.get("nlSubTabOverview") && silo.elements.get("nlSubTabMdblist"), "Expected Nexus List Overview & MDBList subtabs");
  assert(silo.elements.get("automateSubTabConfig") && silo.elements.get("radarrConfigCardTitle") && silo.elements.get("sonarrConfigCardTitle") && silo.elements.get("sabnzbdConfigCardTitle") && silo.elements.get("swThreeTierPriority"), "Expected Automate Config Radarr/Sonarr/SABnzbd split + 3-tier switch");
  assert(silo.elements.get("btnSettingsNavBurger") && silo.elements.get("automateJobsCompletedList") && silo.elements.get("automateFailSafeBanner") && silo.elements.get("ntFailSafeBanner"), "Expected responsive Settings burger, redesigned Jobs & Fail-Safe banners");
  assert(silo.elements.get("btnExportAudit24h") && silo.elements.get("btnExportAudit48h"), "Expected 24h & 48h audit export buttons in Statistics");

  // Frontpage 2-row balanced STATUS card check (Nexus List + Nexus Talk top row, Nexus Automate bottom row).
  silo.sandbox.renderFrontStatusSection();
  assert(silo.elements.get("frontStatusSyncBox").innerHTML.includes("Nexus List"), "Expected Nexus List title on frontpage status");
  assert(!silo.elements.get("frontStatusSyncBox").innerHTML.includes("Nexus Sync"), "Expected old Nexus Sync label absent from frontpage status");
  assert(silo.elements.get("frontStatusNexusTalkBox").innerHTML.includes("Inception"), "Expected Nexus Talk latest delivery on frontpage status");
  assert(silo.elements.get("frontStatusAutomateBox").innerHTML.includes("Nexus Automate"), "Expected Nexus Automate title on frontpage status");
  assert(silo.elements.get("btnFrontStatusStatistics").textContent.includes("Statistics"), "Expected Statistics quick-jump button on frontpage status");

  silo.sandbox.applyStaticTranslations();
  assert.strictEqual(silo.elements.get("masterTabLogs").textContent, "Logs");
  assert.strictEqual(silo.elements.get("lblLogTitle").textContent, "Logs (30-day retention)");
  assert.strictEqual(silo.elements.get("masterTabGithub").textContent, "Feedback");
  assert.strictEqual(silo.elements.get("masterTabNexusList").textContent, "Nexus List");

  // Verify Fail-Safe banner rendering & sticky opaque history headers are intact
  silo.evalCode('state.fail_safe = { active: true, sabnzbd_ok: true, radarr_ok: false, sonarr_ok: true, missing_providers: ["Radarr"], paused_nzo_count: 2 }; renderFailSafeBanners();');
  assert(!silo.elements.get("automateFailSafeBanner").classList.contains("hidden"), "Expected Automate Fail-Safe banner visible when Radarr is unhealthy");
  assert(!silo.elements.get("ntFailSafeBanner").classList.contains("hidden"), "Expected Nexus Talk Fail-Safe banner visible when Radarr is unhealthy");
  assert(silo.elements.get("automateFailSafeBody").textContent.includes("Radarr"), "Expected missing provider name in Automate Fail-Safe banner");
  assert(silo.elements.get("ntFailSafeBody").textContent.includes("Radarr"), "Expected missing provider name in Nexus Talk Fail-Safe banner");

  // Verify TMDB disabled indicator when TMDb key is absent
  silo.evalCode('state.credentials = [{ id: "mdblist", status: "valid" }, { id: "silo", status: "valid" }, { id: "tmdb", status: "not_configured" }]; state.has_tmdb_key = false; populateTMDBSettingsUI();');
  assert(silo.elements.get("interfaceTmdbCard").classList.contains("tmdb-section-disabled"), "Expected Interface TMDb card greyed out when key invalid/missing");
  assert(!silo.elements.get("interfaceTmdbRequiredBadge").classList.contains("hidden"), "Expected TMDb API key required badge shown when key missing");

  silo.sandbox.renderNexusTalkPanel();
  assert(silo.elements.get("ntSubTabPresets").classList.contains("active"), "Presets tab should be default active");
  assert(silo.elements.get("ntPresetsList").innerHTML.includes("Preset:"), "Expected Preset: badge prefix on preset card");
  assert(silo.elements.get("ntPresetsList").innerHTML.includes("/express"), "Expected /express badge on default preset card");
  assert(!silo.elements.get("ntPresetsList").innerHTML.includes("/justdownload"), "Expected /justdownload purged from preset card");
  assert(silo.elements.get("lblNtJustDownloadDefault").textContent.includes("/express"), "Expected /express Default Preset label");
  assert(silo.elements.get("ntJustDownloadDefaultHint").innerHTML.includes("/express"), "Expected /express hint");
  assert(!silo.elements.get("ntJustDownloadDefaultHint").innerHTML.includes("/justdownload"), "Expected /justdownload purged from UI hint");
  assert(
    silo.elements.get("ntSubTabNotifications") && silo.elements.get("ntSubTabProviders") && silo.elements.get("ntSubTabHistory"),
    "Missing Notifications, Share Providers, or History tabs"
  );
  assert(!silo.elements.get("ntPanePresets").classList.contains("hidden"), "Presets pane should be visible by default");
  assert(silo.elements.get("ntPaneNotifications").classList.contains("hidden"), "Notifications pane should start hidden");
  silo.sandbox.switchNexusTalkSubTab("notifications");
  assert(!silo.elements.get("ntPaneNotifications").classList.contains("hidden"), "Notifications pane should become visible");
  silo.sandbox.switchNexusTalkSubTab("providers");
  assert(!silo.elements.get("ntPaneProviders").classList.contains("hidden"), "Providers pane should become visible");
  silo.sandbox.switchNexusTalkSubTab("history");
  assert(!silo.elements.get("ntPaneHistory").classList.contains("hidden"), "History pane should become visible");

  silo.sandbox.populateTelegramSettingsUI();
  const badge = silo.elements.get("tgTwoWayBadge");
  assert(badge.classList.contains("verified-green") && badge.textContent.includes("2-Way Verified"), `Expected green 2-Way Verified badge, got ${badge.className} / ${badge.textContent}`);
  assert.strictEqual(silo.elements.get("btnTgDownloadLogo").href, "/api/v2/plugin-content/plugins/24/api/telegram/logo");

  silo.sandbox.render();
  const gridHtml = silo.elements.get("listsContainer").innerHTML;
  const ntCardPos = gridHtml.indexOf("nexustalk-badge");
  const wlCardPos = gridHtml.indexOf("Watchlist");
  assert(ntCardPos >= 0, "Expected pinned Nexus Talk card in grid");
  assert(gridHtml.includes("nt-locked-title-input") && gridHtml.includes("readonly disabled"), "Expected locked golden Nexus Talk card");
  assert(wlCardPos > ntCardPos, "Expected Nexus Talk card pinned before Watchlist");

  console.log("OK: ui_smoke_test.js passed all Silo path, rebrand, simulate purge, 3-block Settings, 4-tab Nexus Talk, and STATUS checks.");
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
