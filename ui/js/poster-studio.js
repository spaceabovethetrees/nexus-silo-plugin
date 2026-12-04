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

async function ensurePosterCatalogLoaded() {
  if (posterCatalog.loaded) return posterCatalog;
  if (posterCatalog.promise) return posterCatalog.promise;
  posterCatalog.promise = (async () => {
    try {
      const res = await apiFetch("api/poster/catalog");
      if (res.ok) {
        const data = await res.json();
        posterCatalog.builtin_poster_templates = Array.isArray(data?.builtin_poster_templates) ? data.builtin_poster_templates : [];
        posterCatalog.poster_fonts = Array.isArray(data?.poster_fonts) ? data.poster_fonts : [];
        posterCatalog.poster_emojis = Array.isArray(data?.poster_emojis) ? data.poster_emojis : [];
        posterCatalog.loaded = true;
      }
    } catch (_) {
    } finally {
      posterCatalog.promise = null;
    }
    return posterCatalog;
  })();
  return posterCatalog.promise;
}

function getAllPosterTemplates() {
  const seen = new Set();
  const list = [];
  const builtins = (Array.isArray(posterCatalog.builtin_poster_templates) && posterCatalog.builtin_poster_templates.length > 0)
    ? posterCatalog.builtin_poster_templates
    : (Array.isArray(state.builtin_poster_templates) ? state.builtin_poster_templates : []);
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
  if (Array.isArray(posterCatalog.poster_fonts) && posterCatalog.poster_fonts.length > 0) {
    return posterCatalog.poster_fonts;
  }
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
  if (Array.isArray(posterCatalog.poster_emojis) && posterCatalog.poster_emojis.length > 0) {
    return posterCatalog.poster_emojis;
  }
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
let activeProviderSubTab = "telegram";
const stripLoadTokens = { master: 0, studio: 0 };
const studioAutoSaveTimers = { master: null, studio: null };
let masterSiloRegenTimer = null;
let masterSiloRegenDirty = false;
let studioSiloSyncListId = null;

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


function applyPosterStudioTranslations() {
  setTextById("masterSettingsTitle", t("masterSettingsTitle"));
  setTextById("masterTabPoster", t("masterTabPoster"));
  setTextById("btnRegenerateAllPosters", t("regenAllPostersBtn"));
  setTextById("lblMasterPosterEnabled", t("masterPosterEnabledLbl"));

  setTextById("posterModalTitle", t("posterModalTitle"));
  setTextById("lblPosterText", t("posterTextLbl"));
  setTextById("lblPosterAutoTitle", t("posterAutoTitleLbl"));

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

function scheduleMasterSiloPosterRegenerate() {
  masterSiloRegenDirty = true;
  if (masterSiloRegenTimer) clearTimeout(masterSiloRegenTimer);
  masterSiloRegenTimer = setTimeout(() => {
    masterSiloRegenTimer = null;
    flushMasterSiloPosterRegenerate();
  }, 1500);
}

async function flushMasterSiloPosterRegenerate() {
  if (!masterSiloRegenDirty) return;
  masterSiloRegenDirty = false;
  if (masterSiloRegenTimer) {
    clearTimeout(masterSiloRegenTimer);
    masterSiloRegenTimer = null;
  }
  try {
    const regRes = await apiFetch("api/poster/regenerate", { method: "POST" });
    if (regRes.ok) {
      startJobPolling();
    }
  } catch (_) {}
}

async function persistStudioConfigNow(prefix, opts = {}) {
  const cfg = readStudioConfigFromControls(prefix);
  if (prefix === "master") {
    const ms = getMasterPosterSettings();
    const enabledChk = Boolean(document.getElementById("masterPosterEnabledDefault")?.checked);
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
    globalPosterEpoch++;
    patchAllActiveCardPosters();
    showSavedPill("masterSavedPill");
    if (opts.skipSiloSync !== true) {
      if (opts.immediateSiloSync) {
        masterSiloRegenDirty = true;
        flushMasterSiloPosterRegenerate();
      } else {
        scheduleMasterSiloPosterRegenerate();
      }
    }
    return;
  }

  if (activePosterListId === null) return;
  const listId = activePosterListId;
  const r = getRule(listId);
  const ms = getMasterPosterSettings();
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
  await saveRule(r, { skipRender: true });
  cardPosterVersion.set(listId, (cardPosterVersion.get(listId) || 0) + 1);
  preloadAndSwapCardPoster(listId, getCardPosterSrc(listId, r));
  patchVisibleCardsFromState();
  showSavedPill("posterSavedPill");
  if (r.enabled && opts.skipSiloSync !== true) {
    studioSiloSyncListId = listId;
    if (opts.immediateSiloSync) {
      studioSiloSyncListId = null;
      syncNow(listId);
    } else {
      scheduleRuleSync(listId);
    }
  }
}

function scheduleStudioAutoSave(prefix, immediate = false) {
  if (studioAutoSaveTimers[prefix]) {
    clearTimeout(studioAutoSaveTimers[prefix]);
    studioAutoSaveTimers[prefix] = null;
  }
  if (immediate) {
    persistStudioConfigNow(prefix, { immediateSiloSync: false });
    return;
  }
  studioAutoSaveTimers[prefix] = setTimeout(() => {
    studioAutoSaveTimers[prefix] = null;
    persistStudioConfigNow(prefix, { immediateSiloSync: false });
  }, 500);
}

function flushStudioAutoSaveOnClose(prefix) {
  if (studioAutoSaveTimers[prefix]) {
    clearTimeout(studioAutoSaveTimers[prefix]);
    studioAutoSaveTimers[prefix] = null;
    persistStudioConfigNow(prefix, { immediateSiloSync: true });
  } else if (prefix === "master" && masterSiloRegenDirty) {
    flushMasterSiloPosterRegenerate();
  } else if (prefix === "studio" && studioSiloSyncListId !== null) {
    const lid = studioSiloSyncListId;
    studioSiloSyncListId = null;
    const r = getRule(lid);
    if (r && r.enabled) scheduleRuleSync(lid);
  }
}

function markStudioDirty(prefix) {
  const ctx = studioCtx[prefix];
  const cfg = readStudioConfigFromControls(prefix);
  saveUnsavedDraft(prefix, cfg);
  ctx.currentTemplateId = UNSAVED_TEMPLATE_ID;
  populatePosterTemplateSelect(elByPrefix(prefix, "TemplateSelect"), UNSAVED_TEMPLATE_ID, prefix);
  updateTemplateToolbarUI(prefix);
  scheduleStudioAutoSave(prefix, false);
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
    scheduleStudioAutoSave(prefix, true);
    return;
  }
  const tpl = getAllPosterTemplates().find(x => x.id === val);
  if (!tpl) return;
  // Switching to a named template applies and saves immediately while keeping unsavedDraft intact for undo.
  ctx.currentTemplateId = tpl.id;
  applyConfigToControls(prefix, tpl.config);
  updateTemplateToolbarUI(prefix);
  refreshStudioPreview(prefix, true);
  scheduleStudioAutoSave(prefix, true);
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
  syncModalOpenBodyClass();
  refreshStudioPreview("studio", true);
  loadArtworkStrip("studio", listId, false);
  if (!posterCatalog.loaded) {
    ensurePosterCatalogLoaded().then(() => {
      const m = document.getElementById("posterModal");
      if (!m || !m.classList.contains("open") || activePosterListId !== listId) return;
      const curCfg = readStudioConfigFromControls("studio");
      populatePosterFontSelect(document.getElementById("studioFontSelect"), curCfg.font_family);
      populatePosterTemplateSelect(document.getElementById("studioTemplateSelect"), studioCtx.studio.currentTemplateId, "studio");
      refreshStudioPreview("studio", true);
    });
  }
}

function closePosterModal() {
  flushStudioAutoSaveOnClose("studio");
  closeEmojiPickerPopover();
  closeArtworkSearchPopover("studio");
  const modal = document.getElementById("posterModal");
  if (modal) modal.classList.remove("open");
  syncModalOpenBodyClass();
  activePosterListId = null;
  if (studioCtx.studio.timer) {
    clearTimeout(studioCtx.studio.timer);
    studioCtx.studio.timer = null;
  }
}

