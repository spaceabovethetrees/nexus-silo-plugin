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
  renderAutoEventSwitch();
  if (activeMasterTab === "general" && activeGeneralSubTab === "backup" && typeof loadBackupsUI === "function") {
    loadBackupsUI(false);
  }
}

function openMasterSettingsGeneral() {
  openMasterSettingsModal("general");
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


function applyJobUI() {
  const job = state.job || {};
  const btnRefresh = document.getElementById("btnRefresh");
  const btnSyncAll = document.getElementById("btnSyncAll");
  const freeTier = isFreeTierAccount();
  if (job.running) {
    if (btnRefresh) btnRefresh.disabled = true;
    if (btnSyncAll) btnSyncAll.disabled = true;
  } else {
    if (btnRefresh) btnRefresh.disabled = false;
    if (btnSyncAll) btnSyncAll.disabled = freeTier;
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
  safeUiCall("updateBackLink", () => updateBackLink());
  safeUiCall("renderAutoEventSwitch", () => renderAutoEventSwitch());
  safeUiCall("renderLogsHeaderDebugSwitch", () => renderLogsHeaderDebugSwitch());
  safeUiCall("renderStatusFilter", () => renderStatusFilter());
  safeUiCall("renderHeroBackdrop", () => renderHeroBackdrop());
  safeUiCall("renderSupporterGate", () => renderSupporterGate());
  safeUiCall("populateAboutPanel", () => populateAboutPanel());
  if (prevTmdbValid !== isTMDBValid() || !isTMDBValid()) {
    safeUiCall("populateArtworkSettings", () => {
      populateArtworkSourceSelect("master");
      updateArtworkControlsAvailability("master");
      populateArtworkSourceSelect("studio");
      updateArtworkControlsAvailability("studio");
      populateTMDBSettingsUI();
    });
  }
  if (activeMasterTab === "general") {
    safeUiCall("renderGeneralPanel", () => renderGeneralPanel());
  }
  if (activeMasterTab === "nexuslist") {
    safeUiCall("renderSchedulerPanel", () => renderSchedulerPanel());
    if (typeof populateMDBListSettingsUI === "function") {
      safeUiCall("populateMDBListSettingsUI", () => populateMDBListSettingsUI());
    }
  }
  if (activeMasterTab === "statistics" && typeof renderStatisticsPanel === "function") {
    safeUiCall("renderStatisticsPanel", () => renderStatisticsPanel(false));
  }
  if (activeMasterTab === "automate") {
    safeUiCall("renderAutomateTabLive", () => {
      if (activeAutomateSubTab === "overview") {
        if (opts.refreshArrConfig && typeof populateOverviewUI === "function") {
          populateOverviewUI();
        } else if (typeof renderAutomateOverviewForecast === "function") {
          renderAutomateOverviewForecast();
        }
      } else if (activeAutomateSubTab === "jobs") {
        if (typeof renderAutomateJobsTab === "function") {
          renderAutomateJobsTab();
        }
      } else if (activeAutomateSubTab === "lists") {
        patchAutomateListsLiveUI();
      } else if (activeAutomateSubTab === "history") {
        renderAutomateHistoryTab(false);
      } else if ((activeAutomateSubTab === "config" || activeAutomateSubTab === "servers") && opts.refreshArrConfig) {
        populateArrConfigUI();
      }
    });
  }
  if (activeMasterTab === "providers" && activeProviderSubTab === "status") {
    safeUiCall("renderStatusPanel", () => renderStatusPanel());
  }
  if (activeMasterTab === "providers" && activeProviderSubTab === "telegram" && typeof populateTelegramSettingsUI === "function") {
    safeUiCall("populateTelegramSettingsUI", () => populateTelegramSettingsUI());
  }
  if (activeMasterTab === "nexustalk" && typeof renderNexusTalkPanel === "function") {
    safeUiCall("renderNexusTalkPanel", () => renderNexusTalkPanel());
  }
  if (typeof patchAutomateSetupModalLiveUI === "function") {
    safeUiCall("patchAutomateSetupModalLiveUI", () => patchAutomateSetupModalLiveUI());
  }
  if ((isMDBListValid() || isTMDBValid()) && (!Array.isArray(state.hero_backdrops) || state.hero_backdrops.length === 0) && !heroRetryScheduled) {
    heroRetryScheduled = true;
    setTimeout(() => { loadState(false).catch(() => {}); }, 2500);
  }

  if (captureInitialOrder) {
    initialActiveOrder = new Set();
    Object.values(state.rules || {}).forEach(r => {
      if (r && r.enabled) initialActiveOrder.add(r.list_id);
    });
  }
  safeUiCall("applyJobUI", () => applyJobUI());
  safeUiCall("renderFrontAutomateStatsSection", () => renderFrontAutomateStatsSection());
  safeUiCall("renderFrontStatusSection", () => renderFrontStatusSection());
  safeUiCall("startFrontAutomatePollIfNeeded", () => startFrontAutomatePollIfNeeded());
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


function renderRequiredCredentialsGate() {
  const banner = document.getElementById("requiredCredentialsBanner");
  const titleEl = document.getElementById("reqCredBannerTitle");
  const bodyEl = document.getElementById("reqCredBannerBody");
  const listEl = document.getElementById("reqCredBannerList");
  const settingsBtn = document.getElementById("reqCredBannerSettingsBtn");
  const recheckBtn = document.getElementById("reqCredBannerRecheckBtn");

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
    const reqs = creds.filter(c => c && (c.id === "mdblist" || c.id === "silo"));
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
      return `<span class="status-cred-badge ${cls}">${escapeHtml(getCredentialDisplayName(c))}: ${escapeHtml(badgeText)}</span>`;
    }).join("");
  }

  const reqMissingOrInvalid = stateLoadedOnce && !areRequiredCredentialsValid();
  if (banner) {
    banner.classList.toggle("hidden", !reqMissingOrInvalid);
  }
  return reqMissingOrInvalid;
}

