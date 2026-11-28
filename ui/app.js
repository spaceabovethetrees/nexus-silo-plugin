const STORAGE_KEY = "mdblist_sync_lang";
const WATCHLIST_LIST_ID = -1;
let availableLocales = [{ tag: "en", name: "English", dir: "ltr" }];
let baseStrings = {};
let activeStrings = {};
let currentLang = "en";
let state = { lists: [], rules: {}, libraries: [], rate_limit: {}, scheduler: {}, job: {}, auto_sync_on_event: true, silo_public_url: "", profile: null, stats: null, achievements: null, watchlist_id: WATCHLIST_LIST_ID };
let activeTab = "all";
let initialActiveOrder = new Set();
let syncingListIds = new Set();
let logEntries = [];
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

async function apiFetch(relPath, opts) {
  const p = window.location.pathname;
  const prefix = p.includes("/plugin-content/") ? (p.endsWith("/") ? p : p + "/") : "";
  const res = await fetch(prefix + relPath, Object.assign({ cache: "no-store" }, opts || {}));
  if (res.status === 401) {
    setActionStatus(t("sessionExpired"), "err", true);
    const base = getSiloOrigin();
    setTimeout(() => {
      window.location.href = base ? `${base}/admin/plugins` : "/admin/plugins";
    }, 900);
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

function formatClock(isoStr) {
  if (!isoStr) return "";
  const d = new Date(isoStr);
  if (isNaN(d.getTime())) return "";
  return d.toLocaleTimeString(currentLang, { hour: "2-digit", minute: "2-digit" });
}

function formatDateTime(isoStr) {
  if (!isoStr) return "—";
  const d = new Date(isoStr);
  if (isNaN(d.getTime())) return "—";
  return d.toLocaleString(currentLang, { day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit" });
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
}

function applyStaticTranslations() {
  document.getElementById("backLink").textContent = t("back");
  document.getElementById("btnSupport").textContent = t("supportBtn");
  document.getElementById("issueModalTitle").textContent = t("issueModalTitle");
  document.getElementById("issueModalSub").textContent = t("issueModalSub");
  document.getElementById("issueTypeLabel").textContent = t("issueTypeLabel");
  document.getElementById("optIssueSelect").textContent = t("optIssueSelect");
  document.getElementById("optIssueBug").textContent = t("optIssueBug");
  document.getElementById("optIssueFeature").textContent = t("optIssueFeature");
  document.getElementById("issueTitleLabel").textContent = t("issueTitleLabel");
  document.getElementById("issueTitleInput").placeholder = t("issueTitlePlaceholder");
  document.getElementById("issueStep1Label").textContent = t("issueStep1Label");
  document.getElementById("issueStep1Input").placeholder = t("issueStep1Placeholder");
  document.getElementById("issueStep2Label").textContent = t("issueStep2Label");
  document.getElementById("issueStep2Input").placeholder = t("issueStep2Placeholder");
  document.getElementById("issueStep3Label").textContent = t("issueStep3Label");
  document.getElementById("issueStep3Input").placeholder = t("issueStep3Placeholder");
  document.getElementById("issueFeat1Label").textContent = t("issueFeat1Label");
  document.getElementById("issueFeat1Input").placeholder = t("issueFeat1Placeholder");
  document.getElementById("issueFeat2Label").textContent = t("issueFeat2Label");
  document.getElementById("issueFeat2Input").placeholder = t("issueFeat2Placeholder");
  document.getElementById("issueLogSummary").innerHTML = t("issueLogSummary");
  const prevOpen = document.getElementById("issueLogPreview").style.display === "block";
  document.getElementById("btnToggleLogPreview").textContent = t(prevOpen ? "btnHideLogPreview" : "btnShowLogPreview");
  document.getElementById("issueCancelBtn").textContent = t("issueCancelBtn");
  document.getElementById("issueCopyOnlyBtn").textContent = t("issueCopyOnlyBtn");
  document.getElementById("issueSubmitBtn").textContent = t("issueSubmitBtn");
  validateIssueForm();

  document.getElementById("lblAutoEvent").textContent = t("autoSyncEventLabel");
  document.getElementById("btnLogs").textContent = t("logsBtn");
  document.getElementById("subtitleText").textContent = t("subtitle");
  document.getElementById("btnRefresh").textContent = t("refresh");
  document.getElementById("btnSyncAll").textContent = t("syncAll");
  document.getElementById("setupNotice").innerHTML = t("setupNotice");

  document.getElementById("lblKpiActive").textContent = t("kpiActive");
  document.getElementById("lblKpiMatched").textContent = t("kpiMatched");
  document.getElementById("lblKpiLastSync").textContent = t("kpiLastSync");
  document.getElementById("lblKpiScheduler").textContent = t("kpiScheduler");
  document.getElementById("lblPlan").textContent = t("plan");
  document.getElementById("searchInput").placeholder = t("searchPlaceholder");

  document.getElementById("btnConfirmCancel").textContent = t("cancelBtn");
  document.getElementById("btnConfirmOk").textContent = t("confirmDeleteBtn");

  document.getElementById("lblLogTitle").textContent = t("logTitle");
  document.getElementById("lblLogSubtitle").textContent = t("logSubtitle");
  document.getElementById("btnLogRefresh").textContent = t("logRefresh");
  document.getElementById("btnLogExportLog").textContent = t("logExportLog");
  document.getElementById("btnLogExportJson").textContent = t("logExportJson");
  document.getElementById("btnLogClear").textContent = t("logClear");
  document.getElementById("btnLogClose").textContent = t("logClose");
  document.getElementById("logSearchInput").placeholder = t("logSearch");

  document.getElementById("orderPopRec").textContent = t("orderInfoRecommended");
  document.getElementById("orderPopHead").textContent = t("orderInfoHeading");
  document.getElementById("orderPopChecked").innerHTML = formatPopoverBullet(t("orderInfoChecked"));
  document.getElementById("orderPopUnchecked").innerHTML = formatPopoverBullet(t("orderInfoUnchecked"));
  document.getElementById("orderPopLimit").innerHTML = formatPopoverBullet(t("orderInfoLimit"));

  document.getElementById("discoverTitle").textContent = t("discoverTitle");
  document.getElementById("discoverSubtitle").textContent = t("discoverSubtitle");
  document.getElementById("btnDiscoverPopClose").title = t("discoverClose");
  renderDiscoverControls();
  renderFreeTierWarning();
  renderPersonalOverview();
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
    <option value="INFO">${escapeHtml(t("logFilterInfo"))}</option>
    <option value="WARN">${escapeHtml(t("logFilterWarn"))}</option>
    <option value="ERROR">${escapeHtml(t("logFilterError"))}</option>
  `;
  lsel.value = lprev;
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
  sw.classList.toggle("on", on);
  sw.setAttribute("aria-checked", String(on));
}

async function toggleAutoEvent() {
  const next = !(state.auto_sync_on_event !== false);
  state.auto_sync_on_event = next;
  renderAutoEventSwitch();
  await apiFetch("api/settings", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ auto_sync_on_event: next })
  });
}

function setActionStatus(text, tone = "", spinning = false) {
  const el = document.getElementById("actionStatus");
  if (!el) return;
  if (!text) {
    el.innerHTML = "";
    return;
  }
  el.className = "action-status" + (tone ? " " + tone : "");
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
  }
}

function applyJobUI() {
  const job = state.job || {};
  const btnRefresh = document.getElementById("btnRefresh");
  const btnSyncAll = document.getElementById("btnSyncAll");
  if (job.running) {
    if (btnRefresh) btnRefresh.disabled = true;
    if (btnSyncAll) btnSyncAll.disabled = true;
    const label = job.kind === "refresh" ? t("bgRefreshing") : (job.detail ? `${t("bgSyncing")} (${job.detail})` : t("bgSyncing"));
    setActionStatus(label, "", true);
  } else {
    if (btnRefresh) btnRefresh.disabled = false;
    if (btnSyncAll) btnSyncAll.disabled = false;
    if (syncingListIds.size > 0) {
      syncingListIds.clear();
    }
    if (job.last_error) {
      setActionStatus(job.last_error, "err", false);
    } else if (state.last_full_sync) {
      const clk = formatClock(state.last_full_sync);
      const msg = clk ? t("syncedAt", { time: clk }) : t("synced");
      setActionStatus(`✓ ${msg}`, "ok", false);
    } else {
      setActionStatus("", "", false);
    }
  }
}

let activePollToken = 0;
function startJobPolling() {
  const token = ++activePollToken;
  (async () => {
    for (let i = 0; i < 240; i++) {
      await new Promise(r => setTimeout(r, i === 0 ? 350 : 600));
      if (token !== activePollToken) return;
      try {
        await loadState(false);
      } catch (_) {}
      try { renderKPIs(); } catch (_) {}
      try { renderTabs(); } catch (_) {}
      try { renderStatusFilter(); } catch (_) {}
      try { render(); } catch (_) {}
      if (!state.job || !state.job.running) {
        if (state.job) state.job.running = false;
        applyJobUI();
        return;
      }
      applyJobUI();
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
    setActionStatus(`✓ ${t("schedSaved")}`, "ok", false);
    setTimeout(() => applyJobUI(), 2500);
  } catch (e) {
    setActionStatus(e.message || "Failed to update schedule", "err", false);
  }
}

function openIssueModal() {
  const sel = document.getElementById("issueTypeSelect");
  if (sel) sel.value = "";
  for (const id of ["issueTitleInput", "issueStep1Input", "issueStep2Input", "issueStep3Input", "issueFeat1Input", "issueFeat2Input"]) {
    const el = document.getElementById(id);
    if (el) el.value = "";
  }
  const prev = document.getElementById("issueLogPreview");
  if (prev) {
    prev.style.display = "none";
    prev.textContent = "";
  }
  const btnPrev = document.getElementById("btnToggleLogPreview");
  if (btnPrev) btnPrev.textContent = t("btnShowLogPreview");
  onIssueTypeChange();
  document.getElementById("issueModal").classList.add("open");
}

function closeIssueModal() {
  document.getElementById("issueModal").classList.remove("open");
}

function onIssueTypeChange() {
  const kind = document.getElementById("issueTypeSelect")?.value || "";
  const bugBox = document.getElementById("issueBugBoxes");
  const featBox = document.getElementById("issueFeatureBoxes");
  if (bugBox) bugBox.style.display = kind === "bug" ? "flex" : "none";
  if (featBox) featBox.style.display = kind === "enhancement" ? "flex" : "none";
  validateIssueForm();
}

function validateIssueForm() {
  const kind = document.getElementById("issueTypeSelect")?.value || "";
  const title = (document.getElementById("issueTitleInput")?.value || "").trim();
  const msgEl = document.getElementById("issueValidationMsg");
  const copyBtn = document.getElementById("issueCopyOnlyBtn");
  const subBtn = document.getElementById("issueSubmitBtn");

  let ok = Boolean(kind) && title.length > 0;
  let missingReason = "";

  if (!kind) {
    missingReason = t("issueValSelectType");
  } else if (!title) {
    missingReason = t("issueValEnterTitle");
  } else if (kind === "bug") {
    const s1 = (document.getElementById("issueStep1Input")?.value || "").trim();
    const s2 = (document.getElementById("issueStep2Input")?.value || "").trim();
    const s3 = (document.getElementById("issueStep3Input")?.value || "").trim();
    if (!s1 || !s2 || !s3) {
      ok = false;
      missingReason = t("issueValFillBug");
    }
  } else if (kind === "enhancement") {
    const f1 = (document.getElementById("issueFeat1Input")?.value || "").trim();
    const f2 = (document.getElementById("issueFeat2Input")?.value || "").trim();
    if (!f1 || !f2) {
      ok = false;
      missingReason = t("issueValFillFeat");
    }
  }

  if (msgEl) msgEl.textContent = ok ? t("issueValReady") : missingReason;
  if (copyBtn) copyBtn.disabled = !ok;
  if (subBtn) subBtn.disabled = !ok;
  return ok;
}

async function fetchAnonymizedLogText() {
  const res = await apiFetch("api/logs/anonymized");
  if (!res || !res.ok) return t("logFetchError");
  const data = await res.json();
  return (data && data.report) ? data.report : t("logEmptyPreview");
}

async function toggleIssueLogPreview() {
  const prev = document.getElementById("issueLogPreview");
  const btn = document.getElementById("btnToggleLogPreview");
  if (!prev) return;
  if (prev.style.display === "block") {
    prev.style.display = "none";
    if (btn) btn.textContent = t("btnShowLogPreview");
    return;
  }
  prev.style.display = "block";
  if (btn) btn.textContent = t("btnHideLogPreview");
  prev.textContent = t("logLoadingPreview");
  prev.textContent = await fetchAnonymizedLogText();
}

async function composeIssueMarkdownAndTitle() {
  const NL = String.fromCharCode(10);
  const kind = document.getElementById("issueTypeSelect").value;
  const titleInput = document.getElementById("issueTitleInput").value.trim();
  const prefix = kind === "enhancement" ? "[Feature] " : "[Bug] ";
  const finalTitle = titleInput.startsWith("[") ? titleInput : (prefix + titleInput);

  let detailsSection = "";
  if (kind === "enhancement") {
    const f1 = document.getElementById("issueFeat1Input").value.trim();
    const f2 = document.getElementById("issueFeat2Input").value.trim();
    detailsSection = [
      "### Feature Request",
      "**1. Requested feature:**",
      f1,
      "",
      "**2. Problem solved & expected behavior:**",
      f2
    ].join(NL);
  } else {
    const s1 = document.getElementById("issueStep1Input").value.trim();
    const s2 = document.getElementById("issueStep2Input").value.trim();
    const s3 = document.getElementById("issueStep3Input").value.trim();
    detailsSection = [
      "### Bug Report",
      "**1. What did you do?**",
      s1,
      "",
      "**2. What did you expect to happen?**",
      s2,
      "",
      "**3. What happened instead?**",
      s3
    ].join(NL);
  }

  const anonLog = await fetchAnonymizedLogText();
  const body = [
    detailsSection,
    "",
    "### Screenshots (Optional)",
    "_Drag and drop any screenshots directly here if helpful._",
    "",
    "### Anonymized Diagnostic Log (24h)",
    "> Please review the entire report and anonymized log below before submitting.",
    "",
    "```text",
    anonLog.slice(0, 3800),
    "```"
  ].join(NL);

  return { kind, finalTitle, body };
}

async function copyIssueReportOnly() {
  if (!validateIssueForm()) return;
  const { body } = await composeIssueMarkdownAndTitle();
  if (navigator.clipboard && navigator.clipboard.writeText) {
    await navigator.clipboard.writeText(body);
  }
  setActionStatus("✓ " + t("issueCopiedOnlyToast"), "ok", false);
}

async function submitGitHubIssue() {
  if (!validateIssueForm()) return;
  const { kind, finalTitle, body } = await composeIssueMarkdownAndTitle();
  const label = kind === "enhancement" ? "enhancement" : "bug";
  if (navigator.clipboard && navigator.clipboard.writeText) {
    try { await navigator.clipboard.writeText(body); } catch (_) {}
  }
  const maxUrlBody = 3200;
  const urlBody = body.length > maxUrlBody
    ? body.slice(0, maxUrlBody) + "\n```\n\n_(Full report + anonymized log copied to clipboard — paste above if truncated.)_"
    : body;
  const url = new URL("https://github.com/spaceabovethetrees/silo-plugin-mdblist-sync/issues/new");
  url.searchParams.set("title", finalTitle);
  url.searchParams.set("labels", label);
  url.searchParams.set("body", urlBody);
  setActionStatus("✓ " + t("issueCopiedOpenToast"), "ok", false);
  window.open(url.toString(), "_blank", "noopener,noreferrer");
  closeIssueModal();
}

async function loadState(captureInitialOrder = false) {
  const res = await apiFetch("api/state?_t=" + Date.now());
  if (!res.ok) return;
  state = await res.json();
  updateBackLink();
  renderAutoEventSwitch();
  renderStatusFilter();
  document.getElementById("setupNotice").style.display = (!state.has_mdblist_key || !state.has_silo_key) ? "block" : "none";

  if (captureInitialOrder) {
    initialActiveOrder = new Set();
    Object.values(state.rules || {}).forEach(r => {
      if (r && r.enabled) initialActiveOrder.add(r.list_id);
    });
  }
  applyJobUI();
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
    render();
  }, 2200);
}

function isSupporterAccount(profile, rateLimit) {
  if (!profile) return false;
  if (profile.is_supporter === true) return true;
  const plan = String(profile.plan || "").trim().toLowerCase();
  if (plan && plan !== "free") return true;
  if (rateLimit && Number(rateLimit.limit || 0) > 1000) return true;
  return false;
}

function renderFreeTierWarning() {
  const el = document.getElementById("freeTierWarning");
  if (!el) return;
  const profile = state.profile;
  const q = state.rate_limit || {};
  if (!profile || isSupporterAccount(profile, q)) {
    el.style.display = "none";
    el.innerHTML = "";
    return;
  }
  const usedStr = Number(q.used || 0).toLocaleString(currentLang);
  const limitStr = Number(q.limit > 0 ? q.limit : 1000).toLocaleString(currentLang);
  const supporterUrl = "https://docs.mdblist.com/docs/supporter";
  el.style.display = "flex";
  el.innerHTML = `
    <div class="free-tier-warning-title">⚠ ${escapeHtml(t("freeTierWarningTitle"))}</div>
    <div>${escapeHtml(t("freeTierWarningBody", { used: usedStr, limit: limitStr }))}</div>
    <div class="free-tier-warning-meta">
      <a href="${supporterUrl}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("freeTierWarningLink"))}</a>
      <span>·</span>
      <span>${escapeHtml(t("notAffiliatedNotice"))}</span>
    </div>
  `;
}

function renderFooter() {
  const footer = document.getElementById("pluginFooter");
  if (!footer) return;
  const supporterUrl = "https://docs.mdblist.com/docs/supporter";
  footer.innerHTML = `
    <span>${escapeHtml(t("notAffiliatedNotice"))}</span>
    <span>·</span>
    <a href="${supporterUrl}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("freeTierWarningLink"))}</a>
  `;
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
  const avatarHtml = profile.avatar_url
    ? `<img class="profile-avatar" src="${escapeHtml(profile.avatar_url)}" alt="" referrerpolicy="no-referrer" onerror="this.style.display='none';this.nextElementSibling.style.display='flex'" /><div class="profile-avatar-fallback" style="display:none">${escapeHtml(initialChar)}</div>`
    : `<div class="profile-avatar-fallback">${escapeHtml(initialChar)}</div>`;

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

  const blockA = `
    <div class="card personal-profile-card">
      <div class="profile-identity">
        ${avatarHtml}
        <div class="profile-meta">
          <div class="profile-name-row">
            <span class="profile-name">${escapeHtml(displayName)}</span>
            ${profile.username ? `<span class="profile-handle">@${escapeHtml(profile.username)}</span>` : ""}
            ${profile.is_supporter ? `<span class="supporter-pill">♥ ${escapeHtml(t("supporterBadge"))}</span>` : ""}
            ${profile.plan ? `<span class="badge">${escapeHtml(profile.plan)}</span>` : ""}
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
  if (stats) {
    const rt = stats.runtime || {};
    const mv = stats.movies || {};
    const sh = stats.shows || {};
    const ep = stats.episodes || {};
    const tg = (stats.summary && stats.summary.top_genre) || {};
    const curYear = stats.current_year || new Date().getFullYear();

    const fmtNum = v => Math.round(Number(v || 0)).toLocaleString(currentLang);
    const fmtDec = v => Number(v || 0).toFixed(1);

    blockB = `
      <div class="personal-stats-grid">
        <div class="card stat-card">
          <div class="stat-label">${escapeHtml(t("statWatchTime"))}</div>
          <div class="stat-val">${escapeHtml(t("statHoursDays", { hours: fmtNum(rt.all_time_hours), days: fmtNum(rt.all_time_days) }))}</div>
          <div class="stat-sub">${escapeHtml(t("statWatchTimeSub", { year: curYear, hours: fmtNum(rt.year_hours), days: fmtNum(rt.year_days) }))}</div>
        </div>
        <div class="card stat-card">
          <div class="stat-label">${escapeHtml(t("statMovies"))}</div>
          <div class="stat-val">${Number(mv.all_time || 0).toLocaleString(currentLang)}</div>
          <div class="stat-sub">${escapeHtml(t("statMoviesSub", { year: curYear, count: Number(mv.year || 0).toLocaleString(currentLang), rating: fmtDec(mv.avg_rating) }))}</div>
        </div>
        <div class="card stat-card">
          <div class="stat-label">${escapeHtml(t("statShows"))}</div>
          <div class="stat-val">${escapeHtml(t("statShowsVal", { shows: Number(sh.all_time || 0).toLocaleString(currentLang), episodes: Number(ep.all_time || 0).toLocaleString(currentLang) }))}</div>
          <div class="stat-sub">${escapeHtml(t("statShowsSub", { completed: Number(sh.completed || 0).toLocaleString(currentLang), progress: Number(sh.in_progress || 0).toLocaleString(currentLang), rating: fmtDec(sh.avg_rating) }))}</div>
        </div>
        <div class="card stat-card">
          <div class="stat-label">${escapeHtml(t("statTopGenre"))}</div>
          <div class="stat-val">${escapeHtml(tg.name || "—")}</div>
          <div class="stat-sub">${tg.name ? escapeHtml(t("statTopGenreSub", { pct: fmtDec(tg.pct), count: Number(tg.count || 0).toLocaleString(currentLang) })) : "—"}</div>
        </div>
      </div>
    `;
  }

  let blockC = "";
  if (ach && (ach.total > 0 || (ach.badges && ach.badges.length > 0))) {
    const achPct = ach.total > 0 ? Math.min(100, Math.round((ach.unlocked / ach.total) * 100)) : 0;
    const badgesHtml = (ach.badges || []).map(b => {
      const tier = String(b.tier || "").toLowerCase();
      const tierClass = ["diamond", "platinum", "gold", "silver", "bronze"].includes(tier) ? `tier-${tier}` : "";
      const tierTxt = b.tier_name || b.tier || "";
      return `
        <div class="ach-badge ${tierClass}">
          <span class="ach-badge-medal">◆</span>
          <span class="ach-badge-title">${escapeHtml(b.title)}</span>
          ${tierTxt ? `<span class="ach-badge-meta">${escapeHtml(tierTxt)}</span>` : ""}
          ${b.rarity_pct > 0 ? `<span class="ach-badge-meta">· ${escapeHtml(t("achRarity", { pct: Number(b.rarity_pct).toFixed(1) }))}</span>` : ""}
        </div>
      `;
    }).join("");

    const upNextHtml = (ach.up_next || []).map(u => {
      const pct = u.threshold > 0 ? Math.min(100, Math.round((u.progress / u.threshold) * 100)) : 0;
      return `
        <div class="ach-progress-item">
          <div class="ach-progress-top">
            <span>${escapeHtml(u.title)}</span>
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

function renderKPIs() {
  renderFreeTierWarning();
  renderPersonalOverview();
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

  const sc = state.scheduler || {};
  const tasksUrl = getSiloOrigin() ? `${getSiloOrigin()}/admin/tasks` : "/admin/tasks";
  let currentMins = 0;
  if (sc.found && sc.enabled) {
    if (sc.trigger_type === "interval" && sc.interval_ms > 0) {
      currentMins = Math.round(sc.interval_ms / 60000);
    } else if (sc.trigger_type === "daily") {
      currentMins = 1440;
    }
  }
  const schedOptions = [
    [0, t("kpiSchedManual")],
    [30, t("schedEvery30m")],
    [60, t("schedEvery1h")],
    [120, t("schedEvery2h")],
    [180, t("schedEvery3h")],
    [240, t("schedEvery4h")],
    [300, t("schedEvery5h")],
    [360, t("schedEvery6h")],
    [720, t("schedEvery12h")],
    [1440, t("schedEvery24h")]
  ];
  const optsHtml = schedOptions.map(([mins, lbl]) =>
    `<option value="${mins}" ${currentMins === mins ? "selected" : ""}>${escapeHtml(lbl)}</option>`
  ).join("");
  document.getElementById("valKpiScheduler").innerHTML = `<select class="kpi-select" onchange="updateSchedule(Number(this.value))">${optsHtml}</select>`;
  if (sc.found && sc.enabled && sc.next_run_at) {
    const nextStr = escapeHtml(t("kpiSchedNext", { time: formatDateTime(sc.next_run_at) }));
    document.getElementById("subKpiScheduler").innerHTML = `${nextStr} · <a href="${escapeHtml(tasksUrl)}" target="_top">${escapeHtml(t("kpiSchedLink"))}</a>`;
  } else {
    document.getElementById("subKpiScheduler").innerHTML = `<a href="${escapeHtml(tasksUrl)}" target="_top">${escapeHtml(t("kpiSchedLink"))}</a>`;
  }

  const q = state.rate_limit || {};
  if (q.limit > 0) {
    document.getElementById("qUsage").textContent = `${q.used.toLocaleString(currentLang)} / ${q.limit.toLocaleString(currentLang)}`;
    const pct = Math.min(100, Math.round((q.used / q.limit) * 100));
    const resetStr = q.reset_unix > 0 ? ` · ${t("reset")} ${formatDateTime(new Date(q.reset_unix * 1000).toISOString())}` : "";
    document.getElementById("qSub").textContent = `${q.plan || "MDBList"} · ${pct}% (${q.remaining.toLocaleString(currentLang)} ${t("remaining")})${resetStr}`;
    document.getElementById("qBar").style.width = pct + "%";
  } else {
    document.getElementById("qUsage").textContent = q.plan || t("notFetched");
    document.getElementById("qSub").textContent = "";
    document.getElementById("qBar").style.width = "0%";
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

function formatPopoverBullet(str) {
  const s = String(str ?? "");
  const idx = s.indexOf(":");
  if (idx > 0 && idx < 48) {
    return `<strong>${escapeHtml(s.slice(0, idx + 1))}</strong>${escapeHtml(s.slice(idx + 1))}`;
  }
  return escapeHtml(s);
}

function normalizeDesc(s) {
  return String(s ?? "").replace(/\r\n/g, "\n").trim();
}

function getDefaultCollectionDescription(l) {
  const name = (l && l.name ? String(l.name).trim() : "") || `List #${l.id}`;
  return `Default description from MDBList Sync — feel free to edit or clear this text in Silo or in the plugin settings.\nSynced one-way from MDBList ("${name}" · ID ${l.id}). Manual title changes or sorting inside Silo will be overwritten on the next sync while active; display settings (Home rows, library tabs, poster, visibility) remain untouched.`;
}

function renderCard(l) {
  const isWatchlist = l.id === WATCHLIST_LIST_ID || l.category === "watchlist";
  const libs = state.libraries || [];
  const rule = (state.rules && state.rules[l.id]) || {
    list_id: l.id, enabled: false, custom_title: "", description: "", description_initialized: false,
    library_ids: libs.map(x => x.id), preserve_order: true, hide_when_empty: false, max_items: 0
  };
  const mediaLabel = l.mediatype === "movie" ? t("mediaMovie") : (l.mediatype === "show" ? t("mediaShow") : t("mediaMixed"));
  const totalItems = rule.last_total_count || l.items || 0;
  const matchedItems = rule.last_matched_count || 0;
  const pct = totalItems > 0 ? Math.round((matchedItems / totalItems) * 100) : 0;
  const mdblistUrl = buildMDBListURL(l);
  const siloColUrl = buildSiloCollectionsURL(rule.silo_collection_id);
  const isCardSyncing = syncingListIds.has(l.id) || (state.job && state.job.running && state.job.kind === "sync");

  const defaultDesc = getDefaultCollectionDescription(l);
  const effectiveDesc = rule.description_initialized ? normalizeDesc(rule.description) : defaultDesc;
  const showResetDesc = effectiveDesc !== defaultDesc;
  const over200OrderWarn = Boolean(rule.preserve_order) && matchedItems > 200;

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
      statusBadge = `<span class="badge matched">✓ ${escapeHtml(t("matchedRatio", { matched: matchedItems, total: totalItems, pct }))}</span>`;
    } else {
      statusBadge = `<span class="badge">${escapeHtml(t("awaitingFirstSync"))}</span>`;
    }
  }

  return `
    <div class="card list-card ${isWatchlist ? "pinned-watchlist " : ""}${rule.enabled ? "enabled" : ""} ${rule.deleted_in_silo ? "warn-border" : ""}">
      <div class="list-top">
        <div class="list-top-main">
          ${renderCoverflow(l.preview_posters)}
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
              ${rule.deleted_in_silo ? `<span class="badge deleted-warn"><span>${escapeHtml(t("deletedInSiloWarn"))}</span><button type="button" class="badge-dismiss" title="OK" onclick="dismissDeletedWarn(event, ${Number(l.id)})">×</button></span>` : ""}
            </div>
            <div class="meta-line">${safeCreator}${safeDesc}${safeStatus}</div>
            ${keptNotice}
          </div>
        </div>
        <div class="list-card-actions">
          ${rule.enabled ? `<button class="sm" ${isCardSyncing ? "disabled" : ""} onclick="syncNow(${Number(l.id)})">${isCardSyncing ? `${spinnerHTML()} ` : ""}${escapeHtml(t("syncNow"))}</button>` : ""}
          <button type="button" role="switch" aria-checked="${Boolean(rule.enabled)}" class="silo-switch ${rule.enabled ? "on" : ""}" onclick="toggleEnable(${Number(l.id)})"></button>
        </div>
      </div>
      ${rule.enabled ? `
        <div class="rule-panel">
          <div class="field-stack">
            <div class="field">
              <label>${escapeHtml(t("customNameLabel"))}</label>
              <input type="text" class="full-width" value="${safeCustomTitle}" placeholder="${safeListName}" onchange="updateField(${Number(l.id)}, 'custom_title', this.value)" />
            </div>
            <div class="field">
              <div class="field-label-row">
                <label for="descInput-${Number(l.id)}">${escapeHtml(t("customDescLabel"))}</label>
                ${showResetDesc ? `<button type="button" class="reset-link-btn" onclick="resetCollectionDesc(${Number(l.id)})">${escapeHtml(t("resetDefaultBtn"))}</button>` : ""}
              </div>
              <textarea id="descInput-${Number(l.id)}" class="desc-textarea" rows="3" placeholder="${escapeHtml(t("customDescPlaceholder"))}" onchange="updateDescription(${Number(l.id)}, this.value)">${escapeHtml(effectiveDesc)}</textarea>
            </div>
          </div>
          <div class="field">
            <label>${escapeHtml(t("matchLibsLabel"))}</label>
            <div class="lib-dropdown" onclick="event.stopPropagation()">
              <button type="button" class="lib-trigger" onclick="toggleLibMenu(${Number(l.id)})">
                <span>${escapeHtml(getLibSummary(rule))}</span>
                <span style="opacity:0.65;">▾</span>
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
            <label>${escapeHtml(t("displayOrderLabel"))}</label>
            <div class="toggles">
              <div class="toggle-row">
                <label><input type="checkbox" ${rule.preserve_order ? "checked" : ""} onchange="updateField(${Number(l.id)}, 'preserve_order', this.checked)" /> ${escapeHtml(t("preserveOrder"))}</label>
                <button type="button"
                  class="info-icon-btn${over200OrderWarn ? " warn" : ""}"
                  data-order-info="${Number(l.id)}"
                  aria-label="${escapeHtml(t("orderInfoHeading"))}"
                  aria-expanded="false"
                  aria-controls="orderInfoPopover"
                  onpointerenter="onOrderInfoEnter(event, this, ${Number(l.id)})"
                  onpointerleave="onOrderInfoLeave(event)"
                  onfocus="onOrderInfoFocus(this, ${Number(l.id)})"
                  onblur="onOrderInfoBlur(event)"
                  onclick="onOrderInfoClick(event, this, ${Number(l.id)})">i</button>
              </div>
              <label><input type="checkbox" ${rule.hide_when_empty ? "checked" : ""} onchange="updateField(${Number(l.id)}, 'hide_when_empty', this.checked)" /> ${escapeHtml(t("hideWhenEmpty"))}</label>
            </div>
          </div>
        </div>
      ` : ""}
    </div>
  `;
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
    cardsHtml.push(`<div class="card list-card" style="color:var(--muted-foreground);">${t("emptyFilter")}</div>`);
  }

  container.innerHTML = cardsHtml.join("");
}

function closeAllDropdowns(event) {
  document.querySelectorAll(".lib-menu.open").forEach(el => el.classList.remove("open"));
  if (event && event.target) {
    const pop = document.getElementById("orderInfoPopover");
    if (pop && !pop.contains(event.target) && !event.target.closest("[data-order-info]")) {
      closeOrderPopover();
    }
    if (!event.target.closest("#discoverSection")) {
      closeDiscoverPopover();
    }
  } else {
    closeOrderPopover();
  }
}

let activeOrderPopBtn = null;
let activeOrderPopListId = null;
let orderPopPinned = false;
let orderPopCloseTimer = null;

function cancelOrderInfoClose() {
  if (orderPopCloseTimer) {
    clearTimeout(orderPopCloseTimer);
    orderPopCloseTimer = null;
  }
}

function positionOrderPopover(btnEl, popEl) {
  if (!btnEl || !popEl) return;
  const btnRect = btnEl.getBoundingClientRect();
  const popRect = popEl.getBoundingClientRect();
  const pad = 12;
  const gap = 8;

  let top = btnRect.bottom + gap;
  if (top + popRect.height > window.innerHeight - pad && btnRect.top - gap - popRect.height >= pad) {
    top = btnRect.top - gap - popRect.height;
  }
  top = Math.max(pad, Math.min(top, window.innerHeight - popRect.height - pad));

  let left = btnRect.right - popRect.width;
  if (left < pad) left = btnRect.left;
  left = Math.max(pad, Math.min(left, window.innerWidth - popRect.width - pad));

  popEl.style.top = `${Math.round(top)}px`;
  popEl.style.left = `${Math.round(left)}px`;
}

function openOrderPopover(btnEl, listId, pinned = false) {
  cancelOrderInfoClose();
  const pop = document.getElementById("orderInfoPopover");
  if (!pop || !btnEl) return;
  if (activeOrderPopBtn && activeOrderPopBtn !== btnEl) {
    activeOrderPopBtn.setAttribute("aria-expanded", "false");
  }
  activeOrderPopBtn = btnEl;
  activeOrderPopListId = listId;
  if (pinned) orderPopPinned = true;
  pop.classList.add("open");
  pop.setAttribute("aria-hidden", "false");
  btnEl.setAttribute("aria-expanded", "true");
  positionOrderPopover(btnEl, pop);
}

function closeOrderPopover() {
  cancelOrderInfoClose();
  const pop = document.getElementById("orderInfoPopover");
  if (pop) {
    pop.classList.remove("open");
    pop.setAttribute("aria-hidden", "true");
  }
  if (activeOrderPopBtn) {
    activeOrderPopBtn.setAttribute("aria-expanded", "false");
  }
  activeOrderPopBtn = null;
  activeOrderPopListId = null;
  orderPopPinned = false;
}

function onOrderInfoEnter(ev, btnEl, listId) {
  if (ev && ev.pointerType && ev.pointerType !== "mouse") return;
  if (orderPopPinned && activeOrderPopListId !== listId) return;
  openOrderPopover(btnEl, listId, false);
}

function onOrderInfoLeave(ev) {
  if (ev && ev.pointerType && ev.pointerType !== "mouse") return;
  if (orderPopPinned) return;
  cancelOrderInfoClose();
  orderPopCloseTimer = setTimeout(() => {
    if (!orderPopPinned) closeOrderPopover();
  }, 120);
}

function onOrderInfoFocus(btnEl, listId) {
  if (orderPopPinned && activeOrderPopListId !== listId) return;
  openOrderPopover(btnEl, listId, false);
}

function onOrderInfoBlur(ev) {
  const pop = document.getElementById("orderInfoPopover");
  if (ev && ev.relatedTarget && pop && pop.contains(ev.relatedTarget)) return;
  if (!orderPopPinned) {
    closeOrderPopover();
  }
}

function onOrderInfoClick(ev, btnEl, listId) {
  ev.stopPropagation();
  if (orderPopPinned && activeOrderPopListId === listId) {
    closeOrderPopover();
  } else {
    openOrderPopover(btnEl, listId, true);
  }
}

document.addEventListener("keydown", ev => {
  if (ev.key === "Escape") {
    closeOrderPopover();
    closeReleaseNotesModal();
    closeDiscoverPopover();
    hideDescTooltip();
  }
});

window.addEventListener("scroll", () => {
  hideDescTooltip();
  if (activeOrderPopBtn && document.body.contains(activeOrderPopBtn)) {
    positionOrderPopover(activeOrderPopBtn, document.getElementById("orderInfoPopover"));
  } else if (activeOrderPopBtn) {
    closeOrderPopover();
  }
}, { passive: true });

window.addEventListener("resize", () => {
  if (activeOrderPopBtn && document.body.contains(activeOrderPopBtn)) {
    positionOrderPopover(activeOrderPopBtn, document.getElementById("orderInfoPopover"));
  } else if (activeOrderPopBtn) {
    closeOrderPopover();
  }
});

function toggleLibMenu(listId) {
  const target = document.getElementById(`libMenu-${listId}`);
  const wasOpen = target && target.classList.contains("open");
  closeAllDropdowns();
  if (target && !wasOpen) target.classList.add("open");
}

function saveRule(rule) {
  if (!state.rules) state.rules = {};
  state.rules[rule.list_id] = rule;
  renderStatusFilter();
  renderKPIs();
  render();
  const p = apiFetch("api/rules", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(rule)
  });
  pendingSaves.set(rule.list_id, p);
  return p;
}

