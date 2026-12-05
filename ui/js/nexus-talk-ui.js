let ntEditingPresetId = "";
let ntPresetMode = "existing";
let ntVerifyPollTimer = null;

function isNexusTalkCardVisible() {
  const tg = state && state.telegram;
  const nt = state && state.nexus_talk;
  return Boolean((tg && (tg.configured || tg.has_bot_token)) || (nt && Number(nt.item_count || 0) > 0));
}

function stopTelegramVerifyPoller() {
  if (ntVerifyPollTimer) {
    clearInterval(ntVerifyPollTimer);
    ntVerifyPollTimer = null;
  }
}

function syncTelegramVerifyPoller() {
  const modalOpen = Boolean(document.getElementById("masterSettingsModal")?.classList.contains("open"));
  const onTgPane = modalOpen && activeMasterTab === "providers" && activeProviderSubTab === "telegram";
  const tg = (state && state.telegram) || {};
  const needsPoll = onTgPane && Boolean(tg.configured) && (!tg.two_way_verified || (tg.authorized_chats || []).length === 0);
  if (!needsPoll) {
    stopTelegramVerifyPoller();
    return;
  }
  if (!ntVerifyPollTimer) {
    ntVerifyPollTimer = setInterval(async () => {
      if (document.hidden) return;
      try {
        await loadState(false, { skipJobPollKick: true });
        populateTelegramSettingsUI();
      } catch (_) {}
    }, 3000);
  }
}

function copyTelegramBotFatherCmd(cmd, btn) {
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(cmd).catch(() => {});
  }
  if (btn) {
    const prev = btn.textContent;
    btn.textContent = `✓ ${cmd}`;
    setTimeout(() => { btn.textContent = prev; }, 1600);
  }
}