function openFreeTierSettingsModal() {
  setTextById("freeTierModalTitle", t("freeTierModalTitle"));
  setTextById("freeTierModalBody", t("freeTierModalBody"));
  setTextById("freeTierModalCta", t("freeTierModalCta"));
  setTextById("freeTierModalDisclaimer", t("freeTierModalDisclaimer"));
  document.getElementById("freeTierSettingsModal")?.classList.add("open");
  syncModalOpenBodyClass();
}

function closeFreeTierSettingsModal() {
  document.getElementById("freeTierSettingsModal")?.classList.remove("open");
  syncModalOpenBodyClass();
}

function renderSupporterGate() {
  const banner = document.getElementById("freeTierWarningBanner");
  const reqGated = renderRequiredCredentialsGate();
  const isFree = !reqGated && stateLoadedOnce && isFreeTierAccount();

  setTextById("freeTierBannerTitle", t("freeTierBannerTitle"));
  setTextById("freeTierBannerText", t("freeTierBannerText"));
  setTextById("freeTierBannerLink", t("freeTierBannerLink"));

  if (banner) {
    banner.classList.toggle("hidden", !isFree);
  }
  document.body.classList.remove("supporter-gated", "credentials-gated");
  const workspace = document.getElementById("mainWorkspace");
  if (workspace) {
    workspace.inert = false;
    workspace.removeAttribute("aria-hidden");
  }
}

