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


const CORE_LOG_MODULES = ["SYNC", "AUTOMATE", "SABNZBD", "TELEGRAM", "NEXUS_TALK", "BACKUP", "EVENT", "CREDENTIALS", "SONARR", "RADARR", "TMDB", "POSTER", "CONFIG"];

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
        </div>
        <div class="log-msg">${escapeHtml(e.message)}${e.details ? `<span class="log-det">${escapeHtml(e.details)}</span>` : ""}${metaLine}</div>
      </div>
    `;
  }).join("");
}

function clearLogs() {
  openConfirmClearLogs();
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
      return `${e.timestamp} [${e.level}] [${mod}]${runPart}${stepPart}${durPart} ${e.message}${e.details ? " | " + e.details : ""}`;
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
  const dt = getEffectiveDateTimeSettings();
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

async function onDateTimeInputChange() {
  const dtPayload = readDateTimeSettingsFromUI();
  state.date_time_settings = dtPayload;
  renderDateTimePreview();
  try {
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
    }
    renderDateTimePreview();
    refreshAllVisibleTimestamps();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function refreshAllVisibleTimestamps() {
  renderKPIs();
  renderPersonalOverview();
  renderSchedulerPanel();
  renderStatusPanel();
  populateQuietHoursDropdowns();
  renderAutomateToolbarStatusBadges();
  renderAutomateLastRunSummary();
  if (activeAutomateSubTab === "overview" && typeof renderAutomateOverviewForecast === "function") renderAutomateOverviewForecast();
  if (activeAutomateSubTab === "jobs" && typeof renderAutomateJobsTab === "function") renderAutomateJobsTab();
  if (activeAutomateSubTab === "history") renderAutomateHistoryTab();
  if (activeMasterTab === "nexustalk" && activeNexusTalkSubTab === "history" && typeof renderNexusTalkHistoryTab === "function") renderNexusTalkHistoryTab();
  if (activeMasterTab === "statistics" && typeof renderStatisticsPanel === "function") renderStatisticsPanel(false);
}

function applyMasterSettingsTranslations() {
  setTextById("masterTabGeneral", t("masterTabGeneral"));
  setTextById("masterTabInterface", t("masterTabInterface"));
  setTextById("masterTabProviders", t("masterTabProviders"));
  setTextById("masterTabNexusList", t("masterTabNexusList"));
  setTextById("masterTabAutomate", t("masterTabAutomate"));
  setTextById("masterTabNexusTalk", t("masterTabNexusTalk"));
  setTextById("masterTabPoster", t("masterTabPoster"));
  setTextById("masterTabStatistics", t("masterTabStatistics"));
  setTextById("masterTabLogs", t("masterTabLogs"));
  setTextById("masterTabGithub", t("masterTabGithub"));
  setTextById("masterTabWhatsNew", t("masterTabWhatsNew"));
  setTextById("masterTabAbout", t("masterTabAbout"));

  setTextById("generalPanelTitle", t("generalPanelTitle"));
  setTextById("generalPanelSub", t("generalPanelSub"));
  setTextById("generalSubTabOverview", t("automateSubTabOverview"));
  setTextById("generalSubTabBackup", t("generalSubTabBackup"));
  setTextById("generalOverviewStubTitle", t("generalOverviewStubTitle"));
  setTextById("generalOverviewStubDesc", t("generalOverviewStubDesc"));
  setTextById("backupCardTitle", t("backupCardTitle"));
  setTextById("backupRetentionBadge", t("backupRetentionBadge"));
  setTextById("backupCardDesc", t("backupCardDesc"));
  setTextById("btnBackupNow", t("backupNowBtn"));

  setTextById("nexusListPanelTitle", t("masterTabNexusList"));
  setTextById("nexusListPanelSub", t("nexusListPanelSub"));
  setTextById("nlSubTabOverview", t("automateSubTabOverview"));
  setTextById("nlSubTabMdblist", t("providerTabMdblist"));
  setTextById("generalSyncActiveTitle", t("generalSyncActiveTitle"));
  setTextById("generalSyncActiveDesc", t("generalSyncActiveDesc"));
  setTextById("btnSyncAll", t("generalSyncNowBtn"));
  setTextById("generalRefreshMdblistTitle", t("generalRefreshMdblistTitle"));
  setTextById("generalRefreshMdblistDesc", t("generalRefreshMdblistDesc"));
  setTextById("btnRefresh", t("refresh"));
  setTextById("lblAutoEvent", t("generalAutoSyncTitle"));
  setTextById("generalAutoEventDesc", t("generalAutoSyncDesc"));

  setTextById("interfacePanelTitle", t("interfacePanelTitle"));
  setTextById("interfacePanelSub", t("interfacePanelSub"));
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
  setTextById("tmdbMotionCardTitle", t("tmdbMotionCardTitle"));
  setTextById("tmdbMotionCardDesc", t("tmdbMotionCardDesc"));
  setTextById("interfaceTmdbRequiredBadge", t("tmdbRequiredBadge"));

  setTextById("providersPanelTitle", t("providersPanelTitle"));
  setTextById("providersPanelSub", t("providersPanelSub"));
  setTextById("providerSubTabStatus", t("masterTabStatus"));
  setTextById("providerSubTabTelegram", t("providerTabTelegram"));
  setTextById("providerSubTabTmdb", t("providerTabTmdb"));
  setTextById("providerSubTabMdblist", t("providerTabMdblist"));
  setTextById("providerSubTabSabnzbd", "SABnzbd");
  setTextById("providerSubTabRadarr", "Radarr");
  setTextById("providerSubTabSonarr", "Sonarr");
  setTextById("sabnzbdCardTitle", "SABnzbd");
  setTextById("sabnzbdCardSub", t("arrSabnzbdSub"));
  setTextById("lblSabnzbdEnabled", t("arrEnabledLbl"));
  setTextById("lblSabnzbdUrl", t("arrUrlLbl"));
  setTextById("lblSabnzbdInsecureSsl", t("arrInsecureSslLbl"));
  setTextById("lblSabnzbdApiKey", t("arrApiKeyLbl"));
  setTextById("btnSabnzbdClearKey", t("arrClearKeyBtn"));
  setTextById("btnSabnzbdTest", t("arrTestConnBtn"));
  setTextById("tgPanelTitle", t("tgPanelTitle"));
  setTextById("tgPanelSub", t("tgPanelSub"));
  setTextById("tgGuideTitle", t("tgGuideTitle"));
  const tgGuideDesc = document.getElementById("tgGuideDesc");
  if (tgGuideDesc) tgGuideDesc.innerHTML = t("tgGuideDesc");
  setTextById("tgOpenBotFatherLink", `${t("tgOpenBotFatherBtn")} ↗`);
  setTextById("btnTgCopyNewbot", t("tgCopyNewbotBtn"));
  setTextById("btnTgCopyUserpic", t("tgCopyUserpicBtn"));
  setTextById("btnTgDownloadLogo", t("tgDownloadLogoBtn"));
  setTextById("tgTokenTitle", t("tgTokenTitle"));
  setTextById("tgTokenDesc", t("tgTokenDesc"));
  setTextById("btnTgConnect", t("tgConnectBtn"));
  setTextById("btnTgDisconnect", t("tgDisconnectBtn"));
  setTextById("tgBotIdentityNote", t("tgBotIdentityNote"));
  setTextById("tgPairTitle", t("tgPairTitle"));
  const tgPairDesc = document.getElementById("tgPairDesc");
  if (tgPairDesc) tgPairDesc.innerHTML = t("tgPairDesc");
  setTextById("tgGroupPairSummary", t("tgGroupPairSummary"));
  const tgGroupPairDesc = document.getElementById("tgGroupPairDesc");
  if (tgGroupPairDesc) tgGroupPairDesc.innerHTML = t("tgGroupPairDesc");
  setTextById("tgPairCodeLbl", t("tgPairCodeLbl"));
  setTextById("btnTgNewPairCode", t("tgNewCodeBtn"));
  setTextById("tgDeepLinkBtn", `${t("tgOpenInTelegramBtn")} ↗`);
  setTextById("btnTgSendTest", t("tgSendTestBtn"));
  const tgVerifyHint = document.getElementById("tgVerifyHint");
  if (tgVerifyHint) tgVerifyHint.innerHTML = t("tgVerifyHint");
  setTextById("tgPairedChatsTitle", t("tgPairedChatsTitle"));

  setTextById("nexusTalkPanelTitle", t("ntPanelTitle"));
  setTextById("nexusTalkPanelSub", t("ntPanelSub"));
  setTextById("ntSubTabPresets", t("ntTabPresets"));
  setTextById("ntSubTabNotifications", t("ntTabNotifications"));
  setTextById("ntSubTabProviders", t("ntTabProviders"));
  setTextById("ntSubTabHistory", t("automateSubTabHistory"));
  setTextById("ntHistFilterAll", t("automateHistFilterAll"));
  setTextById("ntHistFilterOrders", t("ntHistFilterOrders"));
  setTextById("ntHistFilterDeliveries", t("ntHistFilterDeliveries"));
  setTextById("ntHistFilterKeepDelete", t("ntHistFilterKeepDelete"));
  setTextById("ntHistFilterCommands", t("ntHistFilterCommands"));
  setTextById("btnNtRefreshHistory", t("automateRefreshBtn"));
  setTextById("ntPresetsTitle", t("ntPresetsTitle"));
  const ntPresetsSub = document.getElementById("ntPresetsSub");
  if (ntPresetsSub) ntPresetsSub.innerHTML = t("ntPresetsSub");
  setTextById("lblNtPresetName", t("ntPresetNameLbl"));
  setTextById("lblNtPresetRoot", t("ntPresetRootLbl"));
  setTextById("lblNtPresetMode", t("ntPresetModeLbl"));
  setTextById("ntPresetModeExisting", t("ntModeExistingBtn"));
  setTextById("ntPresetModeCustom", t("ntModeCustomBtn"));
  setTextById("lblNtExistingProfile", t("ntExistingProfileLbl"));
  setTextById("lblNtCustomMin", t("radarrProfileMinLbl"));
  setTextById("lblNtCustomMax", t("radarrProfileMaxLbl"));
  setTextById("lblNtCopyFrom", t("radarrProfileCopyFromLbl"));
  setTextById("lblNtAllowUpgrades", t("radarrProfileAllowUpgradesLbl"));
  setTextById("btnNtSavePreset", t("ntSavePresetBtn"));
  setTextById("btnNtCancelPreset", t("ntCancelEditBtn"));
  setTextById("lblNtJustDownloadDefault", t("ntJustDownloadDefaultLbl"));
  const ntJdHint = document.getElementById("ntJustDownloadDefaultHint");
  if (ntJdHint) ntJdHint.innerHTML = t("ntJustDownloadDefaultHint");
  setTextById("ntNotifyTitle", t("ntNotifyTitle"));
  setTextById("ntNotifySub", t("ntNotifySub"));
  setTextById("lblNtNotifyNew", t("ntNotifyNewLbl"));
  setTextById("lblNtNotifyFailed", t("ntNotifyFailedLbl"));
  setTextById("lblNtNotifyDelWarn", t("ntNotifyDelWarnLbl"));
  setTextById("lblNtNotifyDaily", t("ntNotifyDailyLbl"));
  setTextById("lblNtRespectQuiet", t("ntRespectQuietLbl"));
  setTextById("lblNtSilentStatus", t("ntSilentStatusLbl"));
  setTextById("lblNtSilentAll", t("ntSilentAllLbl"));
  setTextById("ntProvidersTitle", t("ntProvidersTitle"));
  setTextById("ntProvidersSub", t("ntProvidersSub"));
  setTextById("mdblistPanelTitle", t("mdblistPanelTitle"));
  setTextById("mdblistPanelSub", t("mdblistPanelSub"));
  setTextById("mdblistAccountTitle", t("mdblistAccountTitle"));
  setTextById("mdblistAccountNote", t("mdblistAccountNote"));
  setTextById("lblMdblistOpenInBrowserTitle", t("mdblistOpenInBrowserTitle"));
  setTextById("lblMdblistOpenInBrowserDesc", t("mdblistOpenInBrowserDesc"));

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
  setTextById("automateSubTabOverview", t("automateSubTabOverview"));
  setTextById("automateSubTabJobs", t("automateSubTabJobs"));
  setTextById("automateSubTabLists", t("automateSubTabLists"));
  setTextById("automateSubTabConfig", t("automateSubTabConfig"));
  setTextById("automateSubTabHistory", t("automateSubTabHistory"));
  setTextById("radarrConfigCardTitle", t("radarrConfigCardTitle"));
  setTextById("radarrConfigCardSub", t("radarrConfigCardSub"));
  setTextById("sonarrConfigCardTitle", t("sonarrConfigCardTitle"));
  setTextById("sonarrConfigCardSub", t("sonarrConfigCardSub"));
  setTextById("sonarrConfigBetaBadge", t("sonarrConfigBetaBadge"));
  setTextById("sabnzbdConfigCardTitle", t("sabnzbdConfigCardTitle"));
  setTextById("sabnzbdConfigCardSub", t("sabnzbdConfigCardSub"));
  setTextById("lblThreeTierPriority", t("sabnzbdThreeTierLbl"));
  setTextById("sabnzbdTierTooltip", t("sabnzbdThreeTierTooltip"));
  setTextById("automateJobsCompletedTitle", t("automateJobsCompletedTitle"));
  setTextById("automateJobsQuarantineTitle", t("automateJobsQuarantineTitle"));
  setTextById("overviewCapacityTitle", t("overviewCapacityTitle"));
  setTextById("overviewCapacitySub", t("overviewCapacitySub"));
  setTextById("btnCapPresetLight", t("overviewPresetLight"));
  setTextById("btnCapPresetBalanced", t("overviewPresetBalanced"));
  setTextById("btnCapPresetRelaxed", t("overviewPresetRelaxed"));
  setTextById("btnCapPresetFull", t("overviewPresetFull"));
  setTextById("lblOverviewGlobalLimit", t("overviewGlobalLimitLbl"));
  setTextById("lblOverviewMinDisk", t("automateMinDiskLbl"));
  setTextById("overviewLifecycleTitle", t("overviewLifecycleTitle"));
  setTextById("automateJobsQueueTitle", t("automateJobsQueueTitle"));
  setTextById("automateJobsQueueSub", t("automateJobsQueueSub"));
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
  setTextById("btnRadarrTest", t("arrTestConnBtn"));
  setTextById("radarrProfileBuilderTitle", t("radarrProfileBuilderTitle"));
  setTextById("radarrProfileBuilderSub", t("radarrProfileBuilderSub"));
  setTextById("lblRadarrProfileMin", t("radarrProfileMinLbl"));
  setTextById("lblRadarrProfileMax", t("radarrProfileMaxLbl"));
  setTextById("lblRadarrProfileCopyFrom", t("radarrProfileCopyFromLbl"));
  setTextById("lblRadarrProfileAllowUpgrades", t("radarrProfileAllowUpgradesLbl"));
  setTextById("lblRadarrProfileSetDefault", t("radarrProfileSetDefaultLbl"));
  setTextById("btnBuildRadarrProfile", t("radarrProfileBuildBtn"));

  setTextById("sonarrCardTitle", t("arrSonarrTitle"));
  setTextById("sonarrCardSub", t("arrSonarrSub"));
  setTextById("lblSonarrEnabled", t("arrEnabledLbl"));
  setTextById("lblSonarrUrl", t("arrUrlLbl"));
  setTextById("lblSonarrInsecureSsl", t("arrInsecureSslLbl"));
  setTextById("lblSonarrApiKey", t("arrApiKeyLbl"));
  setTextById("btnSonarrClearKey", t("arrClearKeyBtn"));
  setTextById("lblSonarrProfile", t("arrDefaultProfileLbl"));
  setTextById("lblSonarrRoot", t("arrDefaultRootLbl"));
  setTextById("btnSonarrTest", t("arrTestConnBtn"));

  setTextById("quietHoursCardTitle", t("automateQuietCardTitle"));
  setTextById("quietHoursCardSub", t("automateQuietCardSub"));
  setTextById("quietHoursInfoTooltip", t("automateQuietInfoTooltip"));
  const qInfoBtn = document.getElementById("quietHoursInfoBtn");
  if (qInfoBtn) qInfoBtn.setAttribute("aria-label", t("automateQuietCardTitle"));
  setTextById("lblQuietHoursEnabled", t("automateQuietEnabledLbl"));
  setTextById("lblQuietHoursStart", t("automateQuietStartLbl"));
  setTextById("lblQuietHoursDuration", t("automateQuietDurationLbl"));
  if (typeof populateQuietHoursDropdowns === "function") populateQuietHoursDropdowns();

  setTextById("watchedCardSub", t("automateWatchedSub"));
  setTextById("lblWatchedMode", t("automateWatchedModeLbl"));
  setTextById("lblWatchedProfile", t("automateWatchedProfileLbl"));
  setTextById("btnRefreshSiloProfiles", t("automateRefreshProfilesBtn"));
  setTextById("lblWatchedGrace", t("automateWatchedGraceLbl"));

  setTextById("keepExpireCardTitle", t("automateKeepExpireTitle"));
  setTextById("keepExpireCardSub", t("automateKeepExpireSub"));
  setTextById("lblKeepMinDays", t("automateKeepMinDaysLbl"));
  setTextById("lblExpireUnwatchedDays", t("automateExpireUnwatchedDaysLbl"));
  const keNote = document.getElementById("keepExpireNote");
  if (keNote) keNote.innerHTML = t("automateKeepExpireNote");
  if (typeof populateKeepExpireSelects === "function") populateKeepExpireSelects();

  setTextById("histFilterAll", t("automateHistFilterAll"));
  setTextById("histFilterJobs", t("automateHistFilterJobs"));
  setTextById("histFilterDownloads", t("automateHistFilterDownloads"));
  setTextById("histFilterCleanup", t("automateHistFilterCleanup"));
  setTextById("histFilterSystem", t("automateHistFilterSystem"));
  setTextById("btnRefreshHistory", t("automateRefreshBtn"));

  setTextById("candidatePreviewTitle", t("automatePreviewTitle"));

  setTextById("statisticsPanelTitle", t("masterTabStatistics"));
  setTextById("statisticsPanelSub", t("statisticsPanelSub"));
  setTextById("schedulerTakeoverText", t("schedulerTakeoverBanner"));
  setTextById("schedulerCardTitle", t("schedulerCardTitle"));
  setTextById("schedulerCardDesc", t("schedulerCardDesc"));
  setTextById("lblSchedulerInterval", t("schedulerIntervalLbl"));
  setTextById("lblSchedulerNextRun", t("schedulerNextRunLbl"));
  setTextById("lblSchedulerLastRun", t("schedulerLastRunLbl"));
  setTextById("btnSchedulerSyncNow", t("schedulerSyncNowBtn"));
  setTextById("btnExportAudit24h", t("statsExportAudit24h"));
  setTextById("btnExportAudit48h", t("statsExportAudit48h"));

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
  populateMDBListSettingsUI();
  if (typeof populateTelegramSettingsUI === "function") populateTelegramSettingsUI();
  if (typeof renderNexusTalkPanel === "function") renderNexusTalkPanel();
  renderStatusPanel();
  if (typeof applyAutomateSetupTranslations === "function") applyAutomateSetupTranslations();
}

function switchProviderSubTab(tab) {
  const buttons = Array.from(document.querySelectorAll("#providersSubNav [data-provider-tab]"));
  const validTabs = buttons.map(b => b.getAttribute("data-provider-tab")).filter(Boolean);
  const next = validTabs.includes(tab) ? tab : (validTabs[0] || "status");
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
  if (next === "status") {
    if (typeof stopTelegramVerifyPoller === "function") stopTelegramVerifyPoller();
    renderStatusPanel();
  } else if (next === "telegram") {
    if (typeof populateTelegramSettingsUI === "function") populateTelegramSettingsUI();
  } else {
    if (typeof stopTelegramVerifyPoller === "function") stopTelegramVerifyPoller();
    if (next === "tmdb") {
      populateTMDBSettingsUI();
    } else if (next === "mdblist") {
      populateMDBListSettingsUI();
    } else if (next === "sabnzbd") {
      if (typeof populateSabnzbdConfigUI === "function") populateSabnzbdConfigUI();
    } else if (next === "radarr" || next === "sonarr") {
      if (typeof populateArrConfigUI === "function") populateArrConfigUI();
      if (typeof autoResolveArrConfigProbes === "function") autoResolveArrConfigProbes();
    }
  }
}

let backupsListCache = [];
let backupsLoadInFlight = false;

function formatBackupSizeBytes(bytes) {
  const n = Number(bytes || 0);
  if (!Number.isFinite(n) || n <= 0) return "0 B";
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

function renderBackupsTable(list) {
  const wrap = document.getElementById("backupsTableWrap");
  if (!wrap) return;
  const rows = Array.isArray(list) ? list : [];
  if (rows.length === 0) {
    wrap.innerHTML = `<div class="muted-empty-inline">${escapeHtml(t("backupEmptyState"))}</div>`;
    return;
  }
  wrap.innerHTML = `
    <div class="backup-table-scroll">
      <table class="backup-table">
        <thead>
          <tr>
            <th>${escapeHtml(t("backupColDate"))}</th>
            <th>${escapeHtml(t("backupColTrigger"))}</th>
            <th>${escapeHtml(t("backupColSize"))}</th>
            <th>${escapeHtml(t("backupColAction"))}</th>
          </tr>
        </thead>
        <tbody>
          ${rows.map(b => `
            <tr>
              <td>${escapeHtml(b.created_at ? formatDateTime(b.created_at) : (b.file || "—"))}</td>
              <td><span class="badge">${escapeHtml(b.trigger_label || b.trigger || "Manual")}</span></td>
              <td>${escapeHtml(formatBackupSizeBytes(b.size_bytes))}</td>
              <td class="backup-action-cell">
                <button type="button" class="sm" onclick="downloadBackupArchive('${escapeHtml(b.file || "")}')">${escapeHtml(t("backupDownloadBtn"))}</button>
              </td>
            </tr>
          `).join("")}
        </tbody>
      </table>
    </div>
  `;
}

async function loadBackupsUI(showLoading = true) {
  const wrap = document.getElementById("backupsTableWrap");
  if (!wrap) return;
  if (showLoading && backupsListCache.length === 0) {
    wrap.innerHTML = `<div class="muted-empty-inline">${spinnerHTML()} ${escapeHtml(t("backupLoading"))}</div>`;
  }
  if (backupsLoadInFlight) return;
  backupsLoadInFlight = true;
  try {
    const res = await apiFetch("api/backups?_t=" + Date.now());
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    backupsListCache = Array.isArray(data?.backups) ? data.backups : [];
    renderBackupsTable(backupsListCache);
  } catch (e) {
    if (backupsListCache.length === 0) {
      wrap.innerHTML = `<div class="muted-empty-inline">${escapeHtml(e.message || t("requestFailed"))}</div>`;
    }
  } finally {
    backupsLoadInFlight = false;
  }
}

async function createBackupNowUI() {
  const btn = document.getElementById("btnBackupNow");
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/backups/now", { method: "POST" });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (Array.isArray(data?.backups)) {
      backupsListCache = data.backups;
      renderBackupsTable(backupsListCache);
    } else {
      await loadBackupsUI(false);
    }
    showSavedPill("masterSavedPill");
    setActionStatus(`✓ ${t("backupCreatedToast")}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function downloadBackupArchive(file) {
  const fname = String(file || "").trim();
  if (!fname) return;
  const url = resolvePluginPath(`api/backups/download?file=${encodeURIComponent(fname)}`);
  const a = document.createElement("a");
  a.href = url;
  a.download = fname;
  document.body.appendChild(a);
  a.click();
  if (a.remove) a.remove();
}