function populateTelegramSettingsUI() {
  const tg = (state && state.telegram) || {};
  const connected = Boolean(tg.configured || tg.has_bot_token);

  const connBadge = document.getElementById("tgConnBadge");
  if (connBadge) {
    connBadge.classList.remove("conn-ok", "conn-err", "ok", "warn");
    if (connected) {
      connBadge.textContent = tg.bot_username ? `@${tg.bot_username}` : t("tgStatusConnected");
      connBadge.classList.add("conn-ok");
    } else {
      connBadge.textContent = t("tgStatusNotConnected");
    }
  }

  const logoLink = document.getElementById("btnTgDownloadLogo");
  if (logoLink) {
    logoLink.href = resolvePluginPath("api/telegram/logo");
  }

  const twoWayBadge = document.getElementById("tgTwoWayBadge");
  if (twoWayBadge) {
    twoWayBadge.classList.toggle("hidden", !connected);
    twoWayBadge.classList.remove("ok", "warn", "conn-ok", "verified-green");
    if (tg.two_way_verified) {
      twoWayBadge.textContent = `✓ ${t("tgTwoWayVerified")}`;
      twoWayBadge.classList.add("ok", "verified-green");
    } else if (tg.last_test_sent_at) {
      twoWayBadge.textContent = t("tgTwoWayPending");
      twoWayBadge.classList.add("warn");
    } else {
      twoWayBadge.textContent = t("tgTwoWayUnverified");
    }
  }

  const step3Status = document.getElementById("tgStep3VerifyStatus");
  const step3Dot = document.getElementById("tgStep3VerifyDot");
  const step3Text = document.getElementById("tgStep3VerifyText");
  if (step3Status && step3Dot && step3Text) {
    step3Status.classList.remove("verified", "pending");
    step3Dot.classList.remove("verified", "pending");
    if (tg.two_way_verified) {
      step3Status.classList.add("verified");
      step3Dot.classList.add("verified");
      step3Text.textContent = t("tgTwoWayVerified");
    } else if (tg.last_test_sent_at) {
      step3Status.classList.add("pending");
      step3Dot.classList.add("pending");
      step3Text.textContent = t("tgTwoWayPending");
    } else {
      step3Text.textContent = t("tgTwoWayUnverified");
    }
  }

  const form = document.getElementById("tgConnectForm");
  const idRow = document.getElementById("tgConnectedIdentityRow");
  const pairSec = document.getElementById("tgPairingSection");
  if (form) form.classList.toggle("hidden", connected);
  if (idRow) idRow.classList.toggle("hidden", !connected);
  if (pairSec) pairSec.classList.toggle("hidden", !connected);

  if (connected) {
    setTextById("tgBotUsernameText", tg.bot_username ? `@${tg.bot_username}` : "Nexus");
    const codeText = tg.pairing_code || "------";
    setTextById("tgPairingCodeText", codeText);

    const deepBtn = document.getElementById("tgDeepLinkBtn");
    if (deepBtn) {
      if (tg.deep_link) {
        deepBtn.href = tg.deep_link;
        deepBtn.classList.remove("hidden");
      } else {
        deepBtn.classList.add("hidden");
      }
    }
    const qrImg = document.getElementById("tgPairingQrImg");
    if (qrImg) {
      if (tg.deep_link) {
        const nextSrc = resolvePluginPath(`api/telegram/qr?c=${encodeURIComponent(codeText)}`);
        if (qrImg.getAttribute("data-code") !== codeText) {
          qrImg.setAttribute("data-code", codeText);
          qrImg.src = nextSrc;
        }
        qrImg.classList.remove("hidden");
      } else {
        qrImg.classList.add("hidden");
      }
    }

    const chatsList = document.getElementById("tgPairedChatsList");
    if (chatsList) {
      const chats = Array.isArray(tg.authorized_chats) ? tg.authorized_chats : [];
      if (chats.length === 0) {
        chatsList.innerHTML = `<div class="muted-empty-inline">${escapeHtml(t("tgNoPairedChats"))}</div>`;
      } else {
        chatsList.innerHTML = chats.map(ch => {
          const isGroup = ch.type === "group" || ch.type === "supergroup";
          const label = ch.title || (ch.username ? `@${ch.username}` : (ch.first_name || `Chat ${ch.chat_id}`));
          const typeBadge = isGroup ? t("tgChatTypeGroup") : t("tgChatTypePrivate");
          const adminBadge = isGroup && ch.bot_is_admin ? `<span class="badge ok">${escapeHtml(t("tgBotAdminBadge"))}</span>` : "";
          return `
            <div class="tg-chat-chip">
              <span class="badge">${escapeHtml(typeBadge)}</span>
              <span class="tg-chat-name">${escapeHtml(label)}</span>
              ${adminBadge}
              <button type="button" class="chip-del" onclick="removeTelegramChatUI(${Number(ch.chat_id)})" title="${escapeHtml(t("tgRemoveChatBtn"))}" aria-label="${escapeHtml(t("tgRemoveChatBtn"))}">×</button>
            </div>
          `;
        }).join("");
      }
    }
  }

  const errEl = document.getElementById("tgConnectError");
  if (errEl) {
    const rawErr = String(tg.last_error || "").trim();
    const lowErr = rawErr.toLowerCase();
    const isIdlePollTimeout = lowErr.includes("context deadline exceeded") ||
      lowErr.includes("timeout awaiting response headers") ||
      lowErr.includes("client.timeout exceeded");
    if (rawErr && !isIdlePollTimeout) {
      errEl.textContent = rawErr;
      errEl.classList.remove("hidden");
    } else {
      errEl.textContent = "";
      errEl.classList.add("hidden");
    }
  }
  syncTelegramVerifyPoller();
}

