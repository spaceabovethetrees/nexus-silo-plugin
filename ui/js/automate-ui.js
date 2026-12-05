function switchAutomateSubTab(subTab) {
  const normalized = subTab === "servers" ? "config" : subTab;
  const allowed = ["overview", "jobs", "lists", "config", "history"];
  activeAutomateSubTab = allowed.includes(normalized) ? normalized : "overview";

  const tabPairs = [
    ["overview", "automateSubTabOverview", "automateOverviewPane"],
    ["jobs", "automateSubTabJobs", "automateJobsPane"],
    ["lists", "automateSubTabLists", "automateListsPane"],
    ["config", "automateSubTabConfig", "automateConfigPane"],
    ["history", "automateSubTabHistory", "automateHistoryPane"]
  ];
  for (const [key, btnId, paneId] of tabPairs) {
    const act = activeAutomateSubTab === key;
    document.getElementById(btnId)?.classList.toggle("active", act);
    document.getElementById(btnId)?.setAttribute("aria-selected", String(act));
    document.getElementById(paneId)?.classList.toggle("hidden", !act);
  }

  if (activeAutomateSubTab === "overview") {
    populateOverviewUI();
  } else if (activeAutomateSubTab === "jobs") {
    renderAutomateJobsTab();
  } else if (activeAutomateSubTab === "lists") {
    renderAutomateListsTab();
  } else if (activeAutomateSubTab === "config") {
    populateArrConfigUI();
  } else if (activeAutomateSubTab === "history") {
    renderAutomateHistoryTab(false);
  }
  document.getElementById("masterPanelAutomate")?.classList.toggle("automate-history-mode", activeAutomateSubTab === "history");
  autoResolveArrConfigProbes();
}

function renderAutomatePanel() {
  renderFailSafeBanners();
  switchAutomateSubTab(activeAutomateSubTab);
}

function renderFailSafeBanners() {
  const fs = (state && state.fail_safe) || {};
  const active = Boolean(fs.active);
  const missing = Array.isArray(fs.missing_providers) ? fs.missing_providers : [];
  const unhealthy = Array.isArray(fs.unhealthy_providers) ? fs.unhealthy_providers : [];
  const combined = [...missing, ...unhealthy];
  const bodyMsg = fs.reason || (combined.length > 0
    ? `${combined.join(", ")} must be enabled and healthy under Settings -> Providers.`
    : t("failSafeDefaultBody"));

  for (const [bannerId, titleId, textId, btnId] of [
    ["automateFailSafeBanner", "automateFailSafeTitle", "automateFailSafeBody", "btnAutomateOpenProviders"],
    ["ntFailSafeBanner", "ntFailSafeTitle", "ntFailSafeBody", "btnNtOpenProviders"]
  ]) {
    const el = document.getElementById(bannerId);
    if (!el) continue;
    el.classList.toggle("hidden", !active);
    setTextById(titleId, t("failSafeBannerTitle"));
    setTextById(textId, bodyMsg);
    setTextById(btnId, t("failSafeOpenProvidersBtn"));
  }
}

function openProvidersFromFailSafe() {
  switchMasterTab("providers");
  switchProviderSubTab("status");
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
      const updateMsg = (probe.update_available && probe.latest_version)
        ? ` · ${t("arrUpdateAvailable", { version: probe.latest_version })}`
        : "";
      detail.textContent = `${tagState}${updateMsg}`;
      detail.classList.add("ok");
    } else {
      detail.textContent = "";
    }
  }
}

let overviewLimitSaveTimer = null;
let overviewMinDiskSaveTimer = null;

function getOverviewDraftGlobalLimit() {
  const el = document.getElementById("overviewGlobalLimitRange");
  if (el && el.value !== "") {
    return Math.max(1, Math.min(100, Math.round(Number(el.value) || 10)));
  }
  return Math.max(1, Math.min(100, Math.round(Number(state?.radarr?.global_daily_movie_limit || 10) || 10)));
}

function getOverviewDraftMinDiskGB() {
  const el = document.getElementById("overviewMinDiskInput");
  if (el && el.value !== "") {
    return Math.max(0, Math.round(Number(el.value) || 0));
  }
  const saved = state?.automate_config?.min_free_disk_gb;
  return typeof saved === "number" ? Math.max(0, Math.round(saved)) : 100;
}

function syncOverviewCapacityUI(limitVal, minDiskVal) {
  const lim = Math.max(1, Math.min(100, Math.round(Number(limitVal || 10) || 10)));
  const rangeEl = document.getElementById("overviewGlobalLimitRange");
  if (rangeEl) rangeEl.value = String(lim);
  const valEl = document.getElementById("overviewGlobalLimitVal");
  if (valEl) valEl.textContent = t("overviewDailyLimitUnit", { count: lim });

  const presetMap = {
    btnCapPresetLight: 5,
    btnCapPresetBalanced: 15,
    btnCapPresetRelaxed: 30,
    btnCapPresetFull: 60
  };
  for (const [id, v] of Object.entries(presetMap)) {
    document.getElementById(id)?.classList.toggle("active", lim === v);
  }

  if (minDiskVal !== undefined) {
    const minEl = document.getElementById("overviewMinDiskInput");
    if (minEl) minEl.value = String(Math.max(0, Math.round(Number(minDiskVal) || 0)));
  }
}

function applyCapacityPreset(val) {
  const lim = Math.max(1, Math.min(100, Math.round(Number(val) || 15)));
  syncOverviewCapacityUI(lim);
  renderAutomateOverviewForecast();
  saveOverviewGlobalConfig();
}

function onOverviewGlobalLimitInput(val) {
  const lim = Math.max(1, Math.min(100, Math.round(Number(val) || 10)));
  syncOverviewCapacityUI(lim);
  renderAutomateOverviewForecast();
}

function commitOverviewGlobalLimit(val) {
  const lim = Math.max(1, Math.min(100, Math.round(Number(val) || 10)));
  syncOverviewCapacityUI(lim);
  renderAutomateOverviewForecast();
  saveOverviewGlobalConfig();
}

function onOverviewMinDiskInput() {
  renderAutomateOverviewForecast();
  if (overviewMinDiskSaveTimer) clearTimeout(overviewMinDiskSaveTimer);
  overviewMinDiskSaveTimer = setTimeout(() => {
    overviewMinDiskSaveTimer = null;
    saveOverviewGlobalConfig();
  }, 600);
}

async function saveOverviewGlobalConfig() {
  if (overviewLimitSaveTimer) {
    clearTimeout(overviewLimitSaveTimer);
    overviewLimitSaveTimer = null;
  }
  if (overviewMinDiskSaveTimer) {
    clearTimeout(overviewMinDiskSaveTimer);
    overviewMinDiskSaveTimer = null;
  }
  const lim = getOverviewDraftGlobalLimit();
  const minGB = getOverviewDraftMinDiskGB();
  try {
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        radarr: { global_daily_movie_limit: lim },
        automate_config: { min_free_disk_gb: minGB, global_daily_movie_limit: lim }
      })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.radarr) state.radarr = data.radarr;
    if (data?.automate_config) state.automate_config = data.automate_config;
    if (data?.automate_job_forecast) state.automate_job_forecast = data.automate_job_forecast;
    state.automate_global_movie_quota_limit = Number(data?.radarr?.global_daily_movie_limit || lim);
    syncOverviewCapacityUI(state.automate_global_movie_quota_limit, state?.automate_config?.min_free_disk_gb);
    renderAutomateOverviewForecast();
    renderAutomateGlobalQuotaBadge();
    if (activeAutomateSubTab === "jobs") {
      renderAutomateJobsTab();
    }
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function renderAutomateOverviewForecast() {
  const box = document.getElementById("automateOverviewForecastBox");
  if (!box) return;

  const lim = getOverviewDraftGlobalLimit();
  const minDiskGB = getOverviewDraftMinDiskGB();
  const qChk = document.getElementById("quietHoursEnabledChk");
  const pauseEnabled = qChk ? Boolean(qChk.checked) : Boolean(state?.automate_config?.pause_enabled);
  const resolvedQH = resolveQuietHoursParams(state?.automate_config);
  const durSel = document.getElementById("quietHoursDurationSelect");
  const pauseHours = pauseEnabled ? Math.max(0, Number(durSel && durSel.value ? durSel.value : resolvedQH.durationHours)) : 0;
  const activeHours = Math.max(1, 24 - pauseHours);

  const rules = Object.values(state?.rules || {});
  const activeLists = rules.filter(r => r && r.automate_enabled && r.automate_configured);
  const enabledLists = rules.filter(r => r && r.automate_enabled);
  const runtimeMap = state?.automate_list_runtime || {};

  let totalListDemand = 0;
  let estDailySeconds = 0;
  const stats = state?.automate_stats || {};
  const fallbackPerTitleSec = Math.max(45, Number(stats?.global_avg_seconds_per_title || 120));

  for (const r of activeLists) {
    const qty = Math.max(1, Math.min(10, Number(r.automate_daily_limit || 3) || 3));
    totalListDemand += qty;
    const rt = runtimeMap[r.list_id] || runtimeMap[String(r.list_id)] || {};
    const perTitle = Number(rt.estimated_seconds_per_title || 0) > 0 ? Number(rt.estimated_seconds_per_title) : fallbackPerTitleSec;
    estDailySeconds += Math.max(120, Math.round(qty * perTitle));
  }

  const quotaRatioPct = lim > 0 ? Math.min(100, Math.round((totalListDemand / lim) * 100)) : 100;
  const quotaOver = totalListDemand > lim;
  const quotaTone = totalListDemand === 0 ? "" : (quotaOver ? "warn" : "ok");

  const activeWindowSec = activeHours * 3600;
  const runtimePct = activeWindowSec > 0 ? Math.min(100, Math.round((estDailySeconds / activeWindowSec) * 100)) : 100;
  const runtimeTone = runtimePct > 85 ? "err" : (runtimePct > 60 ? "warn" : "ok");
  const estDurLabel = estDailySeconds > 0 ? formatCompactDurationSec(estDailySeconds) : "0m";

  const w7 = stats?.windows?.["7d"] || {};
  const w7Ordered = Number(w7.ordered_count || 0);
  const w7Delivered = Number(w7.delivered_count || 0);
  const w7Watched = Number(w7.watched_count || 0);
  const relRate = w7Ordered > 0 ? `${Math.round((w7Delivered / w7Ordered) * 100)}%` : "—";
  const watchRate = w7Delivered > 0 ? `${Math.round((w7Watched / w7Delivered) * 100)}%` : "—";

  const radProbe = getEffectiveArrProbe("radarr");
  const sonProbe = getEffectiveArrProbe("sonarr");
  const roots = Array.isArray(radProbe?.root_folders) ? radProbe.root_folders : [];
  let minFreeAvailGB = null;
  for (const rf of roots) {
    const gb = Number(rf?.free_space_gb ?? (rf?.free_space_bytes ? rf.free_space_bytes / (1024 * 1024 * 1024) : NaN));
    if (!Number.isNaN(gb) && gb >= 0) {
      minFreeAvailGB = minFreeAvailGB === null ? gb : Math.min(minFreeAvailGB, gb);
    }
  }
  const diskHeadroomOK = minFreeAvailGB === null || minFreeAvailGB >= minDiskGB;
  const diskValTxt = minFreeAvailGB !== null ? `${minFreeAvailGB.toFixed(1)} GB` : "—";
  const diskSubTxt = minDiskGB > 0
    ? t("overviewForecastDiskGuardSub", { guard: minDiskGB })
    : t("overviewForecastDiskGuardOff");

  const siloStatus = state?.silo?.last_status || {};
  const siloOk = Boolean(state?.silo?.has_api_key && state?.silo?.url && !siloStatus.last_error);
  const radOk = Boolean(radProbe && radProbe.connected);
  const sonOk = Boolean(sonProbe && sonProbe.connected);

  const radLabel = radOk
    ? (radProbe.update_available && radProbe.latest_version
      ? `Radarr (${radProbe.version || "v3"} · ↑${radProbe.latest_version})`
      : `Radarr (${radProbe.version || "v3"})`)
    : t("overviewHealthRadarrOffline");
  const sonLabel = state?.sonarr?.has_api_key
    ? (sonOk ? t("overviewHealthSonarrPaused") : t("overviewHealthSonarrPaused"))
    : t("overviewHealthSonarrNotSet");
  const siloLabel = siloOk ? t("overviewHealthSiloOk") : t("overviewHealthSiloWarn");

  let advice = t("overviewAdviceBalanced");
  if (!radOk) {
    advice = t("overviewAdviceNoRadarr");
  } else if (minFreeAvailGB !== null && minFreeAvailGB < minDiskGB) {
    advice = t("overviewAdviceDiskBlocked", { free: minFreeAvailGB.toFixed(1), guard: minDiskGB });
  } else if (enabledLists.length === 0) {
    advice = t("overviewAdviceNoLists");
  } else if (activeLists.length < enabledLists.length) {
    advice = t("overviewAdvicePendingSetup", { count: enabledLists.length - activeLists.length });
  } else if (quotaOver) {
    advice = t("overviewAdviceFairShare", { demand: totalListDemand, cap: lim });
  } else if (runtimePct > 85) {
    advice = t("overviewAdviceTightWindow", { hours: activeHours });
  }

  box.innerHTML = `
    <div class="automate-forecast-head">
      <h4 class="automate-forecast-title">${escapeHtml(t("overviewForecastTitle"))}</h4>
      <div class="automate-forecast-badges">
        <span class="automate-forecast-health-pill ${siloOk ? "ok" : "warn"}">${escapeHtml(siloLabel)}</span>
        <span class="automate-forecast-health-pill ${radOk ? (radProbe?.update_available ? "warn" : "ok") : "err"}">${escapeHtml(radLabel)}</span>
        <span class="automate-forecast-health-pill">${escapeHtml(sonLabel)}</span>
      </div>
    </div>
    <div class="automate-forecast-grid">
      <div class="automate-forecast-metric">
        <span class="automate-forecast-metric-label">${escapeHtml(t("overviewForecastQuotaLbl"))}</span>
        <span class="automate-forecast-metric-val">${escapeHtml(`${totalListDemand} / ${lim}`)}</span>
        <div class="automate-forecast-bar-track"><div class="automate-forecast-bar-fill ${quotaTone}" style="width:${quotaRatioPct}%"></div></div>
        <span class="automate-forecast-metric-sub">${escapeHtml(t("overviewForecastListsActive", { active: activeLists.length, enabled: enabledLists.length }))}</span>
      </div>
      <div class="automate-forecast-metric">
        <span class="automate-forecast-metric-label">${escapeHtml(t("overviewForecastRuntimeLbl"))}</span>
        <span class="automate-forecast-metric-val">${escapeHtml(t("overviewForecastRuntimeVal", { est: estDurLabel, hours: activeHours }))}</span>
        <div class="automate-forecast-bar-track"><div class="automate-forecast-bar-fill ${runtimeTone}" style="width:${runtimePct}%"></div></div>
        <span class="automate-forecast-metric-sub">${escapeHtml(pauseEnabled ? t("overviewForecastWindowQuiet", { hours: pauseHours }) : t("overviewForecastWindowFull"))}</span>
      </div>
      <div class="automate-forecast-metric">
        <span class="automate-forecast-metric-label">${escapeHtml(t("overviewForecastReliabilityLbl"))}</span>
        <span class="automate-forecast-metric-val">${escapeHtml(`${relRate} / ${watchRate}`)}</span>
        <span class="automate-forecast-metric-sub">${escapeHtml(t("overviewForecastReliabilitySub", { ordered: w7Ordered, delivered: w7Delivered }))}</span>
      </div>
      <div class="automate-forecast-metric">
        <span class="automate-forecast-metric-label">${escapeHtml(t("overviewForecastDiskLbl"))}</span>
        <span class="automate-forecast-metric-val">${escapeHtml(diskValTxt)}</span>
        <span class="automate-forecast-metric-sub ${diskHeadroomOK ? "" : "err"}">${escapeHtml(diskSubTxt)}</span>
      </div>
    </div>
    <div class="automate-forecast-advice">${escapeHtml(advice)}</div>
  `;
}

