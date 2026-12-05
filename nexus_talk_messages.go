package main

import (
	"fmt"
	"html"
	"strings"
)

// nexusTalkText returns a localized, HTML-ready Telegram bot message string.
// v1.6.0-beta.1 ships English bundles while keeping all bot strings keyed for future language sync.
func nexusTalkText(lang, key string, args ...any) string {
	_ = lang // Reserved for Settings -> UI & Language synchronization in future releases
	tmpl, ok := nexusTalkMessagesEN[key]
	if !ok {
		return key
	}
	if len(args) == 0 {
		return tmpl
	}
	return fmt.Sprintf(tmpl, args...)
}

var nexusTalkMessagesEN = map[string]string{
	// Pairing & verification
	"pair_welcome":          "🔗 <b>Paired with Nexus Talk</b>\nThis chat is now authorized for Nexus notifications, link requests, and sofa control.\n\nSend any IMDb, TMDb, Rotten Tomatoes, or Letterboxd link, or type /help.",
	"pair_group_welcome":    "🏠 <b>Household group paired with Nexus Talk</b>\nTip: Make sure Nexus is a <b>Group Admin</b> so shared links work without @mentioning the bot.",
	"pair_invalid_code":     "⚠️ Invalid or expired pairing code. Generate a new code in <b>Nexus → Settings → Providers → Telegram</b>.",
	"test_card":             "✨ <b>Nexus Talk 2-Way Test</b>\nTap <b>OK</b> below or reply <code>ok</code> to verify 2-way communication.",
	"test_btn_ok":           "OK",
	"test_verified_reply":   "✅ <b>2-Way Verification confirmed!</b> Nexus Talk is ready.",
	"test_verified_toast":   "2-Way Verification confirmed!",

	// Link preview card & actions
	"preview_in_silo":         "✅ <b>Already in Silo</b>",
	"preview_in_silo_quality": "✅ <b>Already in Silo</b> · %s",
	"preview_in_radarr":       "⏳ <b>Already queued in Radarr</b>",
	"preview_via_provider":  "via %s",
	"preview_tv_paused":     "📺 TV show automation via Sonarr is paused in this beta, so downloads are movies-only. You can still tap <b>/watchlist</b> to add it to MDBList.",
	"btn_download":          "/download",
	"btn_express":           "/express",
	"btn_watchlist":         "/watchlist",
	"btn_cancel":            "Cancel",

	// Preset chooser
	"choose_preset_prompt":  "🎛 <b>Choose quality preset for %s:</b>\nTap a preset button below or reply with its number/name.",
	"cancelled":             "✖️ Cancelled request for <b>%s</b>.",

	// Watchlist confirmation
	"watchlist_added":       "📌 Added <b>%s</b> to your MDBList Watchlist.",
	"watchlist_failed":      "⚠️ Could not add <b>%s</b> to MDBList Watchlist: %s",

	// Order lifecycle single-line emoji updates
	"status_searching":           "🔍 Searching for %s…",
	"status_fallback":            "⚠️ Could not find %s with the quality you requested — switched to %s…",
	"status_unavailable":         "⚠️ Could not find any matching release for %s.",
	"status_failed":              "❌ Download failed for %s (%s).",
	"status_downloading_started": "⬇️ Downloading <b>%s</b>%s…",
	"status_downloading":         "⏱️ %s · Est. ready %s",
	"status_ready":               "✅ %s is ready in Silo (delivered in %s)",
	"status_already_silo":         "✅ %s is already in Silo.",
	"status_already_silo_quality": "✅ %s is already in Silo (%s).",
	"status_already_radarr":       "⏳ %s is already in Radarr — searching/monitoring active.",

	// Post-download sofa control card
	"btn_keep":              "Keep",
	"btn_delete":            "Delete",
	"kept_confirmed":        "🔒 <b>%s</b> is protected — Watched Cleanup and Auto-expire will never delete it.",
	"keep_missing_tag":      "⚠️ Cannot mark <b>%s</b> as Keep because it is a read-only library title without a Nexus tag (<code>nexus-talk</code>).",
	"deleted_confirmed":     "🗑️ Deleted <b>%s</b> from Radarr and Silo.",
	"delete_missing_tag":    "⚠️ Refused to delete <b>%s</b> because it does not carry the internal <code>nexus-talk</code> tag.",
	"delete_failed":         "⚠️ Could not delete <b>%s</b>: %s",

	// Proactive Automate notifications
	"notify_automate_delivered": "✅ <b>%s</b> (%s) is ready in Silo",
	"notify_automate_failed":    "⚠️ Automate order failed for <b>%s</b> (%s): %s",
	"notify_deletion_warning":   "⏳ <b>Deletion warning:</b> <b>%s</b> is scheduled for cleanup (%s).",
	"notify_daily_summary":      "☀️ <b>Nexus Morning Summary</b>\n%s",

	// Errors & general replies
	"err_radarr_disabled":   "⚠️ Radarr is not enabled or configured in <b>Nexus → Settings → Providers → Radarr</b>.",
	"err_lookup_failed":     "⚠️ Could not resolve that link in Radarr/TMDb (%s).",
	"err_no_pending":        "Send an IMDb, TMDb, Rotten Tomatoes, or Letterboxd link first (or try <code>/search title</code>).",
	"prompt_search_title":   "🔍 What movie would you like to search for?",
	"prompt_express":        "⚡ Send a movie link or title for instant Express download:",
	"prompt_cancelled":      "✖️ Cancelled.",
	"run_choose_list":       "⚡ <b>Run Automate List</b>\nTap a list below to start an immediate pass:",
	"run_choose_list_quiet": "🌙 <b>Quiet Hours are active until %s</b> — scheduled runs are paused, or tap a list below to run manually now:",
	"run_no_lists":          "⚠️ No active Automate lists are currently enabled.",
	"help_text":             "🤖 <b>Nexus Talk Commands</b>\n• Paste any <b>IMDb</b>, <b>TMDb</b>, <b>Rotten Tomatoes</b>, or <b>Letterboxd</b> link (or append <code>express</code>) to preview or instant-download\n• <code>/search &lt;title&gt;</code> — Search movies (up to 10 results) or <code>/search list &lt;title&gt;</code>\n• <code>/express &lt;link or title&gt;</code> — Instant download with default preset\n• <code>/status</code> — Nexus, Radarr &amp; active order overview\n• <code>/lists</code> — Synced MDBList collections\n• <code>/jobs</code> — Active jobs &amp; next schedule\n• <code>/recent</code> — Recent deliveries\n• <code>/queue</code> — Live Nexus downloads &amp; ⚡ Force priority\n• <code>/run</code> — Trigger an Automate list pass interactively\n• <code>/presets</code> — Configured download presets\n• Swipe-reply <code>keep</code> or <code>delete</code> on any delivered poster card",
}

func escapeTelegramHTML(s string) string {
	return html.EscapeString(strings.TrimSpace(s))
}