function switchGeneralSubTab(tab) {
  const buttons = Array.from(document.querySelectorAll("#generalSubNav [data-general-tab]"));
  const validTabs = buttons.map(b => b.getAttribute("data-general-tab")).filter(Boolean);
  const next = validTabs.includes(tab) ? tab : (validTabs[0] || "overview");
  activeGeneralSubTab = next;
  for (const btn of buttons) {
    const isAct = btn.getAttribute("data-general-tab") === next;
    btn.classList.toggle("active", isAct);
    btn.setAttribute("aria-selected", String(isAct));
  }
  const panes = Array.from(document.querySelectorAll("#masterPanelGeneral [data-general-pane]"));
  for (const pane of panes) {
    const isAct = pane.getAttribute("data-general-pane") === next;
    pane.classList.toggle("hidden", !isAct);
  }
  if (next === "backup") {
    loadBackupsUI(true);
  }
}

function switchNexusListSubTab(tab) {
  const buttons = Array.from(document.querySelectorAll("#nexusListSubNav [data-nl-tab]"));
  const validTabs = buttons.map(b => b.getAttribute("data-nl-tab")).filter(Boolean);
  const next = validTabs.includes(tab) ? tab : (validTabs[0] || "overview");
  activeNexusListSubTab = next;
  for (const btn of buttons) {
    const isAct = btn.getAttribute("data-nl-tab") === next;
    btn.classList.toggle("active", isAct);
    btn.setAttribute("aria-selected", String(isAct));
  }
  const panes = Array.from(document.querySelectorAll("#masterPanelNexusList [data-nl-pane]"));
  for (const pane of panes) {
    const isAct = pane.getAttribute("data-nl-pane") === next;
    pane.classList.toggle("hidden", !isAct);
  }
  if (next === "overview") {
    renderAutoEventSwitch();
    renderSchedulerPanel();
  } else if (next === "mdblist") {
    populateMDBListSettingsUI();
  }
}

