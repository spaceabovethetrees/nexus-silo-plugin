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
  if (automateCountdownTimer) {
    clearInterval(automateCountdownTimer);
    automateCountdownTimer = null;
  }
  automateCountdownTimer = setInterval(() => {
    if (!isMasterAutomateTabOpen()) {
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