function populateOverviewUI() {
  const autoCfg = state?.automate_config || {};
  const globalLim = Math.max(1, Math.min(100, Number(state?.radarr?.global_daily_movie_limit || state?.automate_global_movie_quota_limit || 10) || 10));
  const minDiskGB = typeof autoCfg.min_free_disk_gb === "number" ? autoCfg.min_free_disk_gb : 100;
  syncOverviewCapacityUI(globalLim, minDiskGB);

  const qChk = document.getElementById("quietHoursEnabledChk");
  if (qChk) qChk.checked = Boolean(autoCfg.pause_enabled);
  const resolvedQH = resolveQuietHoursParams(autoCfg);
  populateQuietHoursDropdowns(resolvedQH.startHour, resolvedQH.durationHours);
  populateKeepExpireSelects(autoCfg.min_keep_days || 0, autoCfg.unwatched_expire_days || 0);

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
  renderAutomateOverviewForecast();
}

function formatLocalHourLabel(hourInt) {
  const h = ((Math.trunc(Number(hourInt)) % 24) + 24) % 24;
  const dt = typeof getEffectiveDateTimeSettings === "function"
    ? getEffectiveDateTimeSettings()
    : { time_format: state?.date_time_settings?.time_format || "24h" };
  if (dt.time_format === "12h") {
    const suffix = h < 12 ? "AM" : "PM";
    const h12 = h % 12 === 0 ? 12 : h % 12;
    return `${h12}:00 ${suffix}`;
  }
  return `${String(h).padStart(2, "0")}:00`;
}

function resolveQuietHoursParams(cfg) {
  const c = cfg || {};
  let startHour = Number.isInteger(Number(c.start_hour)) ? Number(c.start_hour) : NaN;
  let durationHours = Number.isInteger(Number(c.duration_hours)) ? Number(c.duration_hours) : NaN;
  if (isNaN(startHour) && typeof c.pause_start_local === "string") {
    const m = /^(\d{1,2}):\d{2}$/.exec(c.pause_start_local.trim());
    if (m) startHour = Number(m[1]);
  }
  if ((isNaN(durationHours) || durationHours < 3 || durationHours > 9) && typeof c.pause_end_local === "string" && !isNaN(startHour)) {
    const m = /^(\d{1,2}):\d{2}$/.exec(c.pause_end_local.trim());
    if (m) {
      const endHour = Number(m[1]);
      durationHours = (endHour - startHour + 24) % 24;
    }
  }
  if (isNaN(startHour) || startHour < 0 || startHour > 23) startHour = 17;
  if (isNaN(durationHours) || durationHours < 3 || durationHours > 9) durationHours = 8;
  return { startHour, durationHours };
}

function populateQuietHoursDropdowns(startHourVal, durationHoursVal) {
  const startSel = document.getElementById("quietHoursStartHourSelect");
  const durSel = document.getElementById("quietHoursDurationSelect");
  const resolved = resolveQuietHoursParams(state?.automate_config);
  const targetStart = startHourVal !== undefined ? Number(startHourVal) : resolved.startHour;
  const targetDur = durationHoursVal !== undefined ? Number(durationHoursVal) : resolved.durationHours;

  if (startSel) {
    startSel.innerHTML = Array.from({ length: 24 }, (_, h) =>
      `<option value="${h}">${escapeHtml(formatLocalHourLabel(h))}</option>`
    ).join("");
    startSel.value = String(((Math.trunc(targetStart) % 24) + 24) % 24);
  }
  if (durSel) {
    const opts = [3, 4, 5, 6, 7, 8, 9];
    durSel.innerHTML = opts.map(d =>
      `<option value="${d}">${escapeHtml(t("automateQuietDurationOption", { hours: d }))}</option>`
    ).join("");
    durSel.value = String(opts.includes(targetDur) ? targetDur : 8);
  }
  updateQuietHoursResumeText();
}

function updateQuietHoursResumeText() {
  const resumeEl = document.getElementById("quietHoursResumeText");
  if (!resumeEl) return;
  const enabled = Boolean(document.getElementById("quietHoursEnabledChk")?.checked);
  const startSel = document.getElementById("quietHoursStartHourSelect");
  const durSel = document.getElementById("quietHoursDurationSelect");
  const resolved = resolveQuietHoursParams(state?.automate_config);
  const startHour = startSel && startSel.value !== "" ? Number(startSel.value) : resolved.startHour;
  const durationHours = durSel && durSel.value !== "" ? Number(durSel.value) : resolved.durationHours;
  const endHour = (startHour + durationHours) % 24;
  const endLbl = formatLocalHourLabel(endHour);
  resumeEl.textContent = enabled
    ? t("automateQuietResumesAt", { time: endLbl })
    : t("automateQuietOffSummary", { time: endLbl });
  renderAutomateOverviewForecast();
}

function populateKeepExpireSelects(minKeepVal, expireVal) {
  const autoCfg = state?.automate_config || {};
  const minSel = document.getElementById("keepMinDaysSelect");
  const expSel = document.getElementById("expireUnwatchedDaysSelect");
  const targetMin = minKeepVal !== undefined ? Number(minKeepVal) : Number(autoCfg.min_keep_days || 0);
  const targetExp = expireVal !== undefined ? Number(expireVal) : Number(autoCfg.unwatched_expire_days || 0);

  if (minSel) {
    const minOpts = [
      [0, t("automateKeepMinOff")],
      [1, t("automateKeepMinDaysOption", { days: 1 })],
      [2, t("automateKeepMinDaysOption", { days: 2 })],
      [3, t("automateKeepMinDaysOption", { days: 3 })],
      [4, t("automateKeepMinDaysOption", { days: 4 })],
      [5, t("automateKeepMinDaysOption", { days: 5 })],
      [6, t("automateKeepMinDaysOption", { days: 6 })],
      [7, t("automateKeepMinDaysOption", { days: 7 })]
    ];
    minSel.innerHTML = minOpts.map(([v, lbl]) => `<option value="${v}">${escapeHtml(lbl)}</option>`).join("");
    minSel.value = String([0, 1, 2, 3, 4, 5, 6, 7].includes(targetMin) ? targetMin : 0);
  }

  if (expSel) {
    const expOpts = [
      [0, t("automateExpireOff")],
      [7, t("automateExpireDaysOption", { days: 7 })],
      [14, t("automateExpireDaysOption", { days: 14 })],
      [21, t("automateExpireDaysOption", { days: 21 })],
      [30, t("automateExpireDaysOption", { days: 30 })]
    ];
    expSel.innerHTML = expOpts.map(([v, lbl]) => `<option value="${v}">${escapeHtml(lbl)}</option>`).join("");
    expSel.value = String([0, 7, 14, 21, 30].includes(targetExp) ? targetExp : 0);
  }
}

function formatCompactDurationSec(sec) {
  const s = Math.max(0, Math.round(Number(sec || 0)));
  if (s <= 0) return "";
  if (s < 60) return `${s}s`;
  const totalMins = Math.round(s / 60);
  if (totalMins < 60) return `${totalMins}m`;
  const hrs = Math.floor(totalMins / 60);
  const mins = totalMins % 60;
  return mins > 0 ? `${hrs}h ${mins}m` : `${hrs}h`;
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

function onWatchedModeChange(mode, persistNow = false) {
  const profWrap = document.getElementById("watchedProfileField");
  if (profWrap) {
    profWrap.classList.toggle("hidden", mode !== "single_profile");
  }
  populateSiloProfilesDropdown();
  if (persistNow) {
    saveAutomateWatchedConfig();
  }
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

const arrSaveTimers = { radarr: null, sonarr: null };
const lastSentArrApiKey = { radarr: "", sonarr: "" };

function onQuietHoursControlChange() {
  updateQuietHoursResumeText();
  renderAutomateOverviewForecast();
  saveAutomateQuietHoursConfig();
}

async function saveAutomateQuietHoursConfig() {
  const pauseEnabled = Boolean(document.getElementById("quietHoursEnabledChk")?.checked);
  const resolved = resolveQuietHoursParams(state?.automate_config);
  const startHour = Number(document.getElementById("quietHoursStartHourSelect")?.value ?? resolved.startHour);
  const durationHours = Number(document.getElementById("quietHoursDurationSelect")?.value ?? resolved.durationHours);
  try {
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        automate_config: {
          pause_enabled: pauseEnabled,
          start_hour: startHour,
          duration_hours: durationHours
        }
      })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.automate_config) state.automate_config = data.automate_config;
    if (data?.automate_job_forecast) state.automate_job_forecast = data.automate_job_forecast;
    updateQuietHoursResumeText();
    renderAutomateOverviewForecast();
    renderAutomateToolbarStatusBadges();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function onKeepExpireControlChange() {
  renderAutomateOverviewForecast();
  saveAutomateKeepExpireConfig();
}

async function saveAutomateKeepExpireConfig() {
  const minKeepDays = Number(document.getElementById("keepMinDaysSelect")?.value || 0);
  const expireDays = Number(document.getElementById("expireUnwatchedDaysSelect")?.value || 0);
  try {
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        automate_config: {
          min_keep_days: minKeepDays,
          unwatched_expire_days: expireDays
        }
      })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.automate_config) state.automate_config = data.automate_config;
    if (data?.automate_job_forecast) state.automate_job_forecast = data.automate_job_forecast;
    renderAutomateOverviewForecast();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function onWatchedControlChange() {
  renderAutomateOverviewForecast();
  saveAutomateWatchedConfig();
}