const VALID_MASTER_TABS = ["general", "interface", "providers", "nexuslist", "automate", "nexustalk", "poster", "statistics", "logs", "github", "whatsnew", "about"];

function toggleSettingsMobileNav() {
  const nav = document.getElementById("masterSettingsNav");
  const backdrop = document.getElementById("masterSettingsNavBackdrop");
  const btn = document.getElementById("btnSettingsNavBurger");
  if (!nav) return;
  const open = !nav.classList.contains("open");
  nav.classList.toggle("open", open);
  backdrop?.classList.toggle("open", open);
  if (btn) btn.setAttribute("aria-expanded", String(open));
}

function closeSettingsMobileNav() {
  const nav = document.getElementById("masterSettingsNav");
  const backdrop = document.getElementById("masterSettingsNavBackdrop");
  const btn = document.getElementById("btnSettingsNavBurger");
  nav?.classList.remove("open");
  backdrop?.classList.remove("open");
  if (btn) btn.setAttribute("aria-expanded", "false");
}

function normalizeMasterTab(tab) {
  if (tab === "datetime" || tab === "uilanguage") return "interface";
  if (tab === "tmdb" || tab === "status" || tab === "sabnzbd" || tab === "radarr" || tab === "sonarr") return "providers";
  if (tab === "scheduler" || tab === "nexussync") return "nexuslist";
  return VALID_MASTER_TABS.includes(tab) ? tab : null;
}