function getRule(listId) {
  return (state.rules && state.rules[listId]) || {
    list_id: listId, enabled: false, custom_title: "", description: "", description_initialized: false,
    library_ids: (state.libraries || []).map(x => x.id), preserve_order: true, hide_when_empty: false, max_items: 0
  };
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
  saveRule(r);
  scheduleRuleSync(listId);
}

function updateDescription(listId, val) {
  const r = getRule(listId);
  r.description = normalizeDesc(val);
  r.description_initialized = true;
  saveRule(r);
}

function resetCollectionDesc(listId) {
  const meta = (state.lists || []).find(x => x.id === listId) || { id: listId, name: "" };
  const r = getRule(listId);
  r.description = getDefaultCollectionDescription(meta);
  r.description_initialized = true;
  saveRule(r);
}

function selectAllLibs(ev, listId) {
  ev.stopPropagation();
  const r = getRule(listId);
  r.library_ids = (state.libraries || []).map(x => x.id);
  saveRule(r);
  scheduleRuleSync(listId);
  const menu = document.getElementById(`libMenu-${listId}`);
  if (menu) menu.classList.add("open");
}

function toggleLib(ev, listId, libId) {
  ev.stopPropagation();
  const r = getRule(listId);
  const set = new Set(r.library_ids || []);
  if (set.has(libId)) set.delete(libId); else set.add(libId);
  if (set.size > 0) {
    r.library_ids = Array.from(set);
    saveRule(r);
    scheduleRuleSync(listId);
  }
  const menu = document.getElementById(`libMenu-${listId}`);
  if (menu) menu.classList.add("open");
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
  btn.disabled = true;
  setActionStatus(t("bgRefreshing"), "", true);
  const res = await apiFetch("api/refresh", { method: "POST" });
  if (!res.ok) {
    btn.disabled = false;
    setActionStatus(await res.text(), "err", false);
    return;
  }
  discoverTabCache.clear();
  discoverPosterRequestedIds.clear();
  discoverLoadedKey = "";
  state.job = { running: true, kind: "refresh" };
  startJobPolling();
}