async function saveAutomateWatchedConfig() {
  const mode = (document.getElementById("watchedModeSelect")?.value || "admin_only").trim();
  const selProf = (document.getElementById("watchedProfileSelect")?.value || "").trim();
  const graceMinutes = Number(document.getElementById("watchedGraceSelect")?.value ?? 1440);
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
    renderAutomateOverviewForecast();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function syncArrEnabledSwitch(kind, enabled) {
  const cap = kind === "sonarr" ? "Sonarr" : "Radarr";
  const sw = document.getElementById(`sw${cap}Enabled`);
  if (!sw) return;
  const on = Boolean(enabled);
  sw.classList.toggle("on", on);
  sw.setAttribute("aria-checked", String(on));
}

async function toggleArrEnabled(kind) {
  const cap = kind === "sonarr" ? "Sonarr" : "Radarr";
  const sw = document.getElementById(`sw${cap}Enabled`);
  if (!sw) return;
  const prev = sw.classList.contains("on");
  syncArrEnabledSwitch(kind, !prev);
  await saveArrConfig(kind, { shouldProbe: true, preserveInputs: true });
}

function populateArrConfigUI() {
  for (const kind of ["radarr", "sonarr"]) {
    const srv = (state && state[kind]) || {};
    arrClearKeyFlags[kind] = false;
    syncArrEnabledSwitch(kind, Boolean(srv.enabled));
    const urlIn = document.getElementById(`${kind}UrlInput`);
    const sslChk = document.getElementById(`${kind}InsecureSslChk`);
    const keyIn = document.getElementById(`${kind}ApiKeyInput`);
    const clrBtn = document.getElementById(`btn${kind === "sonarr" ? "Sonarr" : "Radarr"}ClearKey`);

    if (urlIn) urlIn.value = srv.url || "";
    if (sslChk) sslChk.checked = Boolean(srv.allow_insecure_ssl);
    if (keyIn) {
      keyIn.value = "";
      keyIn.placeholder = srv.has_api_key ? t("arrApiKeySavedPlaceholder") : t("arrApiKeyPlaceholder");
    }
    if (clrBtn) clrBtn.classList.toggle("hidden", !srv.has_api_key);

    const probe = getEffectiveArrProbe(kind);
    populateArrSelectOptions(kind, srv.default_quality_profile_id || 0, srv.default_root_folder || "");
    updateArrStatusDisplay(kind, probe, probe && !probe.connected ? (probe.error || "") : "");
    if (kind === "radarr") {
      populateRadarrProfileBuilder(probe, srv);
    }
  }

  populateOverviewUI();
  populateThreeTierPrioritySwitch();
  renderFailSafeBanners();
}

let sabnzbdSaveTimer = null;
let sabnzbdClearKeyFlag = false;
let sabnzbdLiveProbe = null;
let lastSentSabnzbdApiKey = "";

function populateThreeTierPrioritySwitch() {
  const on = state?.sabnzbd?.three_tier_priority !== false;
  const sw = document.getElementById("swThreeTierPriority");
  if (sw) {
    sw.classList.toggle("on", on);
    sw.setAttribute("aria-checked", String(on));
  }
}

async function toggleThreeTierPriority() {
  const sw = document.getElementById("swThreeTierPriority");
  if (!sw) return;
  const prev = sw.classList.contains("on");
  const next = !prev;
  sw.classList.toggle("on", next);
  sw.setAttribute("aria-checked", String(next));
  try {
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ sabnzbd: { three_tier_priority: next } })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.sabnzbd) state.sabnzbd = data.sabnzbd;
    populateThreeTierPrioritySwitch();
    showSavedPill("masterSavedPill");
  } catch (e) {
    sw.classList.toggle("on", prev);
    sw.setAttribute("aria-checked", String(prev));
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function populateSabnzbdConfigUI() {
  const sab = (state && state.sabnzbd) || {};
  sabnzbdClearKeyFlag = false;
  const sw = document.getElementById("swSabnzbdEnabled");
  if (sw) {
    const on = Boolean(sab.enabled);
    sw.classList.toggle("on", on);
    sw.setAttribute("aria-checked", String(on));
  }
  const urlEl = document.getElementById("sabnzbdUrlInput");
  const sslChk = document.getElementById("sabnzbdInsecureSslChk");
  const keyIn = document.getElementById("sabnzbdApiKeyInput");
  const clrBtn = document.getElementById("btnSabnzbdClearKey");
  if (urlEl) urlEl.value = sab.url || "";
  if (sslChk) sslChk.checked = Boolean(sab.allow_insecure_ssl);
  if (keyIn) {
    keyIn.value = "";
    keyIn.placeholder = sab.has_api_key ? t("arrApiKeySavedPlaceholder") : t("arrApiKeyPlaceholder");
  }
  if (clrBtn) clrBtn.classList.toggle("hidden", !sab.has_api_key);
  const probe = sabnzbdLiveProbe || state?.sabnzbd_status || sab.probe || null;
  updateSabnzbdStatusDisplay(probe, probe && !probe.connected ? (probe.error || "") : "");
}

function updateSabnzbdStatusDisplay(probe, errorText = "") {
  const badge = document.getElementById("sabnzbdConnBadge");
  const detail = document.getElementById("sabnzbdTestDetail");
  const sab = (state && state.sabnzbd) || {};
  if (badge) {
    badge.classList.remove("conn-ok", "conn-err");
    if (errorText) {
      badge.textContent = t("arrConnFailed");
      badge.classList.add("conn-err");
    } else if (probe && probe.connected) {
      badge.textContent = `SABnzbd ${probe.version || ""} (${Number(probe.queue_count || 0)} queued)`.trim();
      badge.classList.add("conn-ok");
    } else if (sab.has_api_key && sab.url) {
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
      detail.textContent = `v${probe.version || "?"} · ${Number(probe.queue_count || 0)} queued`;
      detail.classList.add("ok");
    } else {
      detail.textContent = "";
    }
  }
}

async function toggleSabnzbdEnabled() {
  const sw = document.getElementById("swSabnzbdEnabled");
  if (!sw) return;
  const prev = sw.classList.contains("on");
  const next = !prev;
  sw.classList.toggle("on", next);
  sw.setAttribute("aria-checked", String(next));
  await saveSabnzbdConfig();
}

function clearSabnzbdApiKey() {
  sabnzbdClearKeyFlag = true;
  lastSentSabnzbdApiKey = "";
  const keyIn = document.getElementById("sabnzbdApiKeyInput");
  if (keyIn) {
    keyIn.value = "";
    keyIn.placeholder = t("arrApiKeyPlaceholder");
  }
  document.getElementById("btnSabnzbdClearKey")?.classList.add("hidden");
  saveSabnzbdConfig();
}

function onSabnzbdControlChange() {
  if (sabnzbdSaveTimer) {
    clearTimeout(sabnzbdSaveTimer);
    sabnzbdSaveTimer = null;
  }
  saveSabnzbdConfig();
}

function onSabnzbdTextInput() {
  if (sabnzbdSaveTimer) clearTimeout(sabnzbdSaveTimer);
  sabnzbdSaveTimer = setTimeout(() => {
    sabnzbdSaveTimer = null;
    const urlVal = (document.getElementById("sabnzbdUrlInput")?.value || "").trim();
    if (!isValidArrURLDraft(urlVal)) return;
    saveSabnzbdConfig();
  }, 700);
}

function onSabnzbdApiKeyInput() {
  const keyVal = (document.getElementById("sabnzbdApiKeyInput")?.value || "").trim();
  if (!keyVal) return;
  if (sabnzbdSaveTimer) clearTimeout(sabnzbdSaveTimer);
  sabnzbdSaveTimer = setTimeout(() => {
    sabnzbdSaveTimer = null;
    if (keyVal === lastSentSabnzbdApiKey) return;
    saveSabnzbdConfig();
  }, 700);
}

function flushSabnzbdConfigSave() {
  if (sabnzbdSaveTimer) {
    clearTimeout(sabnzbdSaveTimer);
    sabnzbdSaveTimer = null;
  }
  const sab = (state && state.sabnzbd) || {};
  const urlVal = (document.getElementById("sabnzbdUrlInput")?.value || "").trim();
  const keyVal = (document.getElementById("sabnzbdApiKeyInput")?.value || "").trim();
  const urlChanged = isValidArrURLDraft(urlVal) && urlVal !== String(sab.url || "").trim();
  const keyChanged = Boolean(keyVal) && keyVal !== lastSentSabnzbdApiKey;
  if (urlChanged || keyChanged) {
    saveSabnzbdConfig();
  }
}

async function saveSabnzbdConfig() {
  try {
    const urlEl = document.getElementById("sabnzbdUrlInput");
    const sslEl = document.getElementById("sabnzbdInsecureSslChk");
    const keyEl = document.getElementById("sabnzbdApiKeyInput");
    const swEl = document.getElementById("swSabnzbdEnabled");
    const urlStr = (urlEl?.value || "").trim();
    if (!isValidArrURLDraft(urlStr)) return;
    const patch = {
      enabled: Boolean(swEl?.classList.contains("on")),
      url: urlStr,
      allow_insecure_ssl: Boolean(sslEl?.checked),
      clear_api_key: Boolean(sabnzbdClearKeyFlag)
    };
    const typedKey = (keyEl?.value || "").trim();
    if (typedKey) {
      patch.api_key = typedKey;
      patch.clear_api_key = false;
      lastSentSabnzbdApiKey = typedKey;
    }
    const res = await apiFetch("api/automate/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ sabnzbd: patch })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.sabnzbd) {
      state.sabnzbd = data.sabnzbd;
      sabnzbdLiveProbe = data.sabnzbd_status || data.sabnzbd.probe || null;
    }
    if (data?.fail_safe) state.fail_safe = data.fail_safe;
    sabnzbdClearKeyFlag = false;
    document.getElementById("btnSabnzbdClearKey")?.classList.toggle("hidden", !Boolean(state?.sabnzbd?.has_api_key));
    updateSabnzbdStatusDisplay(sabnzbdLiveProbe, sabnzbdLiveProbe && !sabnzbdLiveProbe.connected ? (sabnzbdLiveProbe.error || "") : "");
    renderFailSafeBanners();
    showSavedPill("masterSavedPill");
  } catch (e) {
    updateSabnzbdStatusDisplay(null, e.message || t("requestFailed"));
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function testSabnzbdConnection() {
  const btn = document.getElementById("btnSabnzbdTest");
  const detail = document.getElementById("sabnzbdTestDetail");
  const urlEl = document.getElementById("sabnzbdUrlInput");
  const sslEl = document.getElementById("sabnzbdInsecureSslChk");
  const keyEl = document.getElementById("sabnzbdApiKeyInput");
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
      clear_api_key: Boolean(sabnzbdClearKeyFlag)
    };
    const res = await apiFetch("api/automate/sabnzbd/test", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    });
    const rawText = await res.text();
    let data = null;
    try { data = JSON.parse(rawText); } catch (_) {}
    if (data?.normalized_url && urlEl) urlEl.value = data.normalized_url;
    if (!res.ok || !data || !data.ok) {
      const errMsg = data?.probe?.error || rawText || t("requestFailed");
      sabnzbdLiveProbe = data?.probe || null;
      updateSabnzbdStatusDisplay(null, errMsg);
      return;
    }
    sabnzbdLiveProbe = data.probe;
    state.sabnzbd_status = data.probe;
    updateSabnzbdStatusDisplay(data.probe, "");
  } catch (e) {
    updateSabnzbdStatusDisplay(null, e.message || t("requestFailed"));
  } finally {
    if (btn) btn.disabled = false;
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
      if (activeAutomateSubTab === "servers" || activeAutomateSubTab === "config") {
        populateArrConfigUI();
      } else if (activeAutomateSubTab === "lists") {
        patchAutomateListsSelectOptions();
      }
    }
  } finally {
    automateAutoProbeInFlight = false;
  }
}

function clearArrApiKey(kind) {
  arrClearKeyFlags[kind] = true;
  lastSentArrApiKey[kind] = "";
  const keyIn = document.getElementById(`${kind}ApiKeyInput`);
  if (keyIn) {
    keyIn.value = "";
    keyIn.placeholder = t("arrApiKeyPlaceholder");
  }
  const clrBtn = document.getElementById(`btn${kind === "sonarr" ? "Sonarr" : "Radarr"}ClearKey`);
  if (clrBtn) clrBtn.classList.add("hidden");
  saveArrConfig(kind, { shouldProbe: true, preserveInputs: true });
}

function isValidArrURLDraft(rawUrl) {
  const s = String(rawUrl || "").trim();
  if (!s) return true;
  if (!/^https?:\/\/[^/\s]+/i.test(s)) return false;
  try {
    const u = new URL(s);
    return Boolean(u.hostname);
  } catch (_) {
    return false;
  }
}

function onArrControlChange(kind, shouldProbe = false) {
  if (arrSaveTimers[kind]) {
    clearTimeout(arrSaveTimers[kind]);
    arrSaveTimers[kind] = null;
  }
  saveArrConfig(kind, { shouldProbe: Boolean(shouldProbe), preserveInputs: true });
}

function onArrTextInput(kind) {
  if (arrSaveTimers[kind]) clearTimeout(arrSaveTimers[kind]);
  arrSaveTimers[kind] = setTimeout(() => {
    arrSaveTimers[kind] = null;
    const urlVal = (document.getElementById(`${kind}UrlInput`)?.value || "").trim();
    if (!isValidArrURLDraft(urlVal)) return;
    saveArrConfig(kind, { shouldProbe: true, preserveInputs: true });
  }, 700);
}

function onArrApiKeyInput(kind) {
  const keyVal = (document.getElementById(`${kind}ApiKeyInput`)?.value || "").trim();
  if (!keyVal) return;
  if (arrSaveTimers[kind]) clearTimeout(arrSaveTimers[kind]);
  arrSaveTimers[kind] = setTimeout(() => {
    arrSaveTimers[kind] = null;
    if (keyVal === lastSentArrApiKey[kind]) return;
    saveArrConfig(kind, { shouldProbe: true, preserveInputs: true });
  }, 700);
}