function switchMasterTab(tab) {
  closeSettingsMobileNav();
  if (tab === "status" || tab === "tmdb" || tab === "sabnzbd" || tab === "radarr" || tab === "sonarr") {
    activeProviderSubTab = tab;
  }

  const valid = normalizeMasterTab(tab) || "general";
  activeMasterTab = valid;
  try {
    localStorage.setItem(LAST_SETTINGS_TAB_KEY, valid);
  } catch (_) {}
  closeEmojiPickerPopover();

  const tabMap = {
    general: ["masterTabGeneral", "masterPanelGeneral"],
    interface: ["masterTabInterface", "masterPanelInterface"],
    providers: ["masterTabProviders", "masterPanelProviders"],
    nexuslist: ["masterTabNexusList", "masterPanelNexusList"],
    automate: ["masterTabAutomate", "masterPanelAutomate"],
    nexustalk: ["masterTabNexusTalk", "masterPanelNexusTalk"],
    poster: ["masterTabPoster", "masterPanelPoster"],
    statistics: ["masterTabStatistics", "masterPanelStatistics"],
    logs: ["masterTabLogs", "masterPanelLogs"],
    github: ["masterTabGithub", "masterPanelGithub"],
    whatsnew: ["masterTabWhatsNew", "masterPanelWhatsNew"],
    about: ["masterTabAbout", "masterPanelAbout"]
  };
  for (const [key, [btnId, panelId]] of Object.entries(tabMap)) {
    const isAct = key === valid;
    document.getElementById(btnId)?.classList.toggle("active", isAct);
    document.getElementById(panelId)?.classList.toggle("hidden", !isAct);
  }
  if (valid === "general") {
    renderGeneralPanel();
    switchGeneralSubTab(activeGeneralSubTab);
  }
  if (valid === "interface") {
    populateDateTimeSettingsUI();
    renderUiBackdropControls();
    populateTMDBSettingsUI();
  }
  if (valid === "providers") {
    switchProviderSubTab(activeProviderSubTab);
  } else if (typeof stopTelegramVerifyPoller === "function") {
    stopTelegramVerifyPoller();
  }
  if (valid === "nexuslist") {
    switchNexusListSubTab(activeNexusListSubTab);
  }
  if (valid === "statistics" && typeof renderStatisticsPanel === "function") {
    renderStatisticsPanel(true);
  }
  if (valid === "automate") {
    renderAutomatePanel();
    startAutomateLiveTimers();
  } else {
    stopAutomateLiveTimers();
  }
  if (valid === "nexustalk" && typeof renderNexusTalkPanel === "function") {
    renderNexusTalkPanel();
  }
  if (valid === "logs") {
    renderLogsHeaderDebugSwitch();
    updateLogRunFilterChip();
    loadLogs();
  }
  if (valid === "whatsnew") loadWhatsNewSection();
  if (valid === "github") ensureIssueLogPreviewOpen();
  if (valid === "about") populateAboutPanel();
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
        { id: "sabnzbd", name: "SABnzbd", tier: "required", configured: Boolean(state?.sabnzbd?.enabled && state?.sabnzbd?.url && state?.sabnzbd?.has_api_key), valid: getCredentialStatus("sabnzbd") === "valid", status: getCredentialStatus("sabnzbd") },
        { id: "tmdb", name: "The Movie Database (TMDb)", tier: "optional", configured: Boolean(state.has_tmdb_key), valid: isTMDBValid(), status: getCredentialStatus("tmdb") },
        { id: "telegram", name: "Telegram Bot", tier: "optional", configured: Boolean(state?.telegram?.has_bot_token), valid: getCredentialStatus("telegram") === "valid", status: getCredentialStatus("telegram") },
        { id: "radarr", name: "Radarr", tier: "optional", configured: Boolean(state?.radarr?.url && state?.radarr?.has_api_key), valid: getCredentialStatus("radarr") === "valid", status: getCredentialStatus("radarr") },
        { id: "sonarr", name: "Sonarr", tier: "optional", configured: Boolean(state?.sonarr?.url && state?.sonarr?.has_api_key), valid: getCredentialStatus("sonarr") === "valid", status: getCredentialStatus("sonarr") }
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
  const rawVer = String(state.plugin_version || "1.7.0-beta.2").trim();
  const verTxt = rawVer.startsWith("v") ? rawVer : `v${rawVer}`;
  const badge = document.getElementById("aboutVersionBadge");
  if (badge) badge.textContent = verTxt;
  const wnBadge = document.getElementById("whatsNewVersionBadge");
  if (wnBadge) wnBadge.textContent = verTxt;
  const mdbLink = document.getElementById("aboutMdblistAckLink");
  if (mdbLink) {
    mdbLink.href = formatExternalMDBListHref("https://mdblist.com");
  }
}

