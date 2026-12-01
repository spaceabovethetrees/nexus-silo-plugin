# Changelog

All notable changes to **Nexus - Silo Plugin** — Sync & Automate for Silo Server — are documented in this file.

## [Unreleased]

- **Master Settings Overhaul (`General`, `Poster Designer`, `TMDb`, `About`) (`v1.3.0-beta.5`):** Restructured Master Settings navigation with a dedicated `General` section, a new `TMDb` backdrop & Ken Burns settings panel, and an `About` panel featuring Nexus branding, dynamic version badge, quick links, architecture/license/personal-use notices, and acknowledgements across all 37 locales.
- **Optional TMDB v3 Integration (`?api_key=`), Textless Covers & 24h HD Backdrops with Ken Burns Dissolve:** Added optional `tmdb_api_key` in Silo plugin settings using TMDB v3 `?api_key=` authentication for local-cached textless covers (`iso_639_1 == null`) and a 24h-buffered pool of 30–50 curated `top_rated` / `popular` `w1280` backdrops with configurable slide interval (`5s–30s`, default `15s`), dissolve duration (`1s–10s`, default `5s`), and continuous dual-layer Ken Burns zoom (`Zoom Out 120% → 100%` default, `Zoom In`, `Off`).
- **Floating Twemoji Picker Popup, Safari Fix, ~55 Extra Emojis & `18`-Cover Smooth Shuffle Strip:** Expanded bundled `72×72` Twemoji PNGs to 132 with inline `data:image/png;base64,...` data-URLs (fixing Safari `[?]` placeholders), moved the emoji picker to a floating popover, unified placed-emoji chips beside `Clear all`, tightened right-column controls for zero-scroll editing, and expanded the bottom cover strip to 18 thumbnails with blink-free preloaded `Shuffle` and dynamic mode hints.

- **Silent Apple-Style Background Sync & Zero-Blink UI (`v1.3.0-beta.4`):** Fixed the stuck poster regeneration progress counter via coalesced background jobs and automatic completion polling, locked the session hero backdrop against cache-epoch re-rolls, and replaced full card re-renders with optimistic row patching and preloaded poster swaps.
- **Zero-Scroll Poster Studio Overhaul & Instant Template Undo Buffer:** Enlarged Master Settings and Collection Poster modals (`86vh–88vh`) with Templates at the top, a full-width 10-thumbnail bottom artwork bar, grouped 30-font `<optgroup>` categories (*Cinema & Display*, *Sans-Serif*, *Serif & Slab*), `10%–90%` cover blur, and instant template switching backed by an `Unsaved Template` (`localStorage`) undo buffer.
- **Full-Color Twemoji Studio & Nexus Emblem Opacity (`10%–100%`):** Bundled 77 static color Twemoji PNGs (`assets/emojis/*.png`) for crisp inline title emojis and up to 10 interactive draggable, scalable, and rotatable emoji layers (`Above text` / `Below text`), keeping the 20%-smaller pure-white Nexus emblem (with a `10%–100%` opacity slider) and status dot permanently on the top-most layer across all 37 languages.

- **Live Silo Poster Upload Fix & Startup Reconciliation (`v1.3.0-beta.3`):** Fixed `SyncAllEnabled` skipping custom poster uploads when collection items already matched (`+0, -0`), added non-blocking background poster reconciliation on startup and credential updates, surfaced upload errors with automatic retry flags, and renamed the card toggle to **Use Nexus Poster** across all 37 languages.
- **`Nexus Standard` Default Template & Overhauled Typography Engine:** Added **Nexus Standard** (`Bebas Neue`, uppercase white top-left typography with dynamic per-line auto-fit, strict word-boundary wrapping without mid-word breaks, editable min font size and letter spacing, blurred list cover artwork with `20%–80%` blur and `100%→20%` top-to-bottom dark grey gradient overlay), moved the **2× larger** Nexus emblem to bottom-right, and scaled the 75%-opacity status dot **5× larger** in bottom-left.
- **30 Bundled Google Fonts, Artwork Shuffle & Unified Controls (`max 10` User Templates):** Expanded bundled static Google Fonts to 30 families, added artwork **Shuffle** + click-mode toggle (*Use as Background* vs *Extract Colors*), and brought full parity to both **Master Settings** and **`EDIT POSTER`** with up to 10 saved user templates (`<Name> (User)`), trash-can deletion, and **Use this template as default**.