function flushArrConfigSave(kind) {
  if (arrSaveTimers[kind]) {
    clearTimeout(arrSaveTimers[kind]);
    arrSaveTimers[kind] = null;
  }
  const srv = (state && state[kind]) || {};
  const urlVal = (document.getElementById(`${kind}UrlInput`)?.value || "").trim();
  const keyVal = (document.getElementById(`${kind}ApiKeyInput`)?.value || "").trim();
  const urlChanged = isValidArrURLDraft(urlVal) && urlVal !== String(srv.url || "").trim();
  const keyChanged = Boolean(keyVal) && keyVal !== lastSentArrApiKey[kind];
  if (urlChanged || keyChanged) {
    saveArrConfig(kind, { shouldProbe: urlChanged || keyChanged, preserveInputs: true });
  }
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

async function saveArrConfig(kind, opts = {}) {
  const cap = kind === "sonarr" ? "Sonarr" : "Radarr";
  try {
    const urlEl = document.getElementById(`${kind}UrlInput`);
    const sslEl = document.getElementById(`${kind}InsecureSslChk`);
    const keyEl = document.getElementById(`${kind}ApiKeyInput`);
    const swEl = document.getElementById(`sw${cap}Enabled`);
    const profSel = document.getElementById(`${kind}DefaultProfileSelect`);
    const rootSel = document.getElementById(`${kind}DefaultRootSelect`);

    const urlStr = (urlEl?.value || "").trim();
    if (!isValidArrURLDraft(urlStr)) {
      return;
    }

    const patch = {
      enabled: Boolean(swEl?.classList.contains("on")),
      url: urlStr,
      allow_insecure_ssl: Boolean(sslEl?.checked),
      default_quality_profile_id: Number(profSel?.value || 0),
      default_root_folder: (rootSel?.value || "").trim(),
      clear_api_key: Boolean(arrClearKeyFlags[kind])
    };
    const typedKey = (keyEl?.value || "").trim();
    if (typedKey) {
      patch.api_key = typedKey;
      patch.clear_api_key = false;
      lastSentArrApiKey[kind] = typedKey;
    }

    const body = {};
    body[kind] = patch;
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
    if (data?.automate_job_forecast) {
      state.automate_job_forecast = data.automate_job_forecast;
    }
    if (kind === "radarr" && data?.radarr?.global_daily_movie_limit) {
      state.automate_global_movie_quota_limit = data.radarr.global_daily_movie_limit;
    }
    if (kind === "sonarr" && data?.sonarr?.global_daily_show_limit) {
      state.automate_global_show_quota_limit = data.sonarr.global_daily_show_limit;
    }
    arrClearKeyFlags[kind] = false;
    const clrBtn = document.getElementById(`btn${cap}ClearKey`);
    if (clrBtn) clrBtn.classList.toggle("hidden", !Boolean(state[kind]?.has_api_key));
    if (!opts.preserveInputs) {
      populateArrConfigUI();
    } else {
      const probe = getEffectiveArrProbe(kind);
      populateArrSelectOptions(kind, Number(profSel?.value || state[kind]?.default_quality_profile_id || 0), rootSel?.value || state[kind]?.default_root_folder || "");
      updateArrStatusDisplay(kind, probe, probe && !probe.connected ? (probe.error || "") : "");
    }
    showSavedPill("masterSavedPill");
    if (opts.shouldProbe && state[kind]?.has_api_key && state[kind]?.url) {
      autoResolveArrConfigProbes();
    }
  } catch (e) {
    updateArrStatusDisplay(kind, null, e.message || t("requestFailed"));
    setActionStatus(e.message || t("requestFailed"), "err", false);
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
  // Removed from Automate -> Jobs in v1.7.0-beta.2; shown on Frontpage STATUS, History, and Statistics.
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
      renderAutomateJobsTab();
      renderAutomateListsTab();
      setActionStatus(errMsg, "err", false);
      return;
    }
    await loadState(false);
    renderAutomateJobsTab();
    renderAutomateListsTab();
    if (activeAutomateSubTab === "overview") renderAutomateOverviewForecast();
    const sum = data && (data.summary || data.last_automate_run);
    const ordered = Number(sum?.total_ordered || 0);
    const notice = String(data?.notice || sum?.notice || "").trim();
    if (ordered === 0 && notice) {
      setActionStatus(notice, "warn", false);
    } else {
      setActionStatus(`✓ ${t("automateRunCompletedLive", { count: ordered })}`, "ok", false);
    }
    if (isLogsPanelOpen()) {
      await loadLogs();
    }
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    automateRunInFlight = false;
    renderAutomateJobsTab();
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
  el.classList.remove("beta-disabled");
  const used = Number(state?.automate_global_movie_quota_used || 0);
  const limit = Number(state?.automate_global_movie_quota_limit || state?.radarr?.global_daily_movie_limit || 10);
  el.textContent = t("automateGlobalQuotaStatus", { used, limit });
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
      diffMs = Math.max(0, ts - Date.now());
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
  if (st === "downloading" || st === "importing" || st === "indexing") {
    if (ord.sabnzbd_stage) {
      stBadge = ord.sabnzbd_stage;
    } else if (st === "downloading") {
      const pct = Math.round(Number(ord.progress_pct || 0));
      stBadge = ord.time_left ? `${pct}% (${ord.time_left})` : `${pct}%`;
    } else if (st === "importing") {
      stBadge = t("automateChipImporting");
    } else {
      stBadge = t("automateChipIndexing");
    }
  } else if (st === "complete_unmatched") {
    stBadge = t("automateChipUnmatched");
  } else if (st === "complete") {
    stBadge = t("automateChipComplete");
  } else if (st === "pending_delete") {
    stBadge = t("automateChipPendingDel");
  } else if (st === "searching" || st === "ordered") {
    stBadge = t("automateChipSearching");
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
  const orders = Array.isArray(rt.orders) && rt.orders.length > 0
    ? rt.orders
    : (Array.isArray(state?.automate_orders) ? state.automate_orders.filter(o => Number(o.list_id) === listId) : []);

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
  if (typeof patchAutomateSetupSelectOptions === "function") {
    patchAutomateSetupSelectOptions();
  }
}

function patchAutomateListsLiveUI() {
  renderAutomateGlobalQuotaBadge();
  renderAutomateToolbarStatusBadges();
  renderAutomateLastRunSummary();
  renderAutomateListsTab();
  if (typeof patchAutomateSetupModalLiveUI === "function") {
    patchAutomateSetupModalLiveUI();
  }
}

function isAutomateSetupModalOpen() {
  return Boolean(document.getElementById("automateListSetupModal")?.classList.contains("open"));
}

function startAutomateLiveTimers() {
  if (automateCountdownTimer) {
    clearInterval(automateCountdownTimer);
    automateCountdownTimer = null;
  }
  automateCountdownTimer = setInterval(() => {
    if (!isMasterAutomateTabOpen() && !isAutomateSetupModalOpen()) {
      stopAutomateLiveTimers();
      return;
    }
    if (!document.hidden) tickAutomateCountdowns();
  }, 1000);
  syncUnifiedAutomatePolling();
}

function stopAutomateLiveTimers() {
  if (automateCountdownTimer) {
    clearInterval(automateCountdownTimer);
    automateCountdownTimer = null;
  }
  syncUnifiedAutomatePolling();
}

let draggedJobListId = 0;

function formatJobLocalScheduleLabel(isoStr) {
  if (!isoStr) return "—";
  const d = new Date(isoStr);
  if (Number.isNaN(d.getTime())) return String(isoStr);
  const now = new Date();
  const sameDay = (a, b) => a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
  const tom = new Date(now);
  tom.setDate(tom.getDate() + 1);
  const hhmm = d.toLocaleTimeString(currentLang || undefined, { hour: "2-digit", minute: "2-digit", hour12: false });
  if (sameDay(d, now)) return `${t("jobTodayPrefix")} ${hhmm}`;
  if (sameDay(d, tom)) return `${t("jobTomorrowPrefix")} ${hhmm}`;
  return `${d.toLocaleDateString(currentLang || undefined, { weekday: "short" })} ${hhmm}`;
}

function renderAutomateJobsTab() {
  renderFailSafeBanners();
  const rules = state.rules || {};
  const activeRules = Object.values(rules)
    .filter(r => r && r.automate_enabled)
    .sort((a, b) => (Number(a.automate_id || 0) - Number(b.automate_id || 0)) || (a.list_id - b.list_id));

  renderAutomateGlobalQuotaBadge();
  renderAutomateToolbarStatusBadges();

  const sonarrNote = document.getElementById("automateSonarrPausedNote");
  if (sonarrNote) {
    sonarrNote.classList.toggle("hidden", state.sonarr_paused === false);
    sonarrNote.textContent = t("automateSonarrPausedNote");
  }

  const forecast = state?.automate_job_forecast || {};
  const jobs = Array.isArray(forecast.jobs) ? forecast.jobs : [];
  const nextJob = forecast.next_job || jobs[0] || null;
  const nextRunEl = document.getElementById("automateNextRunInfo");
  const pacer = state?.automate_pacer || {};
  const schedAt = nextJob?.scheduled_at || pacer.next_list_eligible_at;
  if (nextRunEl) {
    nextRunEl.textContent = schedAt
      ? `${t("automateNextRunLbl")} ${formatJobLocalScheduleLabel(schedAt)}`
      : t("automateNextRunPending");
  }

  const quietActive = Boolean(state?.automate_quiet_hours_active);
  const failSafeActive = Boolean(state?.fail_safe?.active);
  const runBtn = document.getElementById("btnRunAutomateNow");
  if (runBtn) {
    const hasConfigured = activeRules.some(r => r && r.automate_configured);
    runBtn.disabled = automateRunInFlight || !hasConfigured || quietActive || failSafeActive;
    runBtn.innerHTML = automateRunInFlight
      ? `${spinnerHTML()} ${escapeHtml(t("automateRunning"))}`
      : escapeHtml(t("automateRunAllBtn"));
  }

  // Section 1: Running Now banner (only visible while actively executing)
  const runningBanner = document.getElementById("automateJobsRunningBanner");
  if (runningBanner) {
    const jobRunning = Boolean(state?.job?.running && state?.job?.kind === "automate");
    const curListId = Number(pacer.current_list_id || 0);
    if (jobRunning || curListId > 0) {
      const detailTxt = (state?.job?.detail || (curListId > 0 ? `Running list #${curListId}…` : t("automateRunning")));
      runningBanner.classList.remove("hidden");
      runningBanner.innerHTML = `<span>${spinnerHTML()} <strong>${escapeHtml(t("automateRunningNowLabel"))}</strong> ${escapeHtml(detailTxt)}</span>`;
    } else {
      runningBanner.classList.add("hidden");
      runningBanner.innerHTML = "";
    }
  }

  // Section 2: 48-Hour Schedule Queue (Drag & Drop)
  const queueEl = document.getElementById("automateJobsForecastList");
  if (queueEl) {
    if (jobs.length === 0) {
      queueEl.innerHTML = `<div class="beta-delete-empty">${escapeHtml(t("automateJobsQueueEmpty"))}</div>`;
    } else {
      queueEl.innerHTML = jobs.map((job, idx) => {
        const lid = Number(job.list_id || 0);
        const aid = Number(job.automate_id || lid || idx + 1);
        const qty = Number(job.estimated_downloads ?? job.planned_orders ?? 0);
        const prioReason = String(job.priority_reason || "base_priority");
        const prioLabel = job.priority_label || (job.priority ? `Base priority #${job.priority}` : "");
        const prioCls = prioReason === "user_priority" ? "is-user" : (prioReason === "watched_boost" ? "is-watched" : "");
        return `
          <div class="automate-job-row" draggable="true" data-list-id="${lid}"
               ondragstart="onJobRowDragStart(event, ${lid})"
               ondragover="onJobRowDragOver(event)"
               ondragleave="onJobRowDragLeave(event)"
               ondrop="onJobRowDrop(event, ${lid})"
               ondragend="onJobRowDragEnd(event)">
            <span class="automate-job-drag-handle" title="${escapeHtml(t("automateDragToReorderHint"))}" aria-hidden="true">⋮⋮</span>
            <div class="automate-job-main">
              <div class="automate-job-title-row">
                <span class="automate-id-pill">#${aid}</span>
                <strong>${escapeHtml(job.list_name || (lid ? `List #${lid}` : "Automate"))}</strong>
                <span class="badge">${escapeHtml(formatJobLocalScheduleLabel(job.scheduled_at))}</span>
                <span class="badge">${escapeHtml(t("jobBlockUpTo", { count: Math.max(1, qty) }))}</span>
                ${prioLabel ? `<span class="badge job-priority-pill ${prioCls}">${escapeHtml(prioLabel)}</span>` : ""}
              </div>
            </div>
            <div class="automate-job-row-right">
              <button type="button" class="sm" ${quietActive || failSafeActive || automateRunInFlight ? "disabled" : ""} onclick="runSingleAutomateJobNow(${lid})">${escapeHtml(t("automateRunNowBtn"))}</button>
            </div>
          </div>
        `;
      }).join("");
    }
  }

  // Section 3a: Completed Jobs (Last 24 Hours)
  const completedEl = document.getElementById("automateJobsCompletedList");
  const completedItems = Array.isArray(forecast.completed_24h) ? forecast.completed_24h : [];
  if (completedEl) {
    if (completedItems.length === 0) {
      completedEl.innerHTML = `<div class="muted-empty-inline">${escapeHtml(t("automateJobsCompletedEmpty"))}</div>`;
    } else {
      completedEl.innerHTML = completedItems.map(item => `
        <div class="automate-completed-row">
          <span><strong>${escapeHtml(item.list_name || "Automate")}</strong> · ${escapeHtml(item.summary || `${item.ordered_count || 0} ordered`)}</span>
          <span class="badge">${escapeHtml(formatDateTime(item.finished_at || item.started_at))}</span>
        </div>
      `).join("");
    }
  }

  // Section 3b: Collapsible Quarantine & Cooldowns
  const qItems = Array.isArray(forecast.quarantined) ? forecast.quarantined : [];
  const qBadge = document.getElementById("automateJobsQuarantineBadge");
  if (qBadge) qBadge.textContent = String(qItems.length);
  const qListEl = document.getElementById("automateJobsQuarantineList");
  if (qListEl) {
    if (qItems.length === 0) {
      qListEl.innerHTML = `<div class="muted-empty-inline">${escapeHtml(t("automateQuarantineEmpty"))}</div>`;
    } else {
      qListEl.innerHTML = qItems.map(q => `
        <div class="automate-quarantine-row">
          <span><strong>${escapeHtml(q.title || `TMDB #${q.tmdb_id}`)}</strong>${q.year ? ` (${q.year})` : ""} · ${escapeHtml(q.reason || "cooldown")} · ${escapeHtml(formatDateTime(q.cooldown_until))}</span>
          <button type="button" class="sm" onclick="releaseQuarantineEntry(${Number(q.tmdb_id || 0)}, '${escapeHtml(q.media_type || "movie")}', false)">${escapeHtml(t("automateReleaseBtn"))}</button>
        </div>
      `).join("") + (qItems.length > 1 ? `<div><button type="button" class="sm" onclick="releaseQuarantineEntry(0, '', true)">${escapeHtml(t("automateReleaseAllBtn"))}</button></div>` : "");
    }
  }
}

function onJobRowDragStart(ev, listId) {
  draggedJobListId = Number(listId || 0);
  ev.currentTarget?.classList.add("dragging");
  if (ev.dataTransfer) {
    ev.dataTransfer.effectAllowed = "move";
    ev.dataTransfer.setData("text/plain", String(draggedJobListId));
  }
}

function onJobRowDragOver(ev) {
  ev.preventDefault();
  if (ev.dataTransfer) ev.dataTransfer.dropEffect = "move";
  ev.currentTarget?.classList.add("drag-over");
}

function onJobRowDragLeave(ev) {
  ev.currentTarget?.classList.remove("drag-over");
}

function onJobRowDragEnd(ev) {
  ev.currentTarget?.classList.remove("dragging");
  document.querySelectorAll(".automate-job-row.drag-over").forEach(n => n.classList.remove("drag-over"));
  draggedJobListId = 0;
}

async function onJobRowDrop(ev, targetListId) {
  ev.preventDefault();
  ev.currentTarget?.classList.remove("drag-over");
  const srcId = draggedJobListId || Number(ev.dataTransfer?.getData("text/plain") || 0);
  const dstId = Number(targetListId || 0);
  draggedJobListId = 0;
  if (!srcId || !dstId || srcId === dstId) return;

  const jobs = Array.isArray(state?.automate_job_forecast?.jobs) ? state.automate_job_forecast.jobs : [];
  const seen = new Set();
  const uniqueIds = [];
  for (const j of jobs) {
    const id = Number(j.list_id || 0);
    if (id && !seen.has(id)) {
      seen.add(id);
      uniqueIds.push(id);
    }
  }
  const fromIdx = uniqueIds.indexOf(srcId);
  const toIdx = uniqueIds.indexOf(dstId);
  if (fromIdx < 0 || toIdx < 0) return;
  uniqueIds.splice(fromIdx, 1);
  uniqueIds.splice(toIdx, 0, srcId);

  try {
    const res = await apiFetch("api/automate/jobs/reorder", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ordered_list_ids: uniqueIds })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.automate_job_forecast) state.automate_job_forecast = data.automate_job_forecast;
    if (data?.next_run_at && state?.automate_pacer) state.automate_pacer.next_list_eligible_at = data.next_run_at;
    renderAutomateJobsTab();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function runSingleAutomateJobNow(listId) {
  if (!listId) return;
  try {
    setActionStatus(`${t("automateRunning")} (#${listId})`, "", true);
    const res = await apiFetch("api/automate/jobs/run", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ list_id: Number(listId) })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.automate_job_forecast) state.automate_job_forecast = data.automate_job_forecast;
    await loadState(false, { skipJobPollKick: true });
    renderAutomateJobsTab();
    setActionStatus(`✓ ${t("automateRunSuccess", { count: Number(data?.result?.ordered_count || 0) })}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function releaseQuarantineEntry(tmdbId, mediaType, all) {
  try {
    const res = await apiFetch("api/automate/quarantine/clear", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ tmdb_id: Number(tmdbId || 0), media_type: mediaType || "movie", all: Boolean(all) })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data?.automate_job_forecast) state.automate_job_forecast = data.automate_job_forecast;
    renderAutomateJobsTab();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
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
  const orders = Array.isArray(state?.automate_orders) ? state.automate_orders : [];

  gridEl.innerHTML = `<div class="automate-compact-rows">${activeRules.map(rule => {
    const lid = Number(rule.list_id);
    const meta = listMap.get(rule.list_id) || {};
    const isWatchlist = rule.list_id === WATCHLIST_LIST_ID || meta.category === "watchlist";
    const title = (rule.custom_title || "").trim() || (isWatchlist ? t("badgeWatchlist") : (meta.name || `MDBList #${lid}`));
    const mediaType = meta.mediatype || "mixed";
    const mediaLabel = mediaType === "movie" ? t("mediaMovie") : (mediaType === "show" ? t("mediaShow") : t("mediaMixed"));
    const configured = Boolean(rule.automate_configured);
    const dailyLimit = Math.max(1, Math.min(10, Number(rule.automate_daily_limit || 3) || 3));
    const quotaUsed = Number(quotaMap[rule.list_id] || 0);
    const listOrders = orders.filter(o => o.list_id === rule.list_id);
    const activeCnt = listOrders.filter(o => ["ordered", "searching", "downloading", "importing", "indexing"].includes(String(o.status || "").toLowerCase())).length;
    const readyCnt = listOrders.filter(o => ["complete", "complete_unmatched"].includes(String(o.status || "").toLowerCase())).length;
    const getMode = rule.automate_get_mode || "list_order";
    const getModeLbl = t({
      list_order: "automateGetListOrder",
      random: "automateGetRandom",
      popularity_desc: "automateGetPopularityDesc",
      imdb_desc: "automateGetImdbDesc",
      tmdb_desc: "automateGetTmdbDesc",
      score_desc: "automateGetScoreDesc",
      release_desc: "automateGetReleaseDesc",
      release_asc: "automateGetReleaseAsc",
      added_desc: "automateGetAddedDesc",
      added_asc: "automateGetAddedAsc"
    }[getMode] || "automateGetListOrder");
    const rt = (state && state.automate_list_runtime && (state.automate_list_runtime[lid] || state.automate_list_runtime[String(lid)])) || {};
    const estPerTitleSec = Number(rt.estimated_seconds_per_title || 0);
    const lastJobSec = Number(rt.last_job_duration_seconds || 0);
    const estFmt = estPerTitleSec > 0 ? formatCompactDurationSec(estPerTitleSec) : "";
    const lastFmt = lastJobSec > 0 ? formatCompactDurationSec(lastJobSec) : "";
    const carryOver = Boolean(rt.pending_carry_over);

    const microParts = [
      `${t("automatePriorityLbl")}: ${Number(rule.automate_priority || 3) || 3}`,
      getModeLbl,
      rule.automate_delete_watched ? t("automateCompactWatchedOn") : "",
      estFmt ? t("automateTimingPerTitle", { dur: estFmt }) : "",
      lastFmt ? t("automateTimingLastJob", { dur: lastFmt }) : ""
    ];
    if (activeCnt > 0) microParts.push(t("automateStatusActiveCount", { count: activeCnt }));
    if (readyCnt > 0) microParts.push(t("automateStatusReadyCount", { count: readyCnt }));

    return `
      <div id="automateCompactRow-${lid}" class="automate-compact-row">
        <div class="automate-compact-main">
          <div class="automate-list-title-wrap">
            <span class="automate-id-pill">#${Number(rule.automate_id || 0)}</span>
            <span class="automate-list-title">${escapeHtml(title)}</span>
            <span class="badge type">${escapeHtml(mediaLabel)}</span>
            <span class="badge ${configured ? "automate-active" : "automate-pending"}">${escapeHtml(configured ? t("automateStatusActive") : t("automateStatusPending"))}</span>
            <span id="automateQuotaPill-${lid}" class="badge automate-quota-pill">${escapeHtml(t("automateQuotaStatus", { used: quotaUsed, limit: dailyLimit }))}</span>
            ${carryOver ? `<span class="badge automate-carry-badge">${escapeHtml(t("automateCarryOverBadge"))}</span>` : ""}
          </div>
          <div class="automate-compact-meta">${escapeHtml(microParts.filter(Boolean).join(" · "))}</div>
        </div>
        <div class="automate-compact-actions">
          <button type="button" class="sm automate-setup-yellow-btn" onclick="openAutomateSetupModal(${lid})">
            ${escapeHtml(configured ? t("automateSetupBtn") : t("automateFinishSetupBtn"))}
          </button>
        </div>
      </div>
    `;
  }).join("")}</div>`;
}

async function openCandidatePreviewModal(listId, overrideFilters = null) {
  const modal = document.getElementById("candidatePreviewModal");
  const subEl = document.getElementById("candidatePreviewSub");
  const bodyEl = document.getElementById("candidatePreviewBody");
  if (subEl) subEl.textContent = t("automatePreviewLoading");
  if (bodyEl) bodyEl.innerHTML = `<div class="beta-delete-empty">${spinnerHTML()} ${escapeHtml(t("automatePreviewLoading"))}</div>`;
  if (modal) modal.classList.add("open");

  const rule = getRule(listId);
  const getMode = (overrideFilters?.getMode || rule.automate_get_mode || "list_order").trim();
  const media = (overrideFilters?.media || rule.automate_media || "both").trim();
  const minVotes = Number(overrideFilters?.minVotes ?? rule.automate_min_votes ?? 0) || 0;
  const minImdb = Number(overrideFilters?.minImdb ?? rule.automate_min_imdb ?? 0) || 0;
  const yearMin = Number(overrideFilters?.yearMin ?? rule.automate_year_min ?? 0) || 0;
  const yearMax = Number(overrideFilters?.yearMax ?? rule.automate_year_max ?? 0) || 0;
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
    jobs: "histFilterJobs",
    downloads: "histFilterDownloads",
    cleanup: "histFilterCleanup",
    system: "histFilterSystem"
  };
  for (const [key, id] of Object.entries(btnMap)) {
    document.getElementById(id)?.classList.toggle("active", activeAutomateHistoryFilter === key);
  }
  renderAutomateHistoryTab(false);
}

async function refreshAutomateHistoryTab() {
  await renderAutomateHistoryTab(true);
}

function getRadarrQualityOptionNames(probe) {
  const opts = (probe && Array.isArray(probe.quality_options)) ? probe.quality_options : [];
  if (opts.length > 0) {
    return opts.map(o => String(o.name || "").trim()).filter(Boolean);
  }
  return [
    "Unknown",
    "Workprint",
    "CAM",
    "TELESYNC",
    "TELECINE",
    "DVDSCR",
    "REGIONAL",
    "SDTV",
    "WEBDL-480p",
    "WEBRip-480p",
    "DVD",
    "Bluray-480p",
    "HDTV-720p",
    "WEBDL-720p",
    "WEBRip-720p",
    "Bluray-720p",
    "HDTV-1080p",
    "WEBDL-1080p",
    "WEBRip-1080p",
    "Bluray-1080p",
    "Remux-1080p",
    "HDTV-2160p",
    "WEBDL-2160p",
    "WEBRip-2160p",
    "Bluray-2160p",
    "Remux-2160p"
  ];
}

function pickPreferredQualityOption(names, candidates, fallbackIdx) {
  for (const c of candidates) {
    const found = names.find(n => n.toLowerCase() === c.toLowerCase());
    if (found) return found;
  }
  return names[Math.max(0, Math.min(names.length - 1, fallbackIdx))] || "";
}

function populateRadarrProfileBuilder(probe, srv) {
  const minSel = document.getElementById("radarrProfileMinQuality");
  const maxSel = document.getElementById("radarrProfileMaxQuality");
  const copySel = document.getElementById("radarrProfileCopyFrom");
  const upgChk = document.getElementById("radarrProfileAllowUpgrades");
  const defChk = document.getElementById("radarrProfileSetDefault");
  const buildBtn = document.getElementById("btnBuildRadarrProfile");
  const names = getRadarrQualityOptionNames(probe);
  const pb = (srv && srv.profile_builder) || {};

  if (minSel) {
    const curMin = minSel.value;
    const savedMin = pb.min_quality && names.includes(pb.min_quality) ? pb.min_quality : "";
    const defMin = savedMin || ((curMin && names.includes(curMin))
      ? curMin
      : pickPreferredQualityOption(names, ["WEBDL-1080p", "WEB 1080p", "HDTV-1080p", "Bluray-1080p", "Bluray-720p"], Math.floor(names.length / 2)));
    minSel.innerHTML = names.map(n =>
      `<option value="${escapeHtml(n)}" ${n === defMin ? "selected" : ""}>${escapeHtml(n)}</option>`
    ).join("");
  }
  if (maxSel) {
    const curMax = maxSel.value;
    const savedMax = pb.max_quality && names.includes(pb.max_quality) ? pb.max_quality : "";
    const defMax = savedMax || ((curMax && names.includes(curMax))
      ? curMax
      : pickPreferredQualityOption(names, ["Bluray-1080p", "Remux-1080p", "WEBDL-1080p", "Bluray-2160p"], names.length - 1));
    maxSel.innerHTML = names.map(n =>
      `<option value="${escapeHtml(n)}" ${n === defMax ? "selected" : ""}>${escapeHtml(n)}</option>`
    ).join("");
  }
  if (copySel) {
    const savedCopy = Number(pb.copy_from_profile_id || 0);
    const curCopy = savedCopy > 0 ? String(savedCopy) : String(copySel.value || "0");
    const profiles = (probe && Array.isArray(probe.quality_profiles)) ? probe.quality_profiles : [];
    const opts = [`<option value="0">${escapeHtml(t("radarrProfileCopyNone"))}</option>`];
    for (const p of profiles) {
      const sel = String(p.id) === curCopy;
      opts.push(`<option value="${Number(p.id)}" ${sel ? "selected" : ""}>${escapeHtml(p.name)}</option>`);
    }
    copySel.innerHTML = opts.join("");
  }
  if (upgChk && typeof pb.allow_upgrades === "boolean") {
    upgChk.checked = pb.allow_upgrades;
  }
  if (defChk && typeof pb.set_as_default === "boolean") {
    defChk.checked = pb.set_as_default;
  }
  if (buildBtn) {
    const hasConn = Boolean(srv && srv.has_api_key && srv.url);
    buildBtn.disabled = !hasConn;
  }
}

async function buildNexusRadarrProfile() {
  if (isFreeTierAccount()) {
    openFreeTierSettingsModal();
    return;
  }
  const btn = document.getElementById("btnBuildRadarrProfile");
  const statusEl = document.getElementById("radarrProfileBuildStatus");
  const minQuality = (document.getElementById("radarrProfileMinQuality")?.value || "").trim();
  const maxQuality = (document.getElementById("radarrProfileMaxQuality")?.value || "").trim();
  const allowUpgrades = Boolean(document.getElementById("radarrProfileAllowUpgrades")?.checked);
  const copyFromId = Number(document.getElementById("radarrProfileCopyFrom")?.value || 0);
  const setAsDefault = Boolean(document.getElementById("radarrProfileSetDefault")?.checked);

  if (!minQuality || !maxQuality) return;
  if (btn) btn.disabled = true;
  if (statusEl) {
    statusEl.className = "automate-test-detail";
    statusEl.innerHTML = `${spinnerHTML()} ${escapeHtml(t("radarrProfileBuilding"))}`;
  }

  try {
    const res = await apiFetch("api/automate/radarr/profile", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        min_quality: minQuality,
        max_quality: maxQuality,
        allow_upgrades: allowUpgrades,
        copy_from_profile_id: copyFromId,
        set_as_default: setAsDefault
      })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    const data = await res.json();
    if (data && data.radarr) {
      state.radarr = data.radarr;
      if (data.radarr.probe) {
        arrLiveProbes.radarr = data.radarr.probe;
      }
    }
    populateArrConfigUI();
    patchAutomateListsSelectOptions();
    patchAutomateSetupSelectOptions();
    const profName = (data && data.profile && data.profile.name) || "Nexus Automate";
    const msg = t("radarrProfileSaved", { name: profName });
    if (statusEl) {
      statusEl.className = "automate-test-detail ok";
      statusEl.textContent = msg;
    }
    showSavedPill("masterSavedPill");
    setActionStatus(`✓ ${msg}`, "ok", false);
  } catch (e) {
    if (statusEl) {
      statusEl.className = "automate-test-detail err";
      statusEl.textContent = e.message || t("requestFailed");
    }
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function getHistoryBadgeSpec(kind) {
  const k = String(kind || "").toLowerCase();
  const map = {
    run: ["hist-badge-job", t("automateHistKindRun")],
    cycle_complete: ["hist-badge-job", t("automateHistKindRun")],
    watched_sweep: ["hist-badge-job", t("automateHistKindWatched")],
    job: ["hist-badge-job", t("automateHistKindJob")],
    sync_summary: ["hist-badge-job", t("nexusModuleSync")],
    sync: ["hist-badge-job", t("nexusModuleSync")],
    poster: ["hist-badge-completed", t("masterTabPoster")],
    ordered: ["hist-badge-ordered", t("automateHistKindOrdered")],
    downloading: ["hist-badge-ordered", t("automateHistFilterDownloads")],
    completed: ["hist-badge-completed", t("automateHistKindCompleted")],
    delivered: ["hist-badge-completed", t("automateHistKindCompleted")],
    complete: ["hist-badge-completed", t("automateHistKindCompleted")],
    completed_unmatched: ["hist-badge-system", t("automateHistKindUnmatched")],
    replaced: ["hist-badge-system", t("automateHistKindReplaced")],
    fillup: ["hist-badge-system", t("statsMetricFillUp")],
    import_blocked_retry: ["hist-badge-system", t("automateHistKindRetry")],
    import_retry: ["hist-badge-system", t("automateHistKindRetry")],
    fallback_scan: ["hist-badge-system", t("automateHistKindRetry")],
    watched_cleanup: ["hist-badge-cleanup", t("automateHistKindWatched")],
    watched_marked: ["hist-badge-cleanup", t("automateHistKindWatched")],
    keep: ["hist-badge-completed", t("histKindKeep")],
    keep_protected: ["hist-badge-completed", t("histKindKeep")],
    reverted: ["hist-badge-system", t("histKindReverted")],
    expired: ["hist-badge-cleanup", t("automateHistKindExpired")],
    deleted: ["hist-badge-cleanup", t("automateHistKindDeleted")],
    watchdog: ["hist-badge-cleanup", t("automateHistKindWatchdog")],
    watchdog_summary: ["hist-badge-cleanup", t("automateHistKindWatchdog")],
    backup: ["hist-badge-job", t("generalSubTabBackup")],
    failsafe: ["hist-badge-error", "Fail-Safe"],
    command: ["hist-badge-job", t("ntHistFilterCommands")],
    rejected: ["hist-badge-error", t("histKindRejected")],
    quiet_hours: ["hist-badge-system", t("automateHistKindQuietHours")],
    pacer: ["hist-badge-system", t("automateHistKindCooldown")],
    cooldown: ["hist-badge-system", t("automateHistKindCooldown")],
    quota: ["hist-badge-error", t("automateHistKindBlocked")],
    blocked: ["hist-badge-error", t("automateHistKindBlocked")],
    failed: ["hist-badge-error", t("automateHistKindFailed")],
    unavailable: ["hist-badge-error", t("automateHistKindUnavailable")]
  };
  return map[k] || ["", kind || "event"];
}

function getNexusModuleLabel(mod) {
  switch (String(mod || "").toLowerCase()) {
    case "nexus_sync": return t("nexusModuleSync");
    case "nexus_automate": return t("masterTabAutomate");
    case "nexus_talk": return t("masterTabNexusTalk");
    case "nexus_poster": return t("masterTabPoster");
    default: return "System";
  }
}

function renderLedgerEventsTableHTML(items, opts = {}) {
  const rows = Array.isArray(items) ? items : [];
  const emptyKey = opts.emptyKey || "automateHistoryEmpty";
  if (rows.length === 0) {
    return `<div class="beta-delete-empty">${escapeHtml(t(emptyKey))}</div>`;
  }
  const showModule = Boolean(opts.showModuleBadge);
  const rowsHTML = rows.map(ev => {
    const [badgeCls, badgeLabel] = getHistoryBadgeSpec(ev.category || ev.kind);
    const titleTxt = ev.title ? `${ev.title}${ev.year ? ` (${ev.year})` : ""}` : "—";
    const listTxt = ev.list_name || (ev.list_id === NEXUS_TALK_LIST_ID ? t("masterTabNexusTalk") : (ev.list_id ? `#${ev.list_id}` : "—"));
    const tsTxt = ev.timestamp || (ev.timestamp_ms ? new Date(ev.timestamp_ms).toISOString() : "");
    const modCell = showModule
      ? `<td><span class="nexus-mod-badge mod-${escapeHtml(ev.module || "system")}">${escapeHtml(getNexusModuleLabel(ev.module))}</span></td>`
      : "";
    return `
      <tr>
        <td>${escapeHtml(formatDateTime(tsTxt))}</td>
        ${modCell}
        <td><span class="hist-badge ${escapeHtml(badgeCls)}">${escapeHtml(badgeLabel)}</span></td>
        <td>${escapeHtml(listTxt)}</td>
        <td>${escapeHtml(titleTxt)}</td>
        <td>${escapeHtml(String(ev.summary || ev.detail || "").trim())}</td>
      </tr>
    `;
  }).join("");

  return `
    <table class="automate-history-table">
      <thead>
        <tr>
          <th>${escapeHtml(t("automateHistColTime"))}</th>
          ${showModule ? `<th>${escapeHtml(t("statsColModule"))}</th>` : ""}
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

const ledgerEventRequestsSeq = new Map();

async function loadAndRenderLedgerEvents(opts = {}) {
  const wrap = document.getElementById(opts.wrapId || "");
  if (!wrap) return;
  const seq = (ledgerEventRequestsSeq.get(opts.wrapId) || 0) + 1;
  ledgerEventRequestsSeq.set(opts.wrapId, seq);

  const params = new URLSearchParams();
  if (opts.module && opts.module !== "all") params.set("module", opts.module);
  if (opts.category && opts.category !== "all") params.set("category", opts.category);
  if (opts.window) params.set("window", opts.window);
  params.set("limit", String(opts.limit || 100));
  if (opts.refresh) params.set("refresh", "1");

  if (!wrap.innerHTML) {
    wrap.innerHTML = `<div class="beta-delete-empty">${spinnerHTML()}</div>`;
  }
  try {
    const res = await apiFetch(`api/events?${params.toString()}`);
    if (ledgerEventRequestsSeq.get(opts.wrapId) !== seq) return;
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    const items = Array.isArray(data?.items) ? data.items : [];
    wrap.innerHTML = renderLedgerEventsTableHTML(items, opts);
  } catch (e) {
    if (ledgerEventRequestsSeq.get(opts.wrapId) !== seq) return;
    wrap.innerHTML = `<div class="beta-delete-empty">${escapeHtml(e.message || t("requestFailed"))}</div>`;
  }
}

async function renderAutomateHistoryTab(forceRefresh = false) {
  await loadAndRenderLedgerEvents({
    module: "nexus_automate",
    category: activeAutomateHistoryFilter || "all",
    wrapId: "automateHistoryTableWrap",
    emptyKey: "automateHistoryEmpty",
    limit: 120,
    refresh: Boolean(forceRefresh),
    showModuleBadge: false
  });
}

// --- Standalone Per-List Automate Setup Modal ---

let activeAutomateSetupListId = null;
let automateSetupSaveTimer = null;

function applyAutomateSetupTranslations() {
  setTextById("automateSetupSub", t("automateSetupSub"));
  setTextById("lblAutoSetupGetMode", t("automateGetModeLbl"));
  setTextById("lblAutoSetupMedia", t("automateMediaLbl"));
  setTextById("lblAutoSetupProfile", t("automateQualityProfileLbl"));
  setTextById("lblAutoSetupRoot", t("automateRootFolderLbl"));
  setTextById("lblAutoSetupLimit", t("automateDailyLimitLbl"));
  setTextById("lblAutoSetupPriority", t("automatePriorityLbl"));
  setTextById("lblAutoSetupMinVotes", t("automateMinVotesLbl"));
  setTextById("lblAutoSetupMinImdb", t("automateMinImdbLbl"));
  setTextById("lblAutoSetupYearMin", t("automateYearMinLbl"));
  setTextById("lblAutoSetupYearMax", t("automateYearMaxLbl"));
  setTextById("lblAutoSetupDeleteWatched", t("automateDeleteWatchedLbl"));
  setTextById("lblAutoSetupUnmonitorCompleted", t("automateUnmonitorCompletedLbl"));
  setTextById("btnAutoSetupPreview", t("automatePreviewBtn"));
  setTextById("btnAutoSetupFinish", t("automateFinishSetupBtn"));
}

function patchAutomateSetupSelectOptions() {
  if (activeAutomateSetupListId === null || !isAutomateSetupModalOpen()) return;
  const rule = getRule(activeAutomateSetupListId);
  const meta = (state.lists || []).find(l => l.id === activeAutomateSetupListId) || {};
  const mediaType = meta.mediatype || "mixed";
  const profEl = document.getElementById("autoSetupProfile");
  if (profEl && document.activeElement !== profEl) {
    const cur = Number(profEl.value || rule.automate_quality_profile_id || 0);
    profEl.innerHTML = buildAutomateProfileOptionsHTML(mediaType, cur);
  }
  const rootEl = document.getElementById("autoSetupRoot");
  if (rootEl && document.activeElement !== rootEl) {
    const cur = rootEl.value || rule.automate_root_folder || "";
    rootEl.innerHTML = buildAutomateRootOptionsHTML(mediaType, cur);
  }
}

function patchAutomateSetupModalLiveUI() {
  if (activeAutomateSetupListId === null || !isAutomateSetupModalOpen()) return;
  const listId = activeAutomateSetupListId;
  const rule = getRule(listId);
  const configured = Boolean(rule.automate_configured);
  const dailyLimit = Math.max(1, Math.min(10, Number(rule.automate_daily_limit || 3) || 3));
  const quotaUsed = Number((state.automate_quota_used && state.automate_quota_used[listId]) || 0);

  setTextById("automateSetupIdPill", `#${Number(rule.automate_id || 0)}`);
  const statusEl = document.getElementById("automateSetupStatusBadge");
  if (statusEl) {
    statusEl.className = `badge ${configured ? "automate-active" : "automate-pending"}`;
    statusEl.textContent = configured ? t("automateStatusActive") : t("automateStatusPending");
  }
  setTextById("automateSetupQuotaPill", t("automateQuotaStatus", { used: quotaUsed, limit: dailyLimit }));
  const liveWrap = document.getElementById("automateSetupLiveStatusWrap");
  if (liveWrap) {
    liveWrap.innerHTML = buildAutomateLiveStatusBoxHTML(rule);
  }
  const finishBtn = document.getElementById("btnAutoSetupFinish");
  if (finishBtn) {
    finishBtn.classList.toggle("hidden", configured);
  }
}

function openAutomateSetupModal(listId) {
  if (isFreeTierAccount()) {
    openFreeTierSettingsModal();
    return;
  }
  const numId = Number(listId);
  activeAutomateSetupListId = numId;
  if (automateSetupSaveTimer) {
    clearTimeout(automateSetupSaveTimer);
    automateSetupSaveTimer = null;
  }

  applyAutomateSetupTranslations();
  const lists = state.lists || [];
  const meta = lists.find(l => l.id === numId) || {};
  const rule = getRule(numId);
  const isWatchlist = numId === WATCHLIST_LIST_ID || meta.category === "watchlist";
  const title = (rule.custom_title || "").trim() || (isWatchlist ? t("badgeWatchlist") : (meta.name || `MDBList #${numId}`));
  const mediaType = meta.mediatype || "mixed";
  const mediaLabel = mediaType === "movie" ? t("mediaMovie") : (mediaType === "show" ? t("mediaShow") : t("mediaMixed"));
  const configured = Boolean(rule.automate_configured);
  const dailyLimit = Math.max(1, Math.min(10, Number(rule.automate_daily_limit || 3) || 3));
  const quotaUsed = Number((state.automate_quota_used && state.automate_quota_used[numId]) || 0);

  setTextById("automateSetupIdPill", `#${Number(rule.automate_id || 0)}`);
  setTextById("automateSetupTitle", title);
  setTextById("automateSetupMediaBadge", mediaLabel);
  const statusEl = document.getElementById("automateSetupStatusBadge");
  if (statusEl) {
    statusEl.className = `badge ${configured ? "automate-active" : "automate-pending"}`;
    statusEl.textContent = configured ? t("automateStatusActive") : t("automateStatusPending");
  }
  setTextById("automateSetupQuotaPill", t("automateQuotaStatus", { used: quotaUsed, limit: dailyLimit }));

  const srvDefault = mediaType === "show" ? (state?.sonarr || {}) : (state?.radarr || {});
  const prefillProfileId = (!configured && !(Number(rule.automate_quality_profile_id || 0) > 0))
    ? Number(srvDefault.default_quality_profile_id || 0)
    : Number(rule.automate_quality_profile_id || 0);
  const prefillRootFolder = (!configured && !String(rule.automate_root_folder || "").trim())
    ? String(srvDefault.default_root_folder || "")
    : String(rule.automate_root_folder || "");

  const getSel = document.getElementById("autoSetupGetMode");
  if (getSel) getSel.innerHTML = buildAutomateGetModeOptionsHTML(rule.automate_get_mode || "list_order");
  const mediaSel = document.getElementById("autoSetupMedia");
  if (mediaSel) mediaSel.innerHTML = buildAutomateMediaOptionsHTML(rule.automate_media || getDefaultAutomateMedia(meta));
  const profSel = document.getElementById("autoSetupProfile");
  if (profSel) profSel.innerHTML = buildAutomateProfileOptionsHTML(mediaType, prefillProfileId);
  const rootSel = document.getElementById("autoSetupRoot");
  if (rootSel) rootSel.innerHTML = buildAutomateRootOptionsHTML(mediaType, prefillRootFolder);
  const limitIn = document.getElementById("autoSetupLimit");
  if (limitIn) limitIn.value = String(dailyLimit);
  const prioSel = document.getElementById("autoSetupPriority");
  if (prioSel) prioSel.innerHTML = buildAutomatePriorityOptionsHTML(Number(rule.automate_priority || 3) || 3);

  const mvIn = document.getElementById("autoSetupMinVotes");
  if (mvIn) mvIn.value = Number(rule.automate_min_votes || 0) || "";
  const miIn = document.getElementById("autoSetupMinImdb");
  if (miIn) miIn.value = Number(rule.automate_min_imdb || 0) || "";
  const yMinIn = document.getElementById("autoSetupYearMin");
  if (yMinIn) yMinIn.value = Number(rule.automate_year_min || 0) || "";
  const yMaxIn = document.getElementById("autoSetupYearMax");
  if (yMaxIn) yMaxIn.value = Number(rule.automate_year_max || 0) || "";

  const delChk = document.getElementById("autoSetupDeleteWatched");
  if (delChk) delChk.checked = Boolean(rule.automate_delete_watched);
  const unmonChk = document.getElementById("autoSetupUnmonitorCompleted");
  if (unmonChk) unmonChk.checked = rule.automate_unmonitor_completed !== false;

  const liveWrap = document.getElementById("automateSetupLiveStatusWrap");
  if (liveWrap) liveWrap.innerHTML = buildAutomateLiveStatusBoxHTML(rule);

  const finishBtn = document.getElementById("btnAutoSetupFinish");
  if (finishBtn) finishBtn.classList.toggle("hidden", configured);

  document.getElementById("automateListSetupModal")?.classList.add("open");
  syncModalOpenBodyClass();
  startAutomateLiveTimers();
  autoResolveArrConfigProbes();
}

function closeAutomateSetupModal() {
  if (automateSetupSaveTimer) {
    clearTimeout(automateSetupSaveTimer);
    automateSetupSaveTimer = null;
    if (activeAutomateSetupListId !== null) {
      const r = getRule(activeAutomateSetupListId);
      if (r && r.automate_configured) {
        saveAutomateSetupRule(activeAutomateSetupListId, false, { silent: true });
      }
    }
  }
  document.getElementById("automateListSetupModal")?.classList.remove("open");
  activeAutomateSetupListId = null;
  syncModalOpenBodyClass();
  stopAutomateLiveTimers();
  if (activeMasterTab === "automate") {
    renderAutomateListsTab();
  }
}

function readAutomateSetupPayload(listId, forceConfigure) {
  const rule = getRule(listId);
  const getModeVal = (document.getElementById("autoSetupGetMode")?.value || "list_order").trim();
  const mediaVal = (document.getElementById("autoSetupMedia")?.value || "both").trim();
  const profVal = Number(document.getElementById("autoSetupProfile")?.value || 0);
  const rootVal = (document.getElementById("autoSetupRoot")?.value || "").trim();
  const limitRaw = Number(document.getElementById("autoSetupLimit")?.value || 3);
  const limitVal = Number.isFinite(limitRaw) && limitRaw >= 1 ? Math.min(10, Math.round(limitRaw)) : 3;
  const prioVal = Number(document.getElementById("autoSetupPriority")?.value || 3);
  const minVotesVal = Math.max(0, Math.round(Number(document.getElementById("autoSetupMinVotes")?.value || 0) || 0));
  const minImdbVal = Math.max(0, Math.min(10, Number(document.getElementById("autoSetupMinImdb")?.value || 0) || 0));

  const yMinRaw = String(document.getElementById("autoSetupYearMin")?.value || "").trim();
  const yMaxRaw = String(document.getElementById("autoSetupYearMax")?.value || "").trim();
  const yMinNum = yMinRaw === "" ? 0 : Math.round(Number(yMinRaw) || 0);
  const yMaxNum = yMaxRaw === "" ? 0 : Math.round(Number(yMaxRaw) || 0);

  return {
    payload: {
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
      automate_year_min: (yMinNum === 0 || yMinNum >= 1900) ? Math.min(2100, yMinNum) : Number(rule.automate_year_min || 0),
      automate_year_max: (yMaxNum === 0 || yMaxNum >= 1900) ? Math.min(2100, yMaxNum) : Number(rule.automate_year_max || 0),
      automate_delete_watched: Boolean(document.getElementById("autoSetupDeleteWatched")?.checked),
      automate_unmonitor_completed: Boolean(document.getElementById("autoSetupUnmonitorCompleted")?.checked),
      configure: Boolean(forceConfigure || rule.automate_configured)
    },
    hasIncompleteYear: (yMinNum > 0 && yMinNum < 1900) || (yMaxNum > 0 && yMaxNum < 1900)
  };
}

async function saveAutomateSetupRule(listId, forceConfigure = false, opts = {}) {
  if (!listId && listId !== 0) return false;
  const { payload, hasIncompleteYear } = readAutomateSetupPayload(listId, forceConfigure);
  if (!opts.allowPartialYear && hasIncompleteYear) {
    return false;
  }
  try {
    const res = await apiFetch("api/automate/rule", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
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
    patchAutomateSetupModalLiveUI();
    renderAutomateListsTab();
    renderSchedulerPanel();
    render();
    showSavedPill("autoSetupSavedPill");
    if (forceConfigure) {
      setActionStatus(`✓ ${t("automateRuleSaved")}`, "ok", false);
    }
    return true;
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
    return false;
  }
}

function onAutomateSetupControlChange(immediate = true) {
  if (activeAutomateSetupListId === null) return;
  const rule = getRule(activeAutomateSetupListId);
  if (!rule.automate_configured) return;
  if (automateSetupSaveTimer) {
    clearTimeout(automateSetupSaveTimer);
    automateSetupSaveTimer = null;
  }
  saveAutomateSetupRule(activeAutomateSetupListId, false, { silent: true });
}

function onAutomateSetupNumberInput() {
  if (activeAutomateSetupListId === null) return;
  const rule = getRule(activeAutomateSetupListId);
  if (!rule.automate_configured) return;
  if (automateSetupSaveTimer) clearTimeout(automateSetupSaveTimer);
  const lid = activeAutomateSetupListId;
  automateSetupSaveTimer = setTimeout(() => {
    automateSetupSaveTimer = null;
    saveAutomateSetupRule(lid, false, { silent: true });
  }, 500);
}

function flushAutomateSetupSave() {
  if (activeAutomateSetupListId === null) return;
  const rule = getRule(activeAutomateSetupListId);
  if (!rule.automate_configured) return;
  if (automateSetupSaveTimer) {
    clearTimeout(automateSetupSaveTimer);
    automateSetupSaveTimer = null;
  }
  saveAutomateSetupRule(activeAutomateSetupListId, false, { allowPartialYear: true, silent: true });
}

async function finishAutomateSetupModal() {
  if (activeAutomateSetupListId === null) return;
  const btn = document.getElementById("btnAutoSetupFinish");
  if (btn) btn.disabled = true;
  try {
    if (automateSetupSaveTimer) {
      clearTimeout(automateSetupSaveTimer);
      automateSetupSaveTimer = null;
    }
    const ok = await saveAutomateSetupRule(activeAutomateSetupListId, true, { allowPartialYear: true });
    if (ok && btn) {
      btn.classList.add("hidden");
    }
  } finally {
    if (btn) btn.disabled = false;
  }
}

function openCandidatePreviewForActiveSetup() {
  if (activeAutomateSetupListId === null) return;
  openCandidatePreviewModal(activeAutomateSetupListId, {
    getMode: (document.getElementById("autoSetupGetMode")?.value || "list_order").trim(),
    media: (document.getElementById("autoSetupMedia")?.value || "both").trim(),
    minVotes: Number(document.getElementById("autoSetupMinVotes")?.value || 0) || 0,
    minImdb: Number(document.getElementById("autoSetupMinImdb")?.value || 0) || 0,
    yearMin: Number(document.getElementById("autoSetupYearMin")?.value || 0) || 0,
    yearMax: Number(document.getElementById("autoSetupYearMax")?.value || 0) || 0
  });
}

// --- Settings -> Scheduler -> Statistics Panel ---

let activeStatsPanelModule = "all";
let activeStatsPanelWindow = "30d";
let statsApiPayloadCache = null;
let statsPanelFetchSeq = 0;

function setStatsPanelModule(mod) {
  const valid = ["all", "nexus_sync", "nexus_automate", "nexus_talk"];
  activeStatsPanelModule = valid.includes(mod) ? mod : "all";
  renderStatisticsPanel(true);
}

function setStatsPanelWindow(win) {
  const valid = ["24h", "48h", "7d", "30d", "all_time"];
  activeStatsPanelWindow = valid.includes(win) ? win : "30d";
  renderStatisticsPanel(false);
}

function downloadAuditLog(win) {
  const w = win === "48h" ? "48h" : "24h";
  const selMod = activeStatsPanelModule || "all";
  const url = resolvePluginPath(`api/audit-log?window=${encodeURIComponent(w)}&module=${encodeURIComponent(selMod)}&format=txt`);
  const a = document.createElement("a");
  a.href = url;
  a.download = `nexus-audit-${selMod}-${w}.log`;
  document.body.appendChild(a);
  a.click();
  if (a.remove) a.remove();
}

function renderStatisticsControlsUI() {
  const modTabsEl = document.getElementById("statsPanelModuleTabs");
  const winTabsEl = document.getElementById("statsPanelWindowTabs");

  const modKeys = [
    ["all", t("tabAll")],
    ["nexus_sync", t("nexusModuleList")],
    ["nexus_automate", t("masterTabAutomate")],
    ["nexus_talk", t("masterTabNexusTalk")]
  ];
  if (modTabsEl) {
    modTabsEl.innerHTML = modKeys.map(([k, lbl]) =>
      `<button type="button" class="sm automate-hist-pill ${activeStatsPanelModule === k ? "active" : ""}" onclick="setStatsPanelModule('${k}')">${escapeHtml(lbl)}</button>`
    ).join("");
  }

  const winKeys = [
    ["24h", t("statsWin24h")],
    ["48h", t("statsWin48h")],
    ["7d", t("statsWin7d")],
    ["30d", t("statsWin30d")],
    ["all_time", t("statsWinAllTime")]
  ];
  if (winTabsEl) {
    winTabsEl.innerHTML = winKeys.map(([k, lbl]) =>
      `<button type="button" class="sm automate-hist-pill ${activeStatsPanelWindow === k ? "active" : ""}" onclick="setStatsPanelWindow('${k}')">${escapeHtml(lbl)}</button>`
    ).join("");
  }
}

async function renderStatisticsPanel(fetchFresh = false) {
  const bodyEl = document.getElementById("masterStatisticsBody");
  if (!bodyEl) return;

  renderStatisticsControlsUI();

  if (fetchFresh || !statsApiPayloadCache || statsApiPayloadCache.module !== activeStatsPanelModule) {
    const seq = ++statsPanelFetchSeq;
    const params = new URLSearchParams({
      module: activeStatsPanelModule,
      window: activeStatsPanelWindow
    });
    if (fetchFresh) params.set("refresh", "1");
    try {
      const res = await apiFetch(`api/statistics?${params.toString()}`);
      if (seq === statsPanelFetchSeq && res.ok) {
        statsApiPayloadCache = await res.json();
      }
    } catch (_) {}
  }

  const fallbackStats = state?.automate_stats || { windows: {}, lists: [] };
  const stats = (statsApiPayloadCache && statsApiPayloadCache.module === activeStatsPanelModule)
    ? statsApiPayloadCache
    : fallbackStats;

  const w = (stats.windows && stats.windows[activeStatsPanelWindow]) || {};
  const runsCount = Number(w.runs_count || 0);
  const warningsCount = Number(w.warnings_count || 0);
  const errorsCount = Number(w.errors_count || 0);
  const ordered = Number(w.ordered_count || 0);
  const delivered = Number(w.delivered_count || 0);
  const watched = Number(w.watched_count || 0);
  const watchPct = Number(w.watch_through_pct || 0);
  const deleted = Number(w.deleted_watched_count || 0);
  const protectedKeep = Number(w.protected_keep_count || 0);
  const reverted = Number(w.reverted_count || 0);
  const freedBytes = Number(w.freed_bytes || 0);
  const pacerPauses = Number(w.pacer_pause_count || 0);
  const quotaStops = Number(w.quota_stop_count || 0);
  const watchdogRepairs = Number(w.watchdog_count || 0);

  const kpiCardsHtml = `
    <div class="stats-kpi-grid">
      <div class="stats-kpi-card">
        <span class="stats-kpi-label">${escapeHtml(t("statsMetricRuns"))}</span>
        <span class="stats-kpi-value">${runsCount.toLocaleString(currentLang)}</span>
        <span class="stats-kpi-sub">${escapeHtml(t("statsMetricWarningsErrors", { warn: warningsCount, err: errorsCount }))}</span>
      </div>
      <div class="stats-kpi-card">
        <span class="stats-kpi-label">${escapeHtml(t("statsMetricOrdered"))}</span>
        <span class="stats-kpi-value">${ordered.toLocaleString(currentLang)}</span>
        <span class="stats-kpi-sub">${escapeHtml(t("statsMetricOrderedSub"))}</span>
      </div>
      <div class="stats-kpi-card">
        <span class="stats-kpi-label">${escapeHtml(t("statsMetricDelivered"))}</span>
        <span class="stats-kpi-value">${delivered.toLocaleString(currentLang)}</span>
        <span class="stats-kpi-sub">${escapeHtml(t("frontStatsWatchPctSub", { pct: watchPct.toFixed(watchPct % 1 === 0 ? 0 : 1) }))} · ${watched.toLocaleString(currentLang)} ${escapeHtml(t("statsColWatched"))}</span>
      </div>
      <div class="stats-kpi-card">
        <span class="stats-kpi-label">${escapeHtml(t("statsMetricCleanupProtected"))}</span>
        <span class="stats-kpi-value">${deleted.toLocaleString(currentLang)} / ${protectedKeep.toLocaleString(currentLang)}</span>
        <span class="stats-kpi-sub">${freedBytes > 0 ? escapeHtml(t("frontStatsFreedSub", { size: formatBytesHuman(freedBytes) })) : escapeHtml(t("statsMetricFreedZero"))}${reverted > 0 ? ` · ${reverted} ${escapeHtml(t("histKindReverted"))}` : ""}</span>
      </div>
      <div class="stats-kpi-card">
        <span class="stats-kpi-label">${escapeHtml(t("statsMetricPacerQuota"))}</span>
        <span class="stats-kpi-value">${(pacerPauses + quotaStops).toLocaleString(currentLang)}</span>
        <span class="stats-kpi-sub">${escapeHtml(t("statsMetricPacerQuotaSub", { pacer: pacerPauses, quota: quotaStops }))}</span>
      </div>
      <div class="stats-kpi-card">
        <span class="stats-kpi-label">${escapeHtml(t("statsMetricWatchdog"))}</span>
        <span class="stats-kpi-value">${watchdogRepairs.toLocaleString(currentLang)}</span>
        <span class="stats-kpi-sub">${escapeHtml(t("statsMetricWatchdogSub"))}</span>
      </div>
    </div>
  `;

  const globalAvgSec = Number(stats.global_avg_seconds_per_title || 0);
  const sampleCount = Number(stats.timing_sample_count || 0);
  const tiers = stats.quality_tiers || {};
  const tierLabels = [
    ["2160p_remux", "2160p Remux"],
    ["2160p_web", "2160p Web"],
    ["1080p_remux", "1080p Remux"],
    ["1080p_web", "1080p Web"],
    ["720p_or_lower", "≤720p"]
  ];
  const tierPills = tierLabels.map(([k, lbl]) => {
    const rec = tiers[k];
    if (!rec || !rec.sample_count) return "";
    const avgTxt = formatCompactDurationSec(rec.ema_seconds_per_title || 0) || "—";
    return `<span class="stats-timing-pill">${escapeHtml(lbl)}: ~${escapeHtml(avgTxt)} (${Number(rec.sample_count || 0)})</span>`;
  }).filter(Boolean).join("");
  const timingBannerHtml = sampleCount > 0
    ? `
      <div class="stats-timing-banner">
        <div class="stats-timing-head">${escapeHtml(t("statsTimingArchiveSummary", { avg: formatCompactDurationSec(globalAvgSec) || "12m", count: sampleCount }))}</div>
        ${tierPills ? `<div class="stats-timing-tiers">${tierPills}</div>` : ""}
      </div>
    `
    : `
      <div class="stats-timing-banner">
        <div class="stats-timing-head">${escapeHtml(t("statsTimingArchiveColdStart"))}</div>
      </div>
    `;

  const lists = Array.isArray(stats.lists) ? stats.lists : [];
  let tableContent = "";
  if (lists.length === 0) {
    tableContent = `<div class="automate-empty-card"><p class="automate-empty-text">${escapeHtml(t("statsPerListEmpty"))}</p></div>`;
  } else {
    const rowsHtml = lists.map(item => {
      const lw = (item.windows && item.windows[activeStatsPanelWindow]) || {};
      const isConnectedBadge = String(item.badge_label || "").toLowerCase() === "connected";
      const stLbl = isConnectedBadge ? t("tgStatusConnected") : (item.active ? t("automateStatusActive") : t("statsStatusInactive"));
      const freedTxt = Number(lw.freed_bytes || 0) > 0 ? formatBytesHuman(lw.freed_bytes) : "—";
      const listTitle = item.list_id === NEXUS_TALK_LIST_ID
        ? t("masterTabNexusTalk")
        : (item.automate_id > 0 ? `#${item.automate_id} ${item.list_name || `List #${item.list_id}`}` : (item.list_name || `List #${item.list_id}`));
      const estTxt = Number(item.estimated_seconds_per_title || 0) > 0 ? `~${formatCompactDurationSec(item.estimated_seconds_per_title)}` : "—";
      const lastJobTxt = Number(item.last_job_duration_seconds || 0) > 0 ? ` · ${t("automateTimingLastJob", { dur: formatCompactDurationSec(item.last_job_duration_seconds) })}` : "";
      return `
        <tr>
          <td><strong>${escapeHtml(listTitle)}</strong></td>
          <td><span class="badge ${(item.active || isConnectedBadge) ? "automate-active" : ""}">${escapeHtml(stLbl)}</span></td>
          <td>${escapeHtml(estTxt + lastJobTxt)}</td>
          <td>${Number(lw.ordered_count || 0).toLocaleString(currentLang)}</td>
          <td>${Number(lw.delivered_count || 0).toLocaleString(currentLang)}</td>
          <td>${Number(lw.watched_count || 0).toLocaleString(currentLang)}</td>
          <td>${Number(lw.deleted_watched_count || 0).toLocaleString(currentLang)}</td>
          <td>${escapeHtml(freedTxt)}</td>
          <td>${Number(lw.fillup_count || 0).toLocaleString(currentLang)}</td>
          <td>${Number(lw.skipped_count || 0).toLocaleString(currentLang)}</td>
        </tr>
      `;
    }).join("");
    tableContent = `
      <div class="stats-table-card">
        <div class="stats-table-head">${escapeHtml(t("statsPerListTitle"))}</div>
        <div class="stats-table-wrap">
          <table class="stats-table">
            <thead>
              <tr>
                <th>${escapeHtml(t("statsColList"))}</th>
                <th>${escapeHtml(t("statsColStatus"))}</th>
                <th>${escapeHtml(t("statsColAvgTiming"))}</th>
                <th>${escapeHtml(t("statsColOrdered"))}</th>
                <th>${escapeHtml(t("statsColDelivered"))}</th>
                <th>${escapeHtml(t("statsColWatched"))}</th>
                <th>${escapeHtml(t("statsColDeleted"))}</th>
                <th>${escapeHtml(t("statsColFreed"))}</th>
                <th>${escapeHtml(t("statsColFillUp"))}</th>
                <th>${escapeHtml(t("statsColSkipped"))}</th>
              </tr>
            </thead>
            <tbody>${rowsHtml}</tbody>
          </table>
        </div>
      </div>
    `;
  }

  const recentEvents = Array.isArray(stats.recent_events) ? stats.recent_events.slice(0, 25) : [];
  const eventsFeedHtml = `
    <div class="stats-table-card stats-events-card">
      <div class="stats-table-head">${escapeHtml(t("statsRecentEventsTitle"))}</div>
      <div class="stats-table-wrap">
        ${renderLedgerEventsTableHTML(recentEvents, { emptyKey: "statsRecentEventsEmpty", showModuleBadge: true })}
      </div>
    </div>
  `;

  bodyEl.innerHTML = kpiCardsHtml + timingBannerHtml + tableContent + eventsFeedHtml;
}