function populateMDBListSettingsUI() {
  const openInBrowser = !state || state.open_mdblist_in_browser !== false;
  const sw = document.getElementById("swOpenMdblistInBrowser");
  if (sw) {
    sw.classList.toggle("on", openInBrowser);
    sw.setAttribute("aria-checked", String(openInBrowser));
  }
  const badge = document.getElementById("mdblistOpenInBrowserBadge");
  if (badge) {
    badge.textContent = openInBrowser ? t("mdblistOpenInBrowserOn") : t("mdblistOpenInBrowserOff");
    badge.classList.toggle("ok", openInBrowser);
  }

  const planBadge = document.getElementById("mdblistAccountPlanBadge");
  const quotaEl = document.getElementById("mdblistAccountQuotaNote");
  const prof = state && state.profile;
  const rl = (state && state.rate_limit) || {};
  if (planBadge) {
    planBadge.classList.remove("ok", "warn");
    if (prof && prof.username) {
      const planLabel = prof.plan || (prof.is_supporter ? "Supporter" : "Free");
      planBadge.textContent = `@${prof.username} · ${planLabel}`;
      planBadge.classList.add(isFreeTierAccount() ? "warn" : "ok");
    } else if (state && state.has_mdblist_key) {
      planBadge.textContent = t("tmdbKeyConfigured");
      planBadge.classList.add("ok");
    } else {
      planBadge.textContent = t("tmdbKeyNotConfigured");
    }
  }
  if (quotaEl) {
    if (rl.limit > 0) {
      quotaEl.textContent = `${Number(rl.used || 0).toLocaleString(currentLang)} / ${Number(rl.limit || 0).toLocaleString(currentLang)} (${Number(rl.remaining || 0).toLocaleString(currentLang)} ${t("remaining")})`;
    } else {
      quotaEl.textContent = "";
    }
  }
}