async function runLiveCredentialValidation() {
  if (credentialsValidating) return;
  credentialsValidating = true;
  const prevReqValid = areRequiredCredentialsValid();
  renderRequiredCredentialsGate();
  if (activeMasterTab === "providers" && activeProviderSubTab === "status") renderStatusPanel();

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
    if (activeMasterTab === "providers" && activeProviderSubTab === "status") renderStatusPanel();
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
  const myListsUrl = formatExternalMDBListHref("https://mdblist.com/mylists/");
  const dashboardUrl = formatExternalMDBListHref("https://mdblist.com/dashboard/");
  const ctaGroup = `
    <div class="profile-cta-group">
      <a class="mylists-cta" href="${escapeHtml(myListsUrl)}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("myListsBtn"))}</a>
      <a class="dashboard-cta" href="${escapeHtml(dashboardUrl)}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("dashboardBtn"))}</a>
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

function isMasterAutomateTabOpen() {
  const modal = document.getElementById("masterSettingsModal");
  return Boolean(modal && modal.classList.contains("open") && activeMasterTab === "automate");
}

function hasActiveAutomatePollingWork() {
  const orders = Array.isArray(state?.automate_orders) ? state.automate_orders : [];
  const activeOrders = orders.some(o => ["ordered", "searching", "downloading", "importing", "indexing"].includes(String(o.status || "").toLowerCase()));
  const jobAuto = Boolean(state?.job?.running && state?.job?.kind === "automate");
  if (activeOrders || jobAuto) return true;
  if (isMasterAutomateTabOpen() && (state?.automate_has_active_orders || activeAutomateSubTab === "jobs" || activeAutomateSubTab === "history")) {
    return true;
  }
  return false;
}

async function pollAutomateStateNow() {
  if (document.hidden) return;
  if (automatePollInFlight) return automatePollInFlight;
  automatePollInFlight = (async () => {
    try {
      await loadState(false, { skipJobPollKick: true });
    } catch (_) {
    } finally {
      automatePollInFlight = null;
    }
  })();
  return automatePollInFlight;
}

function stopFrontAutomatePolling() {
  if (unifiedAutomatePollTimer) {
    clearInterval(unifiedAutomatePollTimer);
    unifiedAutomatePollTimer = null;
  }
}

function syncUnifiedAutomatePolling() {
  if (!hasActiveAutomatePollingWork()) {
    stopFrontAutomatePolling();
    return;
  }
  if (!unifiedAutomatePollTimer) {
    unifiedAutomatePollTimer = setInterval(() => {
      if (!hasActiveAutomatePollingWork()) {
        stopFrontAutomatePolling();
        return;
      }
      pollAutomateStateNow();
    }, 3500);
  }
}

function startFrontAutomatePollIfNeeded() {
  syncUnifiedAutomatePolling();
}

let activeFrontStatsWindow = "30d";

function formatBytesHuman(bytes) {
  const b = Number(bytes || 0);
  if (!Number.isFinite(b) || b <= 0) return "0 MB";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let idx = 0;
  let val = b;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  const fixed = val >= 10 || idx <= 2 ? val.toFixed(1) : val.toFixed(2);
  return `${fixed.replace(/\.0$/, "")} ${units[idx]}`;
}

function setFrontStatsWindow(win) {
  const valid = ["24h", "7d", "30d", "365d", "all_time"];
  activeFrontStatsWindow = valid.includes(win) ? win : "30d";
  renderFrontAutomateStatsSection();
}

function renderFrontAutomateStatsSection() {
  const sec = document.getElementById("frontAutomateStatsSection");
  if (!sec) return;
  const stats = state?.automate_stats;
  if (!stats || !stats.show_front_card) {
    sec.classList.add("hidden");
    sec.innerHTML = "";
    return;
  }
  sec.classList.remove("hidden");
  const winKeys = [
    ["24h", t("statsWin24h")],
    ["7d", t("statsWin7d")],
    ["30d", t("statsWin30d")],
    ["365d", t("statsWin365d")],
    ["all_time", t("statsWinAllTime")]
  ];
  const curWin = (stats.windows && stats.windows[activeFrontStatsWindow]) || {};
  const ordered = Number(curWin.ordered_count || 0);
  const delivered = Number(curWin.delivered_count || 0);
  const watched = Number(curWin.watched_count || 0);
  const watchPct = Number(curWin.watch_through_pct || 0);
  const deletedWatched = Number(curWin.deleted_watched_count || 0);
  const freedBytes = Number(curWin.freed_bytes || 0);

  const tabsHtml = winKeys.map(([k, lbl]) =>
    `<button type="button" class="sm automate-hist-pill ${activeFrontStatsWindow === k ? "active" : ""}" onclick="setFrontStatsWindow('${k}')">${escapeHtml(lbl)}</button>`
  ).join("");

  const fetchedSub = ordered > 0
    ? escapeHtml(t("frontStatsOrderedSub", { count: ordered.toLocaleString(currentLang) }))
    : escapeHtml(t("frontStatsSyncedSub"));
  const watchedSub = delivered > 0
    ? escapeHtml(t("frontStatsWatchPctSub", { pct: watchPct.toFixed(watchPct % 1 === 0 ? 0 : 1) }))
    : escapeHtml(t("frontStatsNoneSub"));
  const freedSub = freedBytes > 0
    ? escapeHtml(t("frontStatsFreedSub", { size: formatBytesHuman(freedBytes) }))
    : escapeHtml(t("frontStatsSpaceSavedSub"));

  sec.innerHTML = `
    <div class="card front-stats-card">
      <div class="front-stats-head">
        <div class="front-stats-title-row">
          <h2 id="frontAutomateStatsTitle" class="front-stats-title">${escapeHtml(t("frontStatsTitle"))}</h2>
          <span class="front-stats-sub">${escapeHtml(t("frontStatsSubtitle"))}</span>
        </div>
        <div class="automate-history-filters">${tabsHtml}</div>
      </div>
      <div class="front-stats-grid">
        <div class="front-stats-metric">
          <span class="front-stats-metric-label">${escapeHtml(t("frontStatsFetchedLbl"))}</span>
          <span class="front-stats-metric-val">${delivered.toLocaleString(currentLang)}</span>
          <span class="front-stats-metric-sub">${fetchedSub}</span>
        </div>
        <div class="front-stats-metric">
          <span class="front-stats-metric-label">${escapeHtml(t("frontStatsWatchedLbl"))}</span>
          <span class="front-stats-metric-val">${watched.toLocaleString(currentLang)}</span>
          <span class="front-stats-metric-sub">${watchedSub}</span>
        </div>
        <div class="front-stats-metric">
          <span class="front-stats-metric-label">${escapeHtml(t("frontStatsCleanedLbl"))}</span>
          <span class="front-stats-metric-val">${deletedWatched.toLocaleString(currentLang)}</span>
          <span class="front-stats-metric-sub">${freedSub}</span>
        </div>
      </div>
    </div>
  `;
}

function isNexusTalkOrderRecord(ord) {
  if (!ord) return false;
  if (String(ord.owner_tag || "").toLowerCase() === "nexus-talk") return true;
  if (Number(ord.list_id) === NEXUS_TALK_LIST_ID) return true;
  return Boolean(ord.nexus_talk_request);
}

function renderFrontStatusSection() {
  setTextById("frontStatusTitle", t("frontStatusTitle"));
  const activeStatusSet = new Set(["ordered", "searching", "downloading", "importing", "indexing"]);
  const allOrders = Array.isArray(state?.automate_orders) ? state.automate_orders : [];

  // --- Top Left: Nexus Sync ---
  const syncBox = document.getElementById("frontStatusSyncBox");
  if (syncBox) {
    const job = state?.job || {};
    const autoOn = state?.auto_sync_on_event !== false;
    const sc = state?.scheduler || {};
    const intervalMins = typeof sc.interval_minutes === "number" ? sc.interval_minutes : 60;
    const schedLabel = getScheduleIntervalLabel(intervalMins);

    const badgesHTML = `
      <div class="front-status-badges">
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
      const enabledRules = Object.values(state?.rules || {}).filter(r => r && r.enabled && r.list_id !== NEXUS_TALK_LIST_ID);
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

  // --- Top Right: Nexus Talk ---
  const talkBox = document.getElementById("frontStatusNexusTalkBox");
  if (talkBox) {
    const tg = state?.telegram || {};
    const ntStat = state?.nexus_talk_status || {};
    const connected = Boolean(ntStat.connected || tg.configured);
    const twoWay = Boolean(ntStat.two_way_verified || tg.two_way_verified);
    const botUname = String(ntStat.bot_username || tg.bot_username || "").trim();
    const talkActiveOrders = allOrders.filter(o => isNexusTalkOrderRecord(o) && activeStatusSet.has(String(o.status || "").toLowerCase()));
    const isTalkActive = talkActiveOrders.length > 0 || Number(ntStat.active_orders || 0) > 0;

    let statusPillHTML = `<span class="badge">${escapeHtml(t("tgStatusNotConnected"))}</span>`;
    if (connected && twoWay) {
      statusPillHTML = `<span class="badge ok">✓ ${escapeHtml(t("tgTwoWayVerified"))}</span>`;
    } else if (connected) {
      statusPillHTML = `<span class="badge automate-pending">${escapeHtml(t("tgTwoWayUnverified"))}</span>`;
    }
    const botBadgeHTML = botUname
      ? `<span class="badge">@${escapeHtml(botUname)}</span>`
      : "";

    let talkBodyHTML = "";
    let talkCls = "";
    if (isTalkActive && talkActiveOrders.length > 0) {
      talkCls = "is-running";
      const lead = pickPriorityBannerOrder(talkActiveOrders) || talkActiveOrders[0];
      const qualTxt = String(lead.quality_name || lead.quality_tier || "").trim();
      const stageTxt = String(lead.sabnzbd_stage || lead.status_detail || lead.title || "Downloading").trim();
      const pct = ["downloading", "importing", "indexing"].includes(String(lead.status || "").toLowerCase())
        ? Math.max(0, Math.min(100, Number(lead.progress_pct || 0)))
        : null;
      const etaTxt = lead.time_left ? ` · ${lead.time_left}` : "";
      const progressBar = pct !== null
        ? `<div class="automate-live-progress"><div class="automate-live-progress-bar" style="width:${pct.toFixed(0)}%"></div></div>`
        : `<div class="front-sync-marquee"><div class="front-sync-marquee-bar"></div></div>`;
      const chips = `<div class="automate-order-chips">${talkActiveOrders.map(formatOrderChipLabel).join("")}</div>`;
      talkBodyHTML = `
        <div class="front-nt-progress-wrap">
          <div class="front-nt-line">
            <span class="front-sync-line is-running">${spinnerHTML()} <span>${escapeHtml(stageTxt + (lead.title && stageTxt !== lead.title ? ` — ${lead.title}` : "") + etaTxt)}</span></span>
            ${qualTxt ? `<span class="badge">${escapeHtml(qualTxt)}</span>` : ""}
          </div>
          ${progressBar}
          ${chips}
        </div>
      `;
    } else if (!connected) {
      talkBodyHTML = `
        <div class="front-sync-line is-idle">
          <span class="front-sync-text">${escapeHtml(t("statusNexusTalkDisconnected"))}</span>
        </div>
      `;
    } else {
      talkCls = twoWay ? "is-ok" : "";
      const totalOrd = Number(ntStat.total_ordered || 0);
      const totalDel = Number(ntStat.total_delivered || 0);
      const lastTitle = String(ntStat.last_delivery_title || "").trim();
      const lastAt = ntStat.last_delivery_at ? formatDateTime(ntStat.last_delivery_at) : "";
      const summaryLine = lastTitle
        ? t("statusNexusTalkLatestDelivery", { title: lastTitle, time: lastAt || "—" })
        : t("statusNexusTalkReadyIdle");
      talkBodyHTML = `
        <div class="front-sync-line ${twoWay ? "is-ok" : "is-idle"}">
          ${twoWay ? `<span class="front-status-dot ok" aria-hidden="true">✓</span>` : ""}
          <span class="front-sync-text">${escapeHtml(summaryLine)}</span>
        </div>
        <div class="front-nt-meta">${escapeHtml(t("statusNexusTalkTotals", { ordered: totalOrd.toLocaleString(currentLang), delivered: totalDel.toLocaleString(currentLang) }))}</div>
      `;
    }

    talkBox.className = `front-status-subcard ${talkCls}`;
    talkBox.innerHTML = `
      <div class="front-subcard-head">
        <span class="front-subcard-title">${escapeHtml(t("masterTabNexusTalk"))}</span>
        <div class="front-status-badges">
          ${botBadgeHTML}
          ${statusPillHTML}
        </div>
      </div>
      <div class="front-subcard-body">${talkBodyHTML}</div>
    `;
  }

  // --- Bottom Row (Full Width): Nexus Automate ---
  const autoBox = document.getElementById("frontStatusAutomateBox");
  if (autoBox) {
    const activeOrders = allOrders.filter(o =>
      !isNexusTalkOrderRecord(o) &&
      activeStatusSet.has(String(o.status || "").toLowerCase())
    );
    const jobRunningAutomate = Boolean(state?.job?.running && state?.job?.kind === "automate");

    const quietBadge = state?.automate_quiet_hours_active
      ? `<span class="badge automate-quiet-badge">${escapeHtml(state.automate_quiet_hours_until ? t("automateQuietActiveUntil", { time: formatDateTime(state.automate_quiet_hours_until) }) : t("automateQuietActive"))}</span>`
      : "";
    const nextRunAt = state?.automate_pacer?.next_run_at || "";
    const nextJobBadge = nextRunAt
      ? `<span class="badge">${escapeHtml(t("automateNextRunLbl"))} ${escapeHtml(formatDateTime(nextRunAt))}</span>`
      : "";

    let activeBannerHTML = "";
    if (jobRunningAutomate || activeOrders.length > 0) {
      if (activeOrders.length > 0) {
        const bannerOrd = pickPriorityBannerOrder(activeOrders);
        const statusMsg = bannerOrd ? (bannerOrd.sabnzbd_stage ? `${bannerOrd.sabnzbd_stage} — ${bannerOrd.title || ""}` : (bannerOrd.status_detail || t("automateLiveStatusSearching"))) : t("automateRunning");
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
      const trig = String(run.trigger || "").toLowerCase();
      return !trig.startsWith("watched_sweep") && !trig.startsWith("watchdog");
    }).slice(0, 5);

    let runsHTML = "";
    if (visibleRuns.length === 0) {
      runsHTML = `<div class="front-automate-empty">${escapeHtml(t("statusAutomateNone"))}</div>`;
    } else {
      runsHTML = `<div class="front-automate-runs-list">${visibleRuns.map(run => {
        const activeForRun = run.run_id
          ? allOrders.filter(o => o && (o.cycle_id === run.run_id || o.run_id === run.run_id) && activeStatusSet.has(String(o.status || "").toLowerCase())).length
          : 0;
        const inProgressCnt = Math.max(Number(run.in_progress_count || 0), activeForRun);
        const rawTone = String(run.status_tone || "");
        let tone = (rawTone === "error" || rawTone === "warning" || rawTone === "in_progress" || rawTone === "success")
          ? rawTone
          : (run.error ? "error" : (inProgressCnt > 0 ? "in_progress" : ((Number(run.replacements_count || 0) + Number(run.unmatched_count || 0) + Number(run.failed_count || 0)) > 0 ? "warning" : "success")));
        if (inProgressCnt > 0 && tone === "success") {
          tone = "in_progress";
        }
        const timeRange = formatFrontRunTimeRange(run.started_at || run.timestamp, run.ended_at || run.timestamp);

        const listResults = Array.isArray(run.list_results) ? run.list_results : [];
        let listLabel = t("masterTabAutomate");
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
        if (orderedCnt > 0 && deliveredCnt > 0) {
          parts.push(t("statusAutomateDownloadedRatio", { done: deliveredCnt, total: orderedCnt }));
        } else if (orderedCnt > 0) {
          parts.push(t("statusAutomateOrderedCount", { count: orderedCnt }));
        }

        let outcomeText = t("statusAutomateOutcomeSuccess");
        if (run.error) {
          outcomeText = run.error;
        } else if (tone === "error") {
          outcomeText = t("statusAutomateOutcomeFailed");
        } else if (tone === "in_progress") {
          outcomeText = t("statusAutomateOutcomeInProgress", { done: deliveredCnt, total: orderedCnt });
        } else if (tone === "warning") {
          outcomeText = run.notice || t("statusAutomateOutcomeWarnings");
        }
        parts.push(outcomeText);

        return `
          <div class="front-automate-run-row tone-${escapeHtml(tone)}">
            <span class="front-run-dot tone-${escapeHtml(tone)}" aria-hidden="true"></span>
            <span class="front-run-summary">${escapeHtml(parts.join(" · "))}</span>
          </div>
        `;
      }).join("")}</div>`;
    }

    autoBox.className = "front-status-subcard front-status-automate-row";
    autoBox.innerHTML = `
      <div class="front-subcard-head">
        <span class="front-subcard-title">${escapeHtml(t("statusMdblistAutomateTitle"))}</span>
        <div class="front-status-badges">
          ${quietBadge}
          ${nextJobBadge}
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
  const enabledRules = rules.filter(r => r && r.enabled && r.list_id !== NEXUS_TALK_LIST_ID);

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
    const uname = String((state && state.profile && state.profile.username) || l.user_name || "").trim().replace(/^@+/, "");
    return uname ? `https://mdblist.com/@${encodeURIComponent(uname)}/watchlist` : "https://mdblist.com";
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
  const mdblistUrl = formatExternalMDBListHref(buildMDBListURL(l));
  const siloColUrl = buildSiloCollectionsURL(rule.silo_collection_id);
  const freeTier = isFreeTierAccount();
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
      : escapeHtml(String(l.category !== "own" ? l.category : (l.type || l.mediatype || "list")).toUpperCase()));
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
      automateBadge = `<span class="badge automate-pending">${escapeHtml(t("automatePendingBadge", { id: idLabel }))}</span>`;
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
            ${rule.enabled ? `<button id="syncNowBtn-${Number(l.id)}" class="sm" ${(isCardSyncing || freeTier) ? "disabled" : ""} onclick="syncNow(${Number(l.id)})">${isCardSyncing ? `${spinnerHTML()} ` : ""}${escapeHtml(t("syncNow"))}</button>` : ""}
            <div class="list-automate-ctl ${autoDisabledByCap ? "capped" : ""}" title="${escapeHtml(freeTier ? t("freeTierControlDisabled") : (autoDisabledByCap ? t("automateSlotsUsed", { used: autoActiveCount, max: autoMaxLists }) : t("automateToggleTitle")))}">
              <span class="list-ctl-label">${escapeHtml(t("automateToggleLabel"))}</span>
              <button type="button" role="switch" aria-checked="${autoEnabled}" class="silo-switch sm automate-switch ${autoEnabled ? "on" : ""}" ${(autoDisabledByCap || freeTier) ? "disabled" : ""} onclick="toggleAutomate(${Number(l.id)})"></button>
            </div>
            <button type="button" role="switch" aria-checked="${Boolean(rule.enabled)}" class="silo-switch ${rule.enabled ? "on" : ""}" ${freeTier ? "disabled" : ""} title="${escapeHtml(freeTier ? t("freeTierControlDisabled") : "")}" onclick="toggleEnable(${Number(l.id)})"></button>
          </div>
          ${autoEnabled ? `
          <div class="list-top-right-automate-setup">
            <button type="button" class="sm automate-setup-yellow-btn" onclick="openAutomateSetupModal(${Number(l.id)})">${escapeHtml(autoConfigured ? t("automateSetupBtn") : t("automateFinishSetupBtn"))}</button>
          </div>` : ""}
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
              <input type="text" class="full-width" value="${safeCustomTitle}" placeholder="${safeListName}" oninput="scheduleCardFieldSave(${Number(l.id)}, 'custom_title', this.value)" onblur="flushCardFieldSave(${Number(l.id)}, 'custom_title', this.value)" />
            </div>
            <div class="field">
              <label for="descInput-${Number(l.id)}">${escapeHtml(t("customDescLabel"))}</label>
              <textarea id="descInput-${Number(l.id)}" class="desc-textarea" rows="3" placeholder="${escapeHtml(descPlaceholder)}" oninput="scheduleCardFieldSave(${Number(l.id)}, 'description', this.value)" onblur="flushCardFieldSave(${Number(l.id)}, 'description', this.value)">${escapeHtml(customDesc)}</textarea>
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
  const cards = [{ id: NEXUS_TALK_LIST_ID, items: Number(state?.nexus_talk?.item_count || 0) }, ...(state.lists || [])];
  for (const l of cards) {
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
      syncBtn.disabled = isCardSyncing || isFreeTierAccount();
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
    const isAutomateEnabled = !!(rules[l.id] && rules[l.id].automate_enabled);
    if (statusF === "active" && !isEnabled) return false;
    if (statusF === "automate_active" && !isAutomateEnabled) return false;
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
  if (typeof isNexusTalkCardVisible === "function" && isNexusTalkCardVisible() && typeof renderNexusTalkCard === "function") {
    cardsHtml.push(renderNexusTalkCard());
  }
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
    const freeModal = document.getElementById("freeTierSettingsModal");
    if (freeModal && freeModal.classList.contains("open")) {
      closeFreeTierSettingsModal();
      return;
    }
    const confirmModal = document.getElementById("confirmModal");
    if (confirmModal && confirmModal.classList.contains("open")) {
      closeConfirmModal();
      return;
    }
    const candModal = document.getElementById("candidatePreviewModal");
    if (candModal && candModal.classList.contains("open")) {
      closeCandidatePreviewModal();
      return;
    }
    const autoSetupModal = document.getElementById("automateListSetupModal");
    if (autoSetupModal && autoSetupModal.classList.contains("open")) {
      closeAutomateSetupModal();
      return;
    }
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
    const posterModal = document.getElementById("posterModal");
    if (posterModal && posterModal.classList.contains("open")) {
      closePosterModal();
      return;
    }
    const settingsModal = document.getElementById("masterSettingsModal");
    if (settingsModal && settingsModal.classList.contains("open")) {
      closeMasterSettingsModal();
      return;
    }
    document.querySelectorAll(".lib-menu.open").forEach(el => el.classList.remove("open"));
    closeDiscoverPopover();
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
  if (state.rules && state.rules[listId]) return state.rules[listId];
  if (listId === NEXUS_TALK_LIST_ID) {
    return {
      list_id: NEXUS_TALK_LIST_ID, enabled: true, custom_title: "Nexus Talk", description: "",
      library_ids: (state.libraries || []).filter(x => x.type === "movies").map(x => x.id),
      sort_order: "added_desc", hide_when_empty: false, max_items: 0,
      poster_text: "Nexus Talk", poster_auto_title: false
    };
  }
  return {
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
  if (isFreeTierAccount()) {
    openFreeTierSettingsModal();
    return;
  }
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
  if (isFreeTierAccount()) {
    openFreeTierSettingsModal();
    return;
  }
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
    const updatedRule = getRule(listId);
    if (next && !updatedRule.automate_configured && typeof openAutomateSetupModal === "function") {
      openAutomateSetupModal(listId);
    }
  } catch (e) {
    r.automate_enabled = !next;
    render();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function openAutomateForList(listId) {
  if (isFreeTierAccount()) {
    openFreeTierSettingsModal();
    return;
  }
  if (typeof openAutomateSetupModal === "function") {
    openAutomateSetupModal(Number(listId));
    return;
  }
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

let cardFieldDebounceTimers = new Map();

function commitCardFieldValue(listId, key, val) {
  if (key === "description") {
    updateDescription(listId, val);
  } else {
    updateField(listId, key, val);
  }
}

function scheduleCardFieldSave(listId, key, val) {
  const k = `${listId}:${key}`;
  if (cardFieldDebounceTimers.has(k)) clearTimeout(cardFieldDebounceTimers.get(k));
  cardFieldDebounceTimers.set(k, setTimeout(() => {
    cardFieldDebounceTimers.delete(k);
    commitCardFieldValue(listId, key, val);
  }, 600));
}

function flushCardFieldSave(listId, key, val) {
  const k = `${listId}:${key}`;
  if (cardFieldDebounceTimers.has(k)) {
    clearTimeout(cardFieldDebounceTimers.get(k));
    cardFieldDebounceTimers.delete(k);
  }
  const r = getRule(listId);
  const nextVal = key === "description" ? sanitizeRuleDesc(val) : String(val ?? "");
  const prevVal = key === "description" ? sanitizeRuleDesc(r.description || "") : String(r[key] || "");
  if (nextVal !== prevVal) {
    commitCardFieldValue(listId, key, val);
  }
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
  if (listId === NEXUS_TALK_LIST_ID) return "Nexus Talk";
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

let pendingConfirmAction = null;

function openConfirmDelete(listId) {
  pendingConfirmAction = async () => {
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
  };
  const meta = (state.lists || []).find(x => x.id === listId);
  const rule = (state.rules && state.rules[listId]) || {};
  const colName = (rule.custom_title || "").trim() || (meta ? meta.name : `#${listId}`);
  document.getElementById("confirmTitle").textContent = t("confirmDeleteTitle");
  document.getElementById("confirmBody").textContent = t("confirmDeleteBody", { name: colName });
  document.getElementById("btnConfirmOk").textContent = t("confirmDeleteBtn");
  document.getElementById("confirmModal").classList.add("open");
}

function openConfirmClearLogs() {
  pendingConfirmAction = async () => {
    activeLogRunId = "";
    updateLogRunFilterChip();
    await apiFetch("api/logs", { method: "DELETE" });
    await loadLogs();
  };
  document.getElementById("confirmTitle").textContent = t("confirmClearLogsTitle");
  document.getElementById("confirmBody").textContent = t("confirmClearLogsBody");
  document.getElementById("btnConfirmOk").textContent = t("logClear");
  document.getElementById("confirmModal").classList.add("open");
}

function closeConfirmModal() {
  pendingConfirmAction = null;
  document.getElementById("confirmModal").classList.remove("open");
}

async function executeConfirmedDelete() {
  const fn = pendingConfirmAction;
  if (!fn) return;
  const okBtn = document.getElementById("btnConfirmOk");
  okBtn.disabled = true;
  try {
    await fn();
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
  if (isFreeTierAccount()) {
    openFreeTierSettingsModal();
    return;
  }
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