- **Nexus Poster Designer Engine (`1000×1500` Pure-Go Renderer):** Added embedded zero-dependency JPEG collection poster generation (`//go:embed assets/fonts/*.ttf`) featuring 9 bundled Google Fonts (`Montserrat`, `Bebas Neue`, `Oswald`, `Poppins`, `Anton`, `Barlow Condensed`, `Cormorant`, `Crimson Text`, `Open Sans`), 6 built-in presets, balanced line-wrapping, proportional auto-scaling with 44-character truncation, linear/radial/solid gradients, configurable vignette, crisp `graph-star` emblem, 75%-opacity status indicator dot (`Green` = active + auto-sync, `Blue` = active + manual sync, `Grey` = paused/inactive), and SHA-256 deduplicated uploads to Silo Server (`PUT /api/v2/admin/collections/{id}/poster` & `DELETE .../image?type=poster`).
- **Central Master Settings Modal:** Added a yellow `Settings` button in the header opening the modular Master Settings studio to configure global Nexus Poster defaults, preview live renders, and trigger a background regeneration across all active collections.
- **3-Column List Card & Large Poster Studio Modal:** Redesigned expanded list cards into a 3-column layout with a live 2:3 poster thumbnail, `EDIT POSTER` button, and per-collection quick toggles (*Generate Nexus poster*, *Auto-update poster when collection title changes*, *Use default template*), backed by a full-featured Poster Studio modal with artwork palette extraction (from up to 10 list posters) and custom reusable template management across all 37 languages.
- **Enlarged Nexus Header Brand Block:** Scaled up the `graph-star` brand icon (`46×46px`), locked `Nexus` and *Sync & Automate for Silo Server* side by side, and removed the legacy header description line.
- **Streamlined Header Actions & Readable Sync Status:** Shortened the header action labels to `Refresh MDBList` and `Sync active` across all 37 languages and improved spacing and typography for the live sync status/progress line.
- **Clean Two-Way Collection Description Sync:** Removed synthetic boilerplate collection descriptions in favor of clean two-way Silo ↔ Nexus description sync with upstream MDBList description fallback and placeholder preview.
- **Tightened Source-Available License & Solo-Developer Terms:** Strengthened `Nexus Source-Available License (v1.0)` in `LICENSE` and updated `README.md` to prohibit public forks, modifications, and derivative works, clarifying that Nexus is solo-developed with no Pull Requests accepted and feedback handled via GitHub Issues only.

## [1.2.0] - 2026-11-29

- **Rebrand to Nexus (`community.nexus`) & Dedicated Repository (`nexus-silo-plugin`):** Established **Nexus** (*Sync & Automate for Silo Server*) as a standalone plugin hub with new `nexus-*` multi-architecture release binaries, updated header branding, refreshed `banner.png`, and `Nexus Source-Available License (v1.0)`.
- **Clean Manifest & Localization Parity:** Updated all 37 locale files, manifest metadata, and diagnostic export/reporting endpoints for `spaceabovethetrees/nexus-silo-plugin`.

## [1.1.0] - 2026-11-28

- **MDBList Nexus 1.1.0 & Dedicated Repository (`silo-plugin-mdblist-nexus`):** Migrated the official upstream repository, multi-architecture release binaries (`mdblist-nexus-*`), issue tracker, and plugin catalog endpoints to `spaceabovethetrees/silo-plugin-mdblist-nexus`.
- **MDBList Nexus Source-Available License (v1.0):** Replaced the MIT license with the proprietary `MDBList Nexus Source-Available License (v1.0)` prohibiting unauthorized public forks, clones, and modified redistributions while keeping official releases free to use.
- **Compact Two-Column Header & `graph-star` Brand Icon:** Replaced the `MD` monogram badge with the Lucide `graph-star` inline SVG icon (`assets/graph-star.svg`) and aligned the action buttons and sync status flush-right alongside the title and subtitle (wrapping cleanly below `900px`), cutting header vertical height by more than half.
- **Updated MDBList Supporter Documentation Link:** Updated the Patron gate CTA button, footer link, `README.md`, and plugin catalog metadata to point directly to `https://docs.mdblist.com/docs/supporter`.
### Added
- **MY LISTS ↗ Quick Action:** Added a direct `MY LISTS ↗` button next to `DASHBOARD ↗` in the personal MDBList account header.
- **Inline Search, Discover & Like Lists Popover:** Replaced the modal button with a dedicated front-page section featuring live search-as-you-type, phonetic/fuzzy creator and list matching, compact 5-poster coverflows, `👍` popularity counters, and truncated descriptions with full hover tooltips.
- **Automatic Background Cover Backfill:** Added a non-blocking background worker that progressively fetches missing 5-poster coverflows across all lists on startup, credential save, and list refresh.
- **Zero-Query Discover & Persistent Multi-Like Popover:** Clicking the search input or switching between `Search Lists`, `By Creator`, `Top Lists`, and `Curated` immediately opens a taller (`78vh`) browse popover with real MDBList data and keeps it open with preserved scroll when liking/unliking multiple lists.
- **Smart Supporter vs. Free-Tier Detection & Store Positioning:** Added an automatic top warning banner for free-tier API keys (`1,000` requests/day) with quota throttling, expanded coverflow enrichment (up to 20 results) for Supporters, updated plugin catalog presentation details, and added a non-affiliation footer disclaimer.

## [1.0.7] - 2026-11-27 (Initial Public Release)

Initial public release of **MDBList Sync** for Silo Server, bringing automated, non-destructive collection synchronization from [MDBList](https://mdblist.com) into your local Silo libraries.

### Features

- **Full MDBList Coverage:** Sync private, unlisted, and public lists across Dynamic, AI, Static, Feed, Liked, and External categories (Movies, TV Shows, and mixed lists with automatic pagination) into dedicated Silo collections without touching existing collections.
- **Library Mapping, Custom Titles & Two-Way Descriptions:** Map each list to All Libraries or specific Movie and TV libraries, set custom collection names (with automatic collision fallback), and freely edit or clear collection descriptions in either Silo or the plugin UI.
- **Keep MDBList Order & Hide Empty Collections:** Optionally enable `Keep MDBList order` to mirror MDBList ranking inside Silo (up to Silo's 200-item ordering limit) and hide collections with `0` local matches until media arrives.
- **Flexible Sync Triggers:** Run manual full or single-list syncs, customize the scheduled interval (24h default, from manual-only up to 30m–24h), and automatically sync on `catalog.library.changed` media events.
- **Localized UI & Built-In Diagnostics:** Interface localized across all 37 Silo Server languages (matching Silo Light/Dark themes) with a 7-day rolling diagnostic log viewer, live API quota meter, and credential-anonymized GitHub issue reporting.