async function toggleOpenMDBListInBrowser() {
  const prev = !state || state.open_mdblist_in_browser !== false;
  const next = !prev;
  state.open_mdblist_in_browser = next;
  populateMDBListSettingsUI();
  renderPersonalOverview();
  render();
  populateAboutPanel();
  try {
    const res = await apiFetch("api/settings", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ open_mdblist_in_browser: next })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    const data = await res.json();
    if (typeof data.open_mdblist_in_browser === "boolean") {
      state.open_mdblist_in_browser = data.open_mdblist_in_browser;
    }
    populateMDBListSettingsUI();
    renderPersonalOverview();
    render();
    populateAboutPanel();
    showSavedPill("masterSavedPill");
  } catch (e) {
    state.open_mdblist_in_browser = prev;
    populateMDBListSettingsUI();
    renderPersonalOverview();
    render();
    populateAboutPanel();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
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
  document.getElementById("interfaceTmdbCard")?.classList.toggle("tmdb-section-disabled", !hasKey);
  const reqBadgeEl = document.getElementById("interfaceTmdbRequiredBadge");
  if (reqBadgeEl) {
    reqBadgeEl.textContent = t("tmdbRequiredBadge");
    reqBadgeEl.classList.toggle("hidden", hasKey);
  }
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
  const count = Array.isArray(state.hero_backdrops) ? state.hero_backdrops.length : 0;
  if (poolEl) {
    poolEl.textContent = count > 0
      ? t("tmdbPoolCount", { count })
      : t("tmdbPoolEmpty");
  }
}