async function connectTelegramBotUI() {
  const input = document.getElementById("tgBotTokenInput");
  const btn = document.getElementById("btnTgConnect");
  const errEl = document.getElementById("tgConnectError");
  const token = String(input?.value || "").trim();
  if (!token) {
    if (errEl) {
      errEl.textContent = t("tgTokenRequiredErr");
      errEl.classList.remove("hidden");
    }
    return;
  }
  if (btn) btn.disabled = true;
  if (errEl) errEl.classList.add("hidden");
  try {
    const res = await apiFetch("api/telegram/connect", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ bot_token: token })
    });
    if (!res.ok) {
      throw new Error(await res.text());
    }
    if (input) input.value = "";
    await loadState(false, { skipJobPollKick: true });
    populateTelegramSettingsUI();
    render();
    showSavedPill("masterSavedPill");
  } catch (e) {
    if (errEl) {
      errEl.textContent = e.message || t("requestFailed");
      errEl.classList.remove("hidden");
    }
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function disconnectTelegramBotUI() {
  const btn = document.getElementById("btnTgDisconnect");
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/telegram/disconnect", { method: "POST" });
    if (!res.ok) throw new Error(await res.text());
    await loadState(false, { skipJobPollKick: true });
    populateTelegramSettingsUI();
    render();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function startTelegramPairingUI() {
  const btn = document.getElementById("btnTgNewPairCode");
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/telegram/pairing/start", { method: "POST" });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data && data.telegram) state.telegram = data.telegram;
    populateTelegramSettingsUI();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function removeTelegramChatUI(chatId) {
  try {
    const res = await apiFetch(`api/telegram/chats?chat_id=${encodeURIComponent(chatId)}`, { method: "DELETE" });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data && data.telegram) state.telegram = data.telegram;
    populateTelegramSettingsUI();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function sendTelegramTestMessageUI() {
  const btn = document.getElementById("btnTgSendTest");
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch("api/telegram/test", { method: "POST" });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data && data.telegram) state.telegram = data.telegram;
    populateTelegramSettingsUI();
    setActionStatus(`✓ ${t("tgTestSentNotice")}`, "ok", false);
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  } finally {
    if (btn) btn.disabled = false;
  }
}

// --- Settings -> Nexus Talk (Presets, /express Default, Notifications, Providers) ---

function setNtPresetMode(mode) {
  ntPresetMode = mode === "custom" ? "custom" : "existing";
  document.getElementById("ntPresetModeExisting")?.classList.toggle("active", ntPresetMode === "existing");
  document.getElementById("ntPresetModeCustom")?.classList.toggle("active", ntPresetMode === "custom");
  document.getElementById("ntPresetExistingFields")?.classList.toggle("hidden", ntPresetMode !== "existing");
  document.getElementById("ntPresetCustomFields")?.classList.toggle("hidden", ntPresetMode !== "custom");
}

function populateNtPresetDropdowns(preset = null) {
  const probe = typeof getEffectiveArrProbe === "function" ? getEffectiveArrProbe("radarr") : (state?.radarr?.probe || null);
  const profiles = (probe && Array.isArray(probe.quality_profiles)) ? probe.quality_profiles : [];
  const roots = (probe && Array.isArray(probe.root_folders)) ? probe.root_folders : [];
  const qualities = (probe && Array.isArray(probe.quality_options) && probe.quality_options.length > 0)
    ? probe.quality_options.map(q => q.name)
    : ["SDTV", "WEBDL-480p", "WEBRip-480p", "DVD", "Bluray-480p", "HDTV-720p", "WEBDL-720p", "WEBRip-720p", "Bluray-720p", "HDTV-1080p", "WEBDL-1080p", "WEBRip-1080p", "Bluray-1080p", "Remux-1080p", "HDTV-2160p", "WEBDL-2160p", "WEBRip-2160p", "Bluray-2160p", "Remux-2160p"];

  const defRoot = state?.radarr?.default_root_folder || (roots[0]?.path || "");
  const selRoot = preset?.root_folder || defRoot;
  const rootSel = document.getElementById("ntPresetRootSelect");
  if (rootSel) {
    const opts = roots.map(rf => `<option value="${escapeHtml(rf.path)}" ${rf.path === selRoot ? "selected" : ""}>${escapeHtml(rf.path)}</option>`);
    if (selRoot && !roots.some(rf => rf.path === selRoot)) {
      opts.unshift(`<option value="${escapeHtml(selRoot)}" selected>${escapeHtml(selRoot)}</option>`);
    }
    if (opts.length === 0) {
      opts.push(`<option value="">${escapeHtml(t("arrSelectPlaceholder"))}</option>`);
    }
    rootSel.innerHTML = opts.join("");
  }

  const defProfId = Number(preset?.radarr_profile_id || state?.radarr?.default_quality_profile_id || (profiles[0]?.id || 0));
  const exSel = document.getElementById("ntPresetExistingProfileSelect");
  if (exSel) {
    const opts = profiles.map(p => `<option value="${Number(p.id)}" ${Number(p.id) === defProfId ? "selected" : ""}>${escapeHtml(p.name)}</option>`);
    if (defProfId > 0 && !profiles.some(p => Number(p.id) === defProfId)) {
      opts.unshift(`<option value="${defProfId}" selected>#${defProfId}</option>`);
    }
    if (opts.length === 0) {
      opts.push(`<option value="0">${escapeHtml(t("arrSelectPlaceholder"))}</option>`);
    }
    exSel.innerHTML = opts.join("");
  }

  const copySel = document.getElementById("ntPresetCopyFromSelect");
  if (copySel) {
    const copyId = Number(preset?.copy_from_profile_id || 0);
    const opts = [`<option value="0">${escapeHtml(t("radarrProfileCopyNone"))}</option>`];
    for (const p of profiles) {
      opts.push(`<option value="${Number(p.id)}" ${Number(p.id) === copyId ? "selected" : ""}>${escapeHtml(p.name)}</option>`);
    }
    copySel.innerHTML = opts.join("");
  }

  const minSel = document.getElementById("ntPresetCustomMinSelect");
  const maxSel = document.getElementById("ntPresetCustomMaxSelect");
  const selMin = preset?.min_quality || (qualities.includes("WEBDL-1080p") ? "WEBDL-1080p" : qualities[0]);
  const selMax = preset?.max_quality || (qualities.includes("Bluray-2160p") ? "Bluray-2160p" : qualities[qualities.length - 1]);
  if (minSel) {
    minSel.innerHTML = qualities.map(q => `<option value="${escapeHtml(q)}" ${q === selMin ? "selected" : ""}>${escapeHtml(q)}</option>`).join("");
  }
  if (maxSel) {
    maxSel.innerHTML = qualities.map(q => `<option value="${escapeHtml(q)}" ${q === selMax ? "selected" : ""}>${escapeHtml(q)}</option>`).join("");
  }
}

function resetNexusTalkPresetForm() {
  ntEditingPresetId = "";
  const nameIn = document.getElementById("ntPresetNameInput");
  if (nameIn) nameIn.value = "";
  const upChk = document.getElementById("ntPresetAllowUpgradesChk");
  if (upChk) upChk.checked = true;
  setTextById("ntEditorTitle", t("ntAddPresetTitle"));
  document.getElementById("btnNtCancelPreset")?.classList.add("hidden");
  setNtPresetMode("existing");
  populateNtPresetDropdowns(null);
  setTextById("ntPresetSaveStatus", "");
}

function editNexusTalkPresetUI(presetId) {
  const presets = (state?.nexus_talk?.presets) || [];
  const p = presets.find(x => x.id === presetId);
  if (!p) return;
  ntEditingPresetId = p.id;
  const nameIn = document.getElementById("ntPresetNameInput");
  if (nameIn) nameIn.value = p.name || "";
  const upChk = document.getElementById("ntPresetAllowUpgradesChk");
  if (upChk) upChk.checked = Boolean(p.allow_upgrades);
  setTextById("ntEditorTitle", t("ntEditPresetTitle", { name: p.name }));
  document.getElementById("btnNtCancelPreset")?.classList.remove("hidden");
  setNtPresetMode(p.profile_mode || "existing");
  populateNtPresetDropdowns(p);
}

async function saveNexusTalkPresetUI() {
  const btn = document.getElementById("btnNtSavePreset");
  const statusEl = document.getElementById("ntPresetSaveStatus");
  const name = String(document.getElementById("ntPresetNameInput")?.value || "").trim();
  if (!name) {
    if (statusEl) {
      statusEl.textContent = t("ntPresetNameRequired");
      statusEl.className = "automate-test-detail err";
    }
    return;
  }
  const payload = {
    id: ntEditingPresetId,
    name,
    root_folder: String(document.getElementById("ntPresetRootSelect")?.value || "").trim(),
    profile_mode: ntPresetMode,
    radarr_profile_id: Number(document.getElementById("ntPresetExistingProfileSelect")?.value || 0),
    min_quality: String(document.getElementById("ntPresetCustomMinSelect")?.value || ""),
    max_quality: String(document.getElementById("ntPresetCustomMaxSelect")?.value || ""),
    copy_from_profile_id: Number(document.getElementById("ntPresetCopyFromSelect")?.value || 0),
    allow_upgrades: Boolean(document.getElementById("ntPresetAllowUpgradesChk")?.checked)
  };
  if (btn) btn.disabled = true;
  if (statusEl) {
    statusEl.textContent = "";
    statusEl.className = "automate-test-detail";
  }
  try {
    const res = await apiFetch("api/nexus-talk/presets", {
      method: ntEditingPresetId ? "PUT" : "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data.nexus_talk) state.nexus_talk = data.nexus_talk;
    if (data.radarr) state.radarr = data.radarr;
    resetNexusTalkPresetForm();
    renderNexusTalkPanel();
    showSavedPill("masterSavedPill");
  } catch (e) {
    if (statusEl) {
      statusEl.textContent = e.message || t("requestFailed");
      statusEl.className = "automate-test-detail err";
    }
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function deleteNexusTalkPresetUI(presetId) {
  try {
    const res = await apiFetch(`api/nexus-talk/presets?id=${encodeURIComponent(presetId)}`, { method: "DELETE" });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data.nexus_talk) state.nexus_talk = data.nexus_talk;
    if (data.radarr) state.radarr = data.radarr;
    if (ntEditingPresetId === presetId) resetNexusTalkPresetForm();
    renderNexusTalkPanel();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function moveNexusTalkPresetUI(presetId, delta) {
  const presets = (state?.nexus_talk?.presets || []).slice();
  const idx = presets.findIndex(p => p.id === presetId);
  const nextIdx = idx + delta;
  if (idx < 0 || nextIdx < 0 || nextIdx >= presets.length) return;
  const [moved] = presets.splice(idx, 1);
  presets.splice(nextIdx, 0, moved);
  try {
    const res = await apiFetch("api/nexus-talk/presets/reorder", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ids: presets.map(p => p.id) })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data.nexus_talk) state.nexus_talk = data.nexus_talk;
    renderNexusTalkPanel();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function saveNexusTalkDefaultPreset(presetId) {
  try {
    const res = await apiFetch("api/nexus-talk/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ default_preset_id: String(presetId || "") })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data.nexus_talk) state.nexus_talk = data.nexus_talk;
    renderNexusTalkPanel();
    showSavedPill("masterSavedPill");
  } catch (e) {
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

async function toggleNexusTalkPref(fieldKey) {
  const cur = (state?.nexus_talk?.notifications) || {};
  const nextVal = !Boolean(cur[fieldKey]);
  if (!state.nexus_talk) state.nexus_talk = { presets: [], max_presets: 10, default_preset_id: "", notifications: {} };
  if (!state.nexus_talk.notifications) state.nexus_talk.notifications = {};
  state.nexus_talk.notifications[fieldKey] = nextVal;
  renderNexusTalkSwitches();
  try {
    const res = await apiFetch("api/nexus-talk/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ notifications: { [fieldKey]: nextVal } })
    });
    if (!res.ok) throw new Error(await res.text());
    const data = await res.json();
    if (data.nexus_talk) state.nexus_talk = data.nexus_talk;
    renderNexusTalkSwitches();
    showSavedPill("masterSavedPill");
  } catch (e) {
    state.nexus_talk.notifications[fieldKey] = !nextVal;
    renderNexusTalkSwitches();
    setActionStatus(e.message || t("requestFailed"), "err", false);
  }
}

function renderNexusTalkSwitches() {
  const n = (state?.nexus_talk?.notifications) || {};
  const map = [
    ["swNtNotifyNew", n.notify_new_download !== false],
    ["swNtNotifyFailed", n.notify_failed !== false],
    ["swNtNotifyDelWarn", n.notify_deletion_warning !== false],
    ["swNtNotifyDaily", Boolean(n.notify_daily_summary)],
    ["swNtRespectQuiet", n.respect_quiet_hours !== false],
    ["swNtSilentStatus", n.silent_status_updates !== false],
    ["swNtSilentAll", Boolean(n.silent_all_messages)]
  ];
  for (const [id, on] of map) {
    const el = document.getElementById(id);
    if (el) {
      el.classList.toggle("on", on);
      el.setAttribute("aria-checked", String(on));
    }
  }
}

function setNexusTalkHistoryFilter(filter) {
  activeNexusTalkHistoryFilter = filter || "all";
  const btnMap = {
    all: "ntHistFilterAll",
    orders: "ntHistFilterOrders",
    deliveries: "ntHistFilterDeliveries",
    keep_delete: "ntHistFilterKeepDelete",
    commands: "ntHistFilterCommands"
  };
  for (const [key, id] of Object.entries(btnMap)) {
    document.getElementById(id)?.classList.toggle("active", activeNexusTalkHistoryFilter === key);
  }
  renderNexusTalkHistoryTab(false);
}

async function refreshNexusTalkHistoryTab() {
  await renderNexusTalkHistoryTab(true);
}

async function renderNexusTalkHistoryTab(forceRefresh = false) {
  if (typeof loadAndRenderLedgerEvents === "function") {
    await loadAndRenderLedgerEvents({
      module: "nexus_talk",
      category: activeNexusTalkHistoryFilter || "all",
      wrapId: "ntHistoryTableWrap",
      emptyKey: "ntHistoryEmpty",
      limit: 100,
      refresh: Boolean(forceRefresh),
      showModuleBadge: false
    });
  }
}

function switchNexusTalkSubTab(tab) {
  const allowed = ["presets", "notifications", "providers", "history"];
  const valid = allowed.includes(tab) ? tab : "presets";
  activeNexusTalkSubTab = valid;
  for (const k of allowed) {
    const cap = k.charAt(0).toUpperCase() + k.slice(1);
    const btn = document.getElementById(`ntSubTab${cap}`);
    const pane = document.getElementById(`ntPane${cap}`);
    const isAct = k === valid;
    if (btn) {
      btn.classList.toggle("active", isAct);
      btn.setAttribute("aria-selected", String(isAct));
    }
    if (pane) pane.classList.toggle("hidden", !isAct);
  }
  if (valid === "history") {
    renderNexusTalkHistoryTab(false);
  }
}

function renderNexusTalkPanel() {
  if (typeof renderFailSafeBanners === "function") {
    renderFailSafeBanners();
  }
  switchNexusTalkSubTab(activeNexusTalkSubTab);
  const tg = (state && state.telegram) || {};
  const nt = (state && state.nexus_talk) || { presets: [], max_presets: 10, default_preset_id: "", notifications: {} };
  const presets = Array.isArray(nt.presets) ? nt.presets : [];
  const maxPresets = Number(nt.max_presets || 10);

  const setupBadge = document.getElementById("ntSetupBadge");
  if (setupBadge) {
    setupBadge.classList.remove("ok", "warn", "conn-ok");
    if (tg.two_way_verified) {
      setupBadge.textContent = `✓ @${tg.bot_username || "Nexus"} · ${t("tgTwoWayVerified")}`;
      setupBadge.classList.add("ok");
    } else if (tg.configured) {
      setupBadge.textContent = `@${tg.bot_username || "Nexus"} · ${t("tgTwoWayUnverified")}`;
      setupBadge.classList.add("warn");
    } else {
      setupBadge.textContent = t("tgStatusNotConnected");
    }
  }

  setTextById("ntPresetCountBadge", `${presets.length} / ${maxPresets}`);

  const listEl = document.getElementById("ntPresetsList");
  if (listEl) {
    if (presets.length === 0) {
      listEl.innerHTML = `<div class="muted-empty-inline">${escapeHtml(t("ntNoPresetsYet"))}</div>`;
    } else {
      listEl.innerHTML = presets.map((p, idx) => {
        const isDef = p.id === nt.default_preset_id || (!nt.default_preset_id && idx === 0);
        const rawPresetName = p.profile_mode === "custom"
          ? `Nexus Talk - ${p.name}`
          : (p.radarr_profile_name || p.name || `#${p.radarr_profile_id}`);
        const modeBadge = `Preset: ${rawPresetName}`;
        return `
          <div class="nt-preset-row">
            <div class="nt-preset-main">
              <div class="nt-preset-title-line">
                <strong>${escapeHtml(p.name)}</strong>
                <span class="badge">${escapeHtml(modeBadge)}</span>
                ${isDef ? `<span class="badge ok">/express</span>` : ""}
              </div>
              <div class="nt-preset-meta">${escapeHtml(p.root_folder || state?.radarr?.default_root_folder || "—")}</div>
            </div>
            <div class="nt-preset-actions">
              <button type="button" class="sm" ${idx === 0 ? "disabled" : ""} onclick="moveNexusTalkPresetUI('${escapeHtml(p.id)}', -1)" title="Up">↑</button>
              <button type="button" class="sm" ${idx === presets.length - 1 ? "disabled" : ""} onclick="moveNexusTalkPresetUI('${escapeHtml(p.id)}', 1)" title="Down">↓</button>
              <button type="button" class="sm" onclick="editNexusTalkPresetUI('${escapeHtml(p.id)}')">${escapeHtml(t("ntEditBtn"))}</button>
              <button type="button" class="sm danger" onclick="deleteNexusTalkPresetUI('${escapeHtml(p.id)}')">${escapeHtml(t("ntDeleteBtn"))}</button>
            </div>
          </div>
        `;
      }).join("");
    }
  }

  const defSel = document.getElementById("ntJustDownloadDefaultSelect");
  if (defSel) {
    const opts = [`<option value="">${escapeHtml(t("ntJustDownloadAutoOpt"))}</option>`];
    for (const p of presets) {
      opts.push(`<option value="${escapeHtml(p.id)}" ${p.id === nt.default_preset_id ? "selected" : ""}>${escapeHtml(p.name)}</option>`);
    }
    defSel.innerHTML = opts.join("");
  }

  populateNtPresetDropdowns(ntEditingPresetId ? presets.find(x => x.id === ntEditingPresetId) : null);
  renderNexusTalkSwitches();

  const provEl = document.getElementById("ntProvidersList");
  if (provEl) {
    const providers = Array.isArray(state?.share_providers) ? state.share_providers : [];
    provEl.innerHTML = providers.map(pr => {
      const domains = Array.isArray(pr.domains) ? pr.domains.join(", ") : "";
      return `
        <div class="nt-provider-card">
          <div class="nt-provider-head">
            <strong>${escapeHtml(pr.name)}</strong>
            <span class="badge">${escapeHtml(domains)}</span>
          </div>
          ${pr.description ? `<div class="nt-provider-desc">${escapeHtml(pr.description)}</div>` : ""}
        </div>
      `;
    }).join("");
  }
}

// --- Pinned Dashboard "Nexus Talk" Card ---

function renderNexusTalkCard() {
  const libs = state.libraries || [];
  const rule = (state.rules && state.rules[NEXUS_TALK_LIST_ID]) || {
    list_id: NEXUS_TALK_LIST_ID,
    enabled: true,
    custom_title: "Nexus Talk",
    description: "",
    library_ids: libs.filter(x => x.type === "movies").map(x => x.id),
    sort_order: "added_desc",
    hide_when_empty: false,
    poster_text: "Nexus Talk",
    poster_auto_title: false
  };
  const nt = (state && state.nexus_talk) || {};
  const tg = (state && state.telegram) || {};
  const totalItems = Number(nt.item_count || rule.last_total_count || 0);
  const matchedItems = Number(rule.last_matched_count || 0);
  const pct = totalItems > 0 ? Math.round((matchedItems / totalItems) * 100) : 0;
  const siloColUrl = buildSiloCollectionsURL(rule.silo_collection_id);
  const isCardSyncing = syncingListIds.has(NEXUS_TALK_LIST_ID) || (state.job && state.job.running && state.job.kind === "sync");
  const freeTier = isFreeTierAccount();

  const posterEnabled = isPosterEnabled(rule);
  const posterAutoTitle = isPosterAutoTitle(rule);
  const posterUseDefault = isPosterUseDefault(rule);
  const posterPreviewSrc = getCardPosterSrc(NEXUS_TALK_LIST_ID, rule);

  const allSelected = (rule.library_ids || []).length === 0 || (rule.library_ids || []).length === libs.length;
  const menuRows = libs.map(lib => {
    const isChecked = (rule.library_ids || []).includes(lib.id);
    const libTag = lib.type === "movies" ? t("libMovieTag") : t("libTvTag");
    return `
      <div class="lib-opt" onclick="toggleLib(event, ${NEXUS_TALK_LIST_ID}, '${escapeHtml(lib.id)}')">
        <span class="chk">${isChecked ? "✓" : ""}</span>
        <span>${escapeHtml(lib.name)} (${escapeHtml(libTag)})</span>
      </div>
    `;
  }).join("");

  const statusBadge = (rule.last_sync_at || rule.silo_collection_id)
    ? `<span id="listStatusBadge-${NEXUS_TALK_LIST_ID}" class="badge matched">✓ ${escapeHtml(t("matchedRatio", { matched: matchedItems, total: totalItems, pct }))}</span>`
    : `<span id="listStatusBadge-${NEXUS_TALK_LIST_ID}" class="badge">${escapeHtml(t("awaitingFirstSync"))}</span>`;

  const botLabel = tg.bot_username ? `@${tg.bot_username}` : "Telegram";
  const posters = [];

  return `
    <div id="listCard-${NEXUS_TALK_LIST_ID}" data-list-id="${NEXUS_TALK_LIST_ID}" class="card list-card pinned-nexustalk enabled">
      <div class="list-top">
        <div class="list-top-main">
          <div id="listCoverflow-${NEXUS_TALK_LIST_ID}" data-posters="[]">${renderCoverflow(posters)}</div>
          <div class="list-top-info">
            <div class="list-title-row">
              <span class="list-name">Nexus Talk</span>
              <span class="badge pinned">🔒 ${escapeHtml(t("badgePinned"))}</span>
              <span class="badge nexustalk-badge">NEXUS TALK</span>
              ${siloColUrl ? `<a class="ext-link" href="${escapeHtml(siloColUrl)}" target="_blank" rel="noopener noreferrer">${escapeHtml(t("openInSilo"))}</a>` : ""}
              <span class="badge">${escapeHtml(t("mediaMovie"))} · ${totalItems.toLocaleString(currentLang)} ${escapeHtml(t("items"))}</span>
              ${statusBadge}
            </div>
            <div class="meta-line">${escapeHtml(t("ntPinnedCardDesc", { bot: botLabel }))}</div>
          </div>
        </div>
        <div class="list-top-right">
          <div class="list-card-actions">
            <button id="syncNowBtn-${NEXUS_TALK_LIST_ID}" class="sm" ${(isCardSyncing || freeTier) ? "disabled" : ""} onclick="syncNow(${NEXUS_TALK_LIST_ID})">${isCardSyncing ? `${spinnerHTML()} ` : ""}${escapeHtml(t("syncNow"))}</button>
            <button type="button" class="sm" onclick="openMasterSettingsModal('nexustalk')">${escapeHtml(t("settingsBtn"))}</button>
          </div>
        </div>
      </div>
      <div class="rule-panel">
        <div class="field-stack">
          <div class="field">
            <label id="lblNtCardCollectionName-${NEXUS_TALK_LIST_ID}">${escapeHtml(t("ntCollectionNameLabel"))}</label>
            <input type="text" class="full-width nt-locked-title-input" value="Nexus Talk" readonly disabled aria-readonly="true" />
          </div>
          <div class="field">
            <label for="descInput-${NEXUS_TALK_LIST_ID}">${escapeHtml(t("customDescLabel"))}</label>
            <textarea id="descInput-${NEXUS_TALK_LIST_ID}" class="desc-textarea" rows="3" placeholder="${escapeHtml(t("customDescPlaceholder"))}" oninput="scheduleCardFieldSave(${NEXUS_TALK_LIST_ID}, 'description', this.value)" onblur="flushCardFieldSave(${NEXUS_TALK_LIST_ID}, 'description', this.value)">${escapeHtml(sanitizeRuleDesc(rule.description || ""))}</textarea>
          </div>
        </div>

        <div class="poster-card-panel">
          <div id="posterThumbWrap-${NEXUS_TALK_LIST_ID}" class="poster-card-thumb-wrap${posterEnabled ? "" : " disabled"}">
            <img id="posterCardImg-${NEXUS_TALK_LIST_ID}" src="${posterPreviewSrc}" alt="" loading="lazy" />
          </div>
          <div class="poster-card-controls">
            <button type="button" class="primary edit-poster-btn" onclick="openPosterModal(${NEXUS_TALK_LIST_ID})">${escapeHtml(t("editPosterBtn"))}</button>
            <div class="toggles">
              <label><input type="checkbox" ${posterEnabled ? "checked" : ""} onchange="togglePosterCheck(${NEXUS_TALK_LIST_ID}, 'poster_enabled', this.checked)" /> ${escapeHtml(t("genPosterChk"))}</label>
              <label><input type="checkbox" ${posterAutoTitle ? "checked" : ""} onchange="togglePosterCheck(${NEXUS_TALK_LIST_ID}, 'poster_auto_title', this.checked)" /> ${escapeHtml(t("autoPosterTitleChk"))}</label>
              <label><input type="checkbox" ${posterUseDefault ? "checked" : ""} onchange="togglePosterCheck(${NEXUS_TALK_LIST_ID}, 'poster_use_default', this.checked)" /> ${escapeHtml(t("useDefaultTemplateChk"))}</label>
            </div>
          </div>
        </div>

        <div class="rule-right-col">
          <div class="field">
            <label>${escapeHtml(t("matchLibsLabel"))}</label>
            <div class="lib-dropdown" onclick="event.stopPropagation()">
              <button type="button" class="lib-trigger" onclick="toggleLibMenu(${NEXUS_TALK_LIST_ID})">
                <span id="libSummary-${NEXUS_TALK_LIST_ID}">${escapeHtml(getLibSummary(rule))}</span>
                <span class="dropdown-caret">▾</span>
              </button>
              <div id="libMenu-${NEXUS_TALK_LIST_ID}" class="lib-menu">
                <div class="lib-opt" onclick="selectAllLibs(event, ${NEXUS_TALK_LIST_ID})">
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
              <label><input type="checkbox" ${rule.hide_when_empty ? "checked" : ""} onchange="updateField(${NEXUS_TALK_LIST_ID}, 'hide_when_empty', this.checked)" /> ${escapeHtml(t("hideWhenEmpty"))}</label>
            </div>
          </div>
        </div>
      </div>
    </div>
  `;
}