async function syncNow(listId) {
  const btn = document.getElementById("btnSyncAll");
  const btnRef = document.getElementById("btnRefresh");
  btn.disabled = true;
  if (btnRef) btnRef.disabled = true;
  if (listId) {
    syncingListIds.add(listId);
    render();
  }
  state.job = { running: true, kind: "sync", detail: "" };
  setActionStatus(t("bgSyncing"), "", true);
  if (pendingSaves.size > 0) {
    await Promise.allSettled(Array.from(pendingSaves.values()));
    pendingSaves.clear();
  }
  const res = await apiFetch("api/sync" + (listId ? `?list_id=${listId}` : ""), { method: "POST" });
  if (!res.ok) {
    if (listId) syncingListIds.delete(listId);
    state.job = { running: false };
    btn.disabled = false;
    if (btnRef) btnRef.disabled = false;
    render();
    setActionStatus(await res.text(), "err", false);
    return;
  }
  startJobPolling();
}

// --- 7-Day Debug Log Modal ---

async function openLogsModal() {
  document.getElementById("logsModal").classList.add("open");
  await loadLogs();
}

function closeLogsModal() {
  document.getElementById("logsModal").classList.remove("open");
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
      out += `${escapeHtml(lead)}<a class="rn-link" href="https://github.com/spaceabovethetrees/silo-plugin-mdblist-sync/issues/${num}" target="_blank" rel="noopener noreferrer">#${num}</a>`;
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

async function openReleaseNotesModal() {
  const modal = document.getElementById("releaseNotesModal");
  const bodyEl = document.getElementById("releaseNotesBody");
  const badgeEl = document.getElementById("releaseNotesVersionBadge");
  if (!modal || !bodyEl) return;

  if (badgeEl) {
    const activeVer = state.plugin_version ? `v${String(state.plugin_version).replace(/^v/i, "")}` : "";
    badgeEl.textContent = activeVer;
    badgeEl.style.display = activeVer ? "inline-flex" : "none";
  }

  bodyEl.innerHTML = `<div class="rn-empty">Loading release notes...</div>`;
  modal.classList.add("open");

  try {
    const res = await apiFetch("api/changelog");
    if (!res.ok) {
      bodyEl.innerHTML = `<div class="rn-empty">Failed to load release notes (HTTP ${escapeHtml(res.status)}).</div>`;
      return;
    }
    const data = await res.json();
    if (badgeEl && data && data.version) {
      badgeEl.textContent = `v${String(data.version).replace(/^v/i, "")}`;
      badgeEl.style.display = "inline-flex";
    }
    bodyEl.innerHTML = renderReleaseNotes(data && data.markdown ? data.markdown : "");
  } catch (_) {
    bodyEl.innerHTML = `<div class="rn-empty">Failed to load release notes.</div>`;
  }
}

function closeReleaseNotesModal() {
  const modal = document.getElementById("releaseNotesModal");
  if (modal) modal.classList.remove("open");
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
  return item.category === "official" || item.source === "official" || item.user_name === "official";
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
  if (discoverMode === "official") {
    return `official::${discoverMedia}`;
  }
  return `${discoverMode}:${qParam}`;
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
    `<div class="tab ${discoverMode === k ? "active" : ""}" onclick="setDiscoverMode('${k}')">${escapeHtml(lbl)}</div>`
  ).join("");

  if (mediaEl) {
    const mediaOpts = [
      ["all", t("discoverMediaAll")],
      ["movie", t("discoverMediaMovies")],
      ["show", t("discoverMediaShows")]
    ];
    mediaEl.innerHTML = mediaOpts.map(([k, lbl]) =>
      `<div class="tab ${discoverMedia === k ? "active" : ""}" onclick="setDiscoverMedia('${k}')">${escapeHtml(lbl)}</div>`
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

function clearDiscoverInput() {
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

function onDiscoverFocus() {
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

function setDiscoverMedia(media) {
  if (discoverMedia === media && discoverPopoverOpen) return;
  discoverMedia = media;
  renderDiscoverControls();
  openDiscoverPopover();
  if (discoverMode === "official") {
    runDiscoverSearch();
  } else if (discoverLoadedKey === getDiscoverLoadKey()) {
    renderDiscoverResults();
  } else {
    runDiscoverSearch();
  }
}

function setDiscoverMode(mode) {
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

function syncDiscoverPostersAcrossCache(listId, posters) {
  for (const listArr of getAllCachedDiscoverLists()) {
    const entry = Array.isArray(listArr) ? listArr.find(x => x.id === listId) : null;
    if (entry) {
      entry.preview_posters = posters;
    }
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
    let url = `api/mdblist/discover?mode=${encodeURIComponent(discoverMode)}&q=${encodeURIComponent(queryParam)}`;
    if (discoverMode === "official" && discoverMedia !== "all") {
      url += `&media=${encodeURIComponent(discoverMedia)}`;
    }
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

  const visible = discoverResultsData.filter(item => {
    if (filterQ) {
      const matchesText = (item.name || "").toLowerCase().includes(filterQ) ||
        (item.user_name || "").toLowerCase().includes(filterQ) ||
        (item.description || "").toLowerCase().includes(filterQ);
      if (!matchesText) return false;
    }
    if (discoverMedia !== "all" && discoverMode !== "official") {
      if (normalizeDiscoverMediaScope(item.mediatype) !== discoverMedia) {
        return false;
      }
    }
    return true;
  });

  if (countEl) {
    countEl.textContent = t("discoverResultsCount", { count: visible.length.toLocaleString(currentLang) });
  }

  if (visible.length === 0) {
    if (statusEl) statusEl.textContent = t("discoverEmpty");
    resEl.innerHTML = "";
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
    const actionBtn = isOfficial
      ? `<button type="button" class="sm ${isLiked ? "primary" : ""}" ${pending ? "disabled" : ""} onclick="toggleDiscoverOfficialAdd(event, '${escapeHtml(item.slug || "")}', ${isLiked})">${escapeHtml(isLiked ? t("discoverAddedSyncBtn") : t("discoverAddSyncBtn"))}</button>`
      : `<button type="button" class="sm ${isLiked ? "primary" : ""}" ${pending ? "disabled" : ""} onclick="toggleDiscoverLike(event, ${Number(item.id)}, ${isLiked})">${escapeHtml(isLiked ? t("discoverLikedBtn") : t("discoverLikeBtn"))}</button>`;

    return `
      <div class="discover-item" data-list-id="${Number(item.id)}">
        <div class="discover-item-left">
          ${renderCoverflow(item.preview_posters, "compact")}
          <div class="discover-item-main">
            <div class="discover-item-title">
              <span class="list-name">${escapeHtml(item.name)}</span>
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

function findVisibleMissingPosterIds(batchCap) {
  const resEl = document.getElementById("discoverResults");
  if (!resEl || !discoverPopoverOpen) return [];
  const viewRect = resEl.getBoundingClientRect();
  if (viewRect.height <= 0) return [];

  const byId = new Map(discoverResultsData.map(item => [Number(item.id), item]));
  const ids = [];
  const seen = new Set();
  const rows = resEl.querySelectorAll(".discover-item[data-list-id]");
  for (const row of rows) {
    const rect = row.getBoundingClientRect();
    if (rect.bottom < viewRect.top - 150 || rect.top > viewRect.bottom + 350) {
      continue;
    }
    const id = Number(row.getAttribute("data-list-id"));
    if (!id || seen.has(id) || discoverPosterRequestedIds.has(id)) continue;
    const item = byId.get(id);
    if (!item || (Array.isArray(item.preview_posters) && item.preview_posters.length > 0)) continue;
    seen.add(id);
    ids.push(id);
    if (ids.length >= batchCap) break;
  }
  return ids;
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
  const batchCap = isSupporterAccount(state.profile, state.rate_limit) ? 20 : 5;
  const batch = findVisibleMissingPosterIds(batchCap);
  if (batch.length === 0) return;

  for (const id of batch) {
    discoverPosterRequestedIds.add(id);
  }
  discoverPosterFetchInFlight = true;
  try {
    const res = await apiFetch(`api/mdblist/discover?mode=posters&query=${encodeURIComponent(batch.join(","))}`);
    if (!res.ok) return;
    const data = await res.json();
    const entries = (data && Array.isArray(data.results)) ? data.results : [];
    const resEl = document.getElementById("discoverResults");
    for (const r of entries) {
      const id = Number(r.id);
      if (!id || !Array.isArray(r.preview_posters) || r.preview_posters.length === 0) continue;
      syncDiscoverPostersAcrossCache(id, r.preview_posters);
      if (resEl) {
        const rowEl = resEl.querySelector(`.discover-item[data-list-id="${id}"]`);
        const stackEl = rowEl ? rowEl.querySelector(".coverflow-stack") : null;
        if (stackEl) {
          stackEl.outerHTML = renderCoverflow(r.preview_posters, "compact");
        }
      }
    }
  } catch (_) {
  } finally {
    discoverPosterFetchInFlight = false;
    if (findVisibleMissingPosterIds(1).length > 0) {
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
    setActionStatus(`✓ ${t(currentlyAdded ? "unlikedToast" : "officialAddedToast", { name: item.name })}`, "ok", false);
  } catch (e) {
    item.already_liked = prevAdded;
    setActionStatus(e.message || "Request failed", "err", false);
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
    setActionStatus(e.message || "Request failed", "err", false);
  } finally {
    discoverPendingIds.delete(listId);
    renderDiscoverResults();
  }
}

async function unlikeListFromCard(ev, listId) {
  if (ev) ev.stopPropagation();
  const meta = (state.lists || []).find(x => x.id === listId && x.category === "liked");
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

async function loadLogs() {
  const res = await apiFetch("api/logs");
  if (!res.ok) return;
  const data = await res.json();
  logEntries = (data.entries || []).slice().reverse();
  renderLogs();
}

function renderLogs() {
  const lvl = document.getElementById("logLevelFilter").value;
  const q = document.getElementById("logSearchInput").value.toLowerCase();
  const filtered = logEntries.filter(e => {
    if (lvl !== "ALL" && e.level !== lvl) return false;
    if (q && !(e.message.toLowerCase().includes(q) || (e.details || "").toLowerCase().includes(q) || e.category.toLowerCase().includes(q))) return false;
    return true;
  });
  document.getElementById("logCountInfo").textContent = `${filtered.length} / ${logEntries.length}`;
  const stream = document.getElementById("logStream");
  if (filtered.length === 0) {
    stream.innerHTML = `<div style="color:var(--muted-foreground);padding:12px 0;">${escapeHtml(t("logEmpty"))}</div>`;
    return;
  }
  stream.innerHTML = filtered.map(e => `
    <div class="log-row">
      <span class="log-ts">${escapeHtml((e.timestamp || "").replace("T", " ").replace("Z", " UTC"))}</span>
      <span class="log-lvl ${escapeHtml(e.level)}">${escapeHtml(e.level)}</span>
      <span class="log-cat">[${escapeHtml(e.category)}]</span>
      <div class="log-msg">${escapeHtml(e.message)}${e.details ? `<span class="log-det">${escapeHtml(e.details)}</span>` : ""}</div>
    </div>
  `).join("");
}

async function clearLogs() {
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
    content = ordered.map(e => `${e.timestamp} [${e.level}] [${e.category}] ${e.message}${e.details ? " | " + e.details : ""}`).join("\n");
  }
  const blob = new Blob([content], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = `mdblist-sync-${new Date().toISOString().slice(0, 10)}.${ext}`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

async function init() {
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