let tmdbAutoSaveTimer = null;

async function persistTMDBSettings(payload) {
  try {
    const tRes = await apiFetch("api/tmdb/settings", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    });
    if (!tRes.ok) {
      setActionStatus(await tRes.text(), "err", false);
      return;
    }
    const tData = await tRes.json();
    if (tData && tData.tmdb_settings) state.tmdb_settings = tData.tmdb_settings;
    applyLiveHeroMotionConfig();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function onTMDBSettingsInput() {
  const cur = getEffectiveTMDBSettings();
  const intVal = Number(document.getElementById("tmdbSlideIntervalInput")?.value ?? cur.slide_interval_sec);
  const fadeVal = Number(document.getElementById("tmdbFadeDurationInput")?.value ?? cur.fade_duration_sec);
  const next = {
    slide_interval_sec: Math.max(5, Math.min(30, Math.round(intVal))),
    fade_duration_sec: Math.max(1, Math.min(10, Math.round(fadeVal))),
    ken_burns_mode: cur.ken_burns_mode
  };
  state.tmdb_settings = next;
  setTextById("tmdbSlideIntervalVal", `${next.slide_interval_sec}s`);
  setTextById("tmdbFadeDurationVal", `${next.fade_duration_sec}s`);
  applyLiveHeroMotionConfig();
  if (tmdbAutoSaveTimer) clearTimeout(tmdbAutoSaveTimer);
  tmdbAutoSaveTimer = setTimeout(() => {
    tmdbAutoSaveTimer = null;
    persistTMDBSettings(next);
  }, 400);
}

function setTMDBKenBurnsMode(mode) {
  const cur = getEffectiveTMDBSettings();
  const nextKb = ["zoom_out", "zoom_in", "off"].includes(mode) ? mode : "zoom_out";
  const next = {
    slide_interval_sec: cur.slide_interval_sec,
    fade_duration_sec: cur.fade_duration_sec,
    ken_burns_mode: nextKb
  };
  state.tmdb_settings = next;
  populateTMDBSettingsUI();
  applyLiveHeroMotionConfig();
  if (tmdbAutoSaveTimer) {
    clearTimeout(tmdbAutoSaveTimer);
    tmdbAutoSaveTimer = null;
  }
  persistTMDBSettings(next);
}

function resetTMDBDefaults() {
  const next = { slide_interval_sec: 15, fade_duration_sec: 5, ken_burns_mode: "zoom_out" };
  state.tmdb_settings = next;
  populateTMDBSettingsUI();
  applyLiveHeroMotionConfig();
  if (tmdbAutoSaveTimer) {
    clearTimeout(tmdbAutoSaveTimer);
    tmdbAutoSaveTimer = null;
  }
  persistTMDBSettings(next);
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

function syncModalOpenBodyClass() {
  const m1 = document.getElementById("masterSettingsModal")?.classList.contains("open");
  const m2 = document.getElementById("posterModal")?.classList.contains("open");
  const m3 = document.getElementById("automateListSetupModal")?.classList.contains("open");
  const m4 = document.getElementById("freeTierSettingsModal")?.classList.contains("open");
  document.body.classList.toggle("modal-open", Boolean(m1 || m2 || m3 || m4));
}

function openMasterSettingsModal(initialTab = null, initialSubTab = null) {
  if (isFreeTierAccount()) {
    openFreeTierSettingsModal();
    return;
  }
  if (initialTab === "general" && initialSubTab) {
    activeGeneralSubTab = initialSubTab;
  } else if (initialTab === "nexuslist" && initialSubTab) {
    activeNexusListSubTab = initialSubTab;
  } else if (initialTab === "providers" && initialSubTab) {
    activeProviderSubTab = initialSubTab;
  } else if (initialTab === "automate" && initialSubTab) {
    activeAutomateSubTab = initialSubTab;
  } else if (initialTab === "nexustalk" && initialSubTab) {
    activeNexusTalkSubTab = initialSubTab;
  }
  let targetTab = initialTab;
  if (!targetTab) {
    let savedTab = null;
    try {
      savedTab = localStorage.getItem(LAST_SETTINGS_TAB_KEY);
    } catch (_) {}
    targetTab = normalizeMasterTab(savedTab) || "general";
  }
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
  closeEmojiPickerPopover();
  safeUiCall("applyPosterStudioTranslations", () => applyPosterStudioTranslations());
  safeUiCall("applyMasterSettingsTranslations", () => applyMasterSettingsTranslations());

  const elEn = document.getElementById("masterPosterEnabledDefault");
  if (elEn) elEn.checked = ms.enabled_by_default !== false;

  safeUiCall("initMasterStudioState", () => {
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
  });

  safeUiCall("switchMasterTab", () => switchMasterTab(targetTab));
  document.getElementById("masterSettingsModal")?.classList.add("open");
  syncModalOpenBodyClass();
  safeUiCall("refreshStudioPreview", () => refreshStudioPreview("master", true));
  safeUiCall("loadArtworkStrip", () => loadArtworkStrip("master", 0, false));
  if (!posterCatalog.loaded) {
    ensurePosterCatalogLoaded().then(() => {
      const m = document.getElementById("masterSettingsModal");
      if (!m || !m.classList.contains("open")) return;
      const curCfg = readStudioConfigFromControls("master");
      populatePosterFontSelect(document.getElementById("masterFontSelect"), curCfg.font_family);
      populatePosterTemplateSelect(document.getElementById("masterTemplateSelect"), studioCtx.master.currentTemplateId, "master");
      refreshStudioPreview("master", true);
    });
  }
}

function closeMasterSettingsModal() {
  flushStudioAutoSaveOnClose("master");
  if (tmdbAutoSaveTimer) {
    clearTimeout(tmdbAutoSaveTimer);
    tmdbAutoSaveTimer = null;
    persistTMDBSettings(getEffectiveTMDBSettings());
  }
  stopAutomateLiveTimers();
  if (typeof stopTelegramVerifyPoller === "function") stopTelegramVerifyPoller();
  closeEmojiPickerPopover();
  closeArtworkSearchPopover("master");
  const modal = document.getElementById("masterSettingsModal");
  if (modal) modal.classList.remove("open");
  syncModalOpenBodyClass();
  if (studioCtx.master.timer) {
    clearTimeout(studioCtx.master.timer);
    studioCtx.master.timer = null;
  }
}


async function init() {
  // Bind top-right Settings button & modal backdrop dismissal immediately so an isolated error can never lock Settings.
  const masterSettingsBtn = document.getElementById("btnMasterSettings");
  if (masterSettingsBtn) {
    masterSettingsBtn.onclick = () => openMasterSettingsModal();
  }
  const masterModalEl = document.getElementById("masterSettingsModal");
  if (masterModalEl) {
    masterModalEl.onclick = ev => {
      if (ev && ev.target === masterModalEl) closeMasterSettingsModal();
    };
  }

  safeUiCall("initSafariSessionKeepAlive", () => initSafariSessionKeepAlive());
  if (isPluginProxyContext()) {
    try { await getPluginSessionManager().preflight(); } catch (_) {}
  }
  try {
    const [idxRes, enRes] = await Promise.all([apiFetch("locales/index.json"), apiFetch("locales/en.json")]);
    if (idxRes.ok) availableLocales = await idxRes.json();
    if (enRes.ok) {
      const fetchedEn = await enRes.json();
      if (fetchedEn && typeof fetchedEn === "object") {
        baseStrings = { ...baseStrings, ...fetchedEn };
      }
    }
  } catch (_) {}

  const langSel = document.getElementById("langSelect");
  if (langSel) {
    langSel.innerHTML = availableLocales.map(l => `<option value="${escapeHtml(l.tag)}">${escapeHtml(l.name)}</option>`).join("");
  }

  const saved = localStorage.getItem(STORAGE_KEY);
  const browserLang = navigator.language || document.documentElement.getAttribute("data-host-lang") || "en";
  await loadLocaleBundle(saved || browserLang);
  safeUiCall("applyStaticTranslations", () => applyStaticTranslations());
  safeUiCall("renderKPIs", () => renderKPIs());
  safeUiCall("renderTabs", () => renderTabs());
  safeUiCall("renderStatusFilter", () => renderStatusFilter());
  safeUiCall("render", () => render());

  const discoverResEl = document.getElementById("discoverResults");
  if (discoverResEl) {
    discoverResEl.addEventListener("scroll", () => scheduleLazyDiscoverPosters(120), { passive: true });
  }

  document.addEventListener("visibilitychange", () => {
    if (!document.hidden && hasActiveAutomatePollingWork()) {
      pollAutomateStateNow();
    }
  });

  await loadState(true);
  ensurePosterCatalogLoaded().catch(() => {});
  if (!saved && state.host_language && state.host_language !== "en" && state.host_language !== currentLang) {
    await loadLocaleBundle(state.host_language);
    safeUiCall("applyStaticTranslations", () => applyStaticTranslations());
  }
  safeUiCall("renderKPIs", () => renderKPIs());
  safeUiCall("renderTabs", () => renderTabs());
  safeUiCall("renderStatusFilter", () => renderStatusFilter());
  safeUiCall("render", () => render());
}

init();
