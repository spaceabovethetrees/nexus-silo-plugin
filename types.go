package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// FlexInt decodes JSON integers, quoted integer strings (e.g. "2026"), or null into int.
type FlexInt int

// UnmarshalJSON accepts integer literals, numeric strings, empty strings, or null.
func (f *FlexInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return err
		}
		*f = FlexInt(n)
		return nil
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return err
	}
	*f = FlexInt(n)
	return nil
}

// FlexBool decodes JSON booleans, 0/1 integers, boolean strings, or null into bool.
type FlexBool bool

// UnmarshalJSON accepts boolean literals, 0/1 integers, string forms, or null.
func (f *FlexBool) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = false
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "", "0", "false", "no":
			*f = false
			return nil
		case "1", "true", "yes":
			*f = true
			return nil
		default:
			b, err := strconv.ParseBool(s)
			if err != nil {
				return err
			}
			*f = FlexBool(b)
			return nil
		}
	}
	if bytes.Equal(trimmed, []byte("true")) || bytes.Equal(trimmed, []byte("false")) {
		*f = FlexBool(bytes.Equal(trimmed, []byte("true")))
		return nil
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err == nil {
		*f = FlexBool(n != 0)
		return nil
	}
	return json.Unmarshal(trimmed, (*bool)(f))
}

// WatchlistListID is the reserved sentinel ID used for the user's personal MDBList Watchlist.
const WatchlistListID = -1

// NexusTalkListID is the reserved sentinel ID used for the pinned Nexus Talk Silo collection.
const NexusTalkListID = -2

const (
	MaxNexusTalkPresets = 10
	MaxAutomateLists               = 15
	DefaultScheduleIntervalMinutes = 60
	DefaultAutomateDailyLimit      = 3
	MinAutomateDailyLimit          = 1
	MaxAutomateDailyLimit          = 10
	DefaultGlobalDailyLimit        = 10
	MinGlobalDailyLimit            = 1
	MaxGlobalDailyLimit            = 100
	DefaultMinFreeDiskGB           = 100
	DefaultSettleMinutes           = 25
	MinSettleMinutes               = 15
	MaxSettleMinutes               = 40
	MinPauseWindowMinutes          = 180
	MaxPauseWindowMinutes          = 540
	MaxAutomateReplacementsPerCycle = 25
	MaxAutomateHistoryEntries       = 250
	MaxRecentAutomateRuns           = 25
	AutomateTagLabel                = "nexus-automate"
	NexusTalkTagLabel               = "nexus-talk"
	ColdStartSecondsPerTitle        = 12 * 60 // 720s (12m/title) empirical baseline

	AutomateQuarantineReasonNotFound     = "not_found"
	AutomateQuarantineReasonImportFailed = "import_failed"

	AutomateMediaMovies = "movies"
	AutomateMediaShows  = "shows"
	AutomateMediaBoth   = "both"

	AutomateGetListOrder      = "list_order"
	AutomateGetRandom         = "random"
	AutomateGetIMDBDesc       = "imdb_desc"
	AutomateGetTMDBDesc       = "tmdb_desc"
	AutomateGetReleaseDesc    = "release_desc"
	AutomateGetReleaseAsc     = "release_asc"
	AutomateGetPopularityDesc = "popularity_desc"
	AutomateGetScoreDesc      = "score_desc"
	AutomateGetAddedDesc      = "added_desc"
	AutomateGetAddedAsc       = "added_asc"

	AutomateOrderStatusOrdered           = "ordered"
	AutomateOrderStatusSearching         = "searching"
	AutomateOrderStatusDownloading       = "downloading"
	AutomateOrderStatusImporting         = "importing"
	AutomateOrderStatusIndexing          = "indexing"
	AutomateOrderStatusComplete          = "complete"
	AutomateOrderStatusCompleteUnmatched = "complete_unmatched"
	AutomateOrderStatusPendingDelete     = "pending_delete"
	AutomateOrderStatusDeleted           = "deleted"
	AutomateOrderStatusUnavailable       = "unavailable"
	AutomateOrderStatusFailed            = "failed"
	AutomateOrderStatusReplaced          = "replaced"

	AutomateWatchedModeAdminOnly     = "admin_only"
	AutomateWatchedModeSingleProfile = "single_profile"
	AutomateWatchedModeAllProfiles   = "all_profiles"
)

// ArrQualityProfile describes a quality profile discovered from Radarr or Sonarr.
type ArrQualityProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// ArrQualityOption describes a selectable quality or quality group from Radarr's quality profile schema.
type ArrQualityOption struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	IsGroup bool   `json:"is_group,omitempty"`
}

// ArrRootFolder describes a root folder discovered from Radarr or Sonarr.
type ArrRootFolder struct {
	ID        int    `json:"id"`
	Path      string `json:"path"`
	FreeSpace int64  `json:"free_space,omitempty"`
}

// ArrServerConfig stores Radarr or Sonarr connection and default rule configuration.
type ArrServerConfig struct {
	Enabled                 bool                       `json:"enabled"`
	URL                     string                     `json:"url"`
	AllowInsecureSSL        bool                       `json:"allow_insecure_ssl"`
	APIKey                  string                     `json:"api_key,omitempty"`
	DefaultQualityProfileID int                        `json:"default_quality_profile_id"`
	DefaultRootFolder       string                     `json:"default_root_folder"`
	GlobalDailyMovieLimit   int                        `json:"global_daily_movie_limit,omitempty"`
	GlobalDailyShowLimit    int                        `json:"global_daily_show_limit,omitempty"`
	ProfileBuilder          *RadarrProfileBuildRequest `json:"profile_builder,omitempty"`
}

// ArrServerProbeResult stores read-only discovery metadata from Radarr or Sonarr.
type ArrServerProbeResult struct {
	Connected       bool                `json:"connected"`
	Version         string              `json:"version,omitempty"`
	AppName         string              `json:"app_name,omitempty"`
	UpdateAvailable bool                `json:"update_available,omitempty"`
	LatestVersion   string              `json:"latest_version,omitempty"`
	IndexedCount    int                 `json:"indexed_count"`
	HasNexusTag     bool                `json:"has_nexus_tag"`
	RootFolders     []ArrRootFolder     `json:"root_folders,omitempty"`
	QualityProfiles []ArrQualityProfile `json:"quality_profiles,omitempty"`
	QualityOptions  []ArrQualityOption  `json:"quality_options,omitempty"`
	CheckedAt       string              `json:"checked_at,omitempty"`
	Error           string              `json:"error,omitempty"`
}

// ArrServerPublicConfig exposes Radarr/Sonarr config to the UI without leaking the raw API key.
type ArrServerPublicConfig struct {
	Enabled                 bool                       `json:"enabled"`
	URL                     string                     `json:"url"`
	AllowInsecureSSL        bool                       `json:"allow_insecure_ssl"`
	HasAPIKey               bool                       `json:"has_api_key"`
	DefaultQualityProfileID int                        `json:"default_quality_profile_id"`
	DefaultRootFolder       string                     `json:"default_root_folder"`
	GlobalDailyMovieLimit   int                        `json:"global_daily_movie_limit,omitempty"`
	GlobalDailyShowLimit    int                        `json:"global_daily_show_limit,omitempty"`
	ProfileBuilder          *RadarrProfileBuildRequest `json:"profile_builder,omitempty"`
	Probe                   *ArrServerProbeResult      `json:"probe,omitempty"`
}

// SABnzbdServerConfig stores SABnzbd connection and locked 3-tier priority settings.
type SABnzbdServerConfig struct {
	Enabled           bool   `json:"enabled"`
	URL               string `json:"url"`
	AllowInsecureSSL  bool   `json:"allow_insecure_ssl,omitempty"`
	APIKey            string `json:"api_key,omitempty"`
	ThreeTierPriority *bool  `json:"three_tier_priority,omitempty"`
}

// IsThreeTierPriorityEnabled returns whether the locked High -> Normal -> Low priority tiering is enabled (ON by default).
func (c SABnzbdServerConfig) IsThreeTierPriorityEnabled() bool {
	return c.ThreeTierPriority == nil || *c.ThreeTierPriority
}

// SABnzbdProbeResult stores live version and queue diagnostics from SABnzbd.
type SABnzbdProbeResult struct {
	Connected    bool   `json:"connected"`
	URL          string `json:"url,omitempty"`
	Version      string `json:"version,omitempty"`
	QueuePaused  bool   `json:"queue_paused,omitempty"`
	QueueCount   int    `json:"queue_count,omitempty"`
	PausedCount  int    `json:"paused_count,omitempty"`
	Speed        string `json:"speed,omitempty"`
	SizeLeft     string `json:"size_left,omitempty"`
	CheckedAt    string `json:"checked_at,omitempty"`
	Error        string `json:"error,omitempty"`
}

// SABnzbdPublicConfig exposes SABnzbd config to the UI without leaking the API key.
type SABnzbdPublicConfig struct {
	Enabled           bool                `json:"enabled"`
	URL               string              `json:"url"`
	AllowInsecureSSL  bool                `json:"allow_insecure_ssl"`
	HasAPIKey         bool                `json:"has_api_key"`
	ThreeTierPriority bool                `json:"three_tier_priority"`
	Probe             *SABnzbdProbeResult `json:"probe,omitempty"`
}

// AutomateFailSafeStatus describes the 3-provider activation gate and cross-service pause state.
type AutomateFailSafeStatus struct {
	Active             bool     `json:"active"`
	AutomateReady      bool     `json:"automate_ready"`
	Reason             string   `json:"reason,omitempty"`
	MissingProviders   []string `json:"missing_providers,omitempty"`
	UnhealthyProviders []string `json:"unhealthy_providers,omitempty"`
	PausedNexusJobs    int      `json:"paused_nexus_jobs,omitempty"`
	LastChangedAt      string   `json:"last_changed_at,omitempty"`
}

// AutomateOrderEntry tracks a live movie/series order placed by Nexus Automate for rolling 24h quota enforcement.
type AutomateOrderEntry struct {
	TMDBID    int    `json:"tmdb_id"`
	MediaType string `json:"media_type,omitempty"`
	Title     string `json:"title,omitempty"`
	Year      int    `json:"year,omitempty"`
	OrderedAt string `json:"ordered_at"`
	Outcome   string `json:"outcome,omitempty"` // "", "complete", "unavailable", "failed", "deleted"
	CycleID   string `json:"cycle_id,omitempty"`
}

// AutomateQuarantineEntry tracks persistent 2-tier cooldown/quarantine state for unavailable or import-failed titles.
type AutomateQuarantineEntry struct {
	Key             string `json:"key"`
	MediaType       string `json:"media_type"`
	TMDBID          int    `json:"tmdb_id"`
	Title           string `json:"title,omitempty"`
	Year            int    `json:"year,omitempty"`
	SourceListID    int    `json:"source_list_id,omitempty"`
	SourceListTitle string `json:"source_list_title,omitempty"`
	Reason          string `json:"reason"` // "not_found" | "import_failed"
	Strikes         int    `json:"strikes"`
	LastAttemptAt   string `json:"last_attempt_at"`
	CooldownUntil   string `json:"cooldown_until"`
	ReleaseDate     string `json:"release_date,omitempty"`
}

// AutomateOrderRecord persists full lifecycle tracking for an individual Nexus Automate order.
type AutomateOrderRecord struct {
	ID                  string  `json:"id"`
	CycleID             string  `json:"cycle_id,omitempty"`
	ListID              int     `json:"list_id"`
	AutomateID          int     `json:"automate_id"`
	OwnerTag            string  `json:"owner_tag,omitempty"` // "nexus-automate" or "nexus-talk"
	MediaType           string  `json:"media_type,omitempty"` // "movie" or "series"
	Title               string  `json:"title"`
	Year                int     `json:"year,omitempty"`
	TMDBID              int     `json:"tmdb_id"`
	TVDBID              int     `json:"tvdb_id,omitempty"`
	IMDBID              string  `json:"imdb_id,omitempty"`
	SeasonNumber        int     `json:"season_number,omitempty"`
	EpisodeNumber       int     `json:"episode_number,omitempty"`
	RadarrMovieID       int     `json:"radarr_movie_id,omitempty"`
	SonarrSeriesID      int     `json:"sonarr_series_id,omitempty"`
	SiloContentID       string  `json:"silo_content_id,omitempty"`
	Status              string  `json:"status"`
	StatusDetail        string  `json:"status_detail,omitempty"`
	FailureReason       string  `json:"failure_reason,omitempty"`
	ProgressPct         float64 `json:"progress_pct,omitempty"`
	TimeLeft            string  `json:"time_left,omitempty"`
	SizeBytes           int64   `json:"size_bytes,omitempty"`
	Attempt             int     `json:"attempt,omitempty"`
	ReplacedFromTMDBID  int     `json:"replaced_from_tmdb_id,omitempty"`
	ReleaseDate         string  `json:"release_date,omitempty"`
	SearchRetryCount    int     `json:"search_retry_count,omitempty"`
	LastSearchRetryAt   string  `json:"last_search_retry_at,omitempty"`
	BlocklistRetryCount int     `json:"blocklist_retry_count,omitempty"`
	SearchDoneAt        string  `json:"search_done_at,omitempty"`
	LastQueueBytesLeft  float64 `json:"last_queue_bytes_left,omitempty"`
	LastQueueProgressAt string  `json:"last_queue_progress_at,omitempty"`
	ImportingSince      string  `json:"importing_since,omitempty"`
	IndexingSince       string  `json:"indexing_since,omitempty"`
	SiloScanSent        bool    `json:"silo_scan_sent,omitempty"`
	DeliveredAt         string  `json:"delivered_at,omitempty"`
	BaselineSnapshotted bool    `json:"baseline_snapshotted,omitempty"`
	BaselineWatched     bool    `json:"baseline_watched,omitempty"`
	BaselineWatchedAt   string  `json:"baseline_watched_at,omitempty"`
	QualityName         string  `json:"quality_name,omitempty"`
	QualityTier         string  `json:"quality_tier,omitempty"`
	WatchedSatisfiedAt         string  `json:"watched_satisfied_at,omitempty"`
	DeleteEligibleAt           string  `json:"delete_eligible_at,omitempty"`
	NexusTalkRequest           bool    `json:"nexus_talk_request,omitempty"`
	NexusTalkChatID            int64   `json:"nexus_talk_chat_id,omitempty"`
	NexusTalkPresetID          string  `json:"nexus_talk_preset_id,omitempty"`
	NexusTalkPresetName        string  `json:"nexus_talk_preset_name,omitempty"`
	NexusTalkRequestedQuality  string  `json:"nexus_talk_requested_quality,omitempty"`
	NexusTalkLastStage         string  `json:"nexus_talk_last_stage,omitempty"`
	NexusTalkDownloadStartedAt string  `json:"nexus_talk_download_started_at,omitempty"`
	NexusTalkDownloadNotified  bool    `json:"nexus_talk_download_notified,omitempty"`
	NexusTalkETASent           bool    `json:"nexus_talk_eta_sent,omitempty"`
	NexusTalkFallbackNotified  bool    `json:"nexus_talk_fallback_notified,omitempty"`
	NexusTalkMessageID         int64   `json:"nexus_talk_message_id,omitempty"`
	ProtectedKeep              bool    `json:"protected_keep,omitempty"`
	DownloadID                 string  `json:"download_id,omitempty"`
	DownloadClient             string  `json:"download_client,omitempty"`
	SABnzbdStatus              string  `json:"sabnzbd_status,omitempty"`
	SABnzbdQueuePos            int     `json:"sabnzbd_queue_pos,omitempty"`
	SABnzbdPriority            string  `json:"sabnzbd_priority,omitempty"`
	SABnzbdETA                 string  `json:"sabnzbd_eta,omitempty"`
	SABnzbdStage               string  `json:"sabnzbd_stage,omitempty"`
	StallTimerPaused           bool    `json:"stall_timer_paused,omitempty"`
	PausedByFailSafe           bool    `json:"paused_by_failsafe,omitempty"`
	OrderedAt                  string  `json:"ordered_at"`
	UpdatedAt                  string  `json:"updated_at"`
	CompletedAt                string  `json:"completed_at,omitempty"`
}

// AutomateQualityTierTiming stores compact EMA delivery metrics for a quality tier.
type AutomateQualityTierTiming struct {
	SampleCount        int     `json:"sample_count"`
	EMASecondsPerTitle float64 `json:"ema_seconds_per_title"`
	AvgSizeBytes       int64   `json:"avg_size_bytes,omitempty"`
}

// AutomateListTimingRollup stores compact per-list delivery timing metrics.
type AutomateListTimingRollup struct {
	ListID                 int     `json:"list_id"`
	LastJobDurationSeconds float64 `json:"last_job_duration_seconds"`
	LastJobTitles          int     `json:"last_job_titles"`
	EMASecondsPerTitle     float64 `json:"ema_seconds_per_title"`
	CompletedJobs          int     `json:"completed_jobs"`
	SampleCount            int     `json:"sample_count"`
	UpdatedAt              string  `json:"updated_at,omitempty"`
}

// AutomateTimingArchive persists compact EMA delivery timing metrics across restarts.
type AutomateTimingArchive struct {
	GlobalAvgSecondsPerTitle float64                              `json:"global_avg_seconds_per_title"`
	SampleCount              int                                  `json:"sample_count"`
	Lists                    map[int]*AutomateListTimingRollup    `json:"lists,omitempty"`
	QualityTiers             map[string]*AutomateQualityTierTiming `json:"quality_tiers,omitempty"`
}

// AutomateListRuntimeInfo exposes live quota, completion, timing, and status details per Automate list.
type AutomateListRuntimeInfo struct {
	QuotaUsed24h             int                   `json:"quota_used_24h"`
	DailyLimit               int                   `json:"daily_limit"`
	CompleteTodayCount       int                   `json:"complete_today_count"`
	ActiveCount              int                   `json:"active_count"`
	PendingDeleteCount       int                   `json:"pending_delete_count,omitempty"`
	ReplacementsCount        int                   `json:"replacements_count,omitempty"`
	NextQuotaResetAt         string                `json:"next_quota_reset_at,omitempty"`
	ExhaustedCandidates      bool                  `json:"exhausted_candidates,omitempty"`
	LatestStatusMessage      string                `json:"latest_status_message,omitempty"`
	BannerStatus             string                `json:"banner_status,omitempty"`
	BannerProgressPct        float64               `json:"banner_progress_pct,omitempty"`
	IsCurrentPacerList       bool                  `json:"is_current_pacer_list,omitempty"`
	NextPacerAt              string                `json:"next_pacer_at,omitempty"`
	EstimatedSecondsPerTitle float64               `json:"estimated_seconds_per_title,omitempty"`
	LastJobDurationSeconds   float64               `json:"last_job_duration_seconds,omitempty"`
	LastJobTitles            int                   `json:"last_job_titles,omitempty"`
	PendingCarryOver         bool                  `json:"pending_carry_over,omitempty"`
	Orders                   []AutomateOrderRecord `json:"orders,omitempty"`
}

// AutomateGlobalConfig stores global Automate pacing, Quiet Hours, Keep & Expire, and disk-space safety settings.
type AutomateGlobalConfig struct {
	PauseEnabled        bool   `json:"pause_enabled"`
	PauseStartLocal     string `json:"pause_start_local,omitempty"`     // "HH:MM"
	PauseEndLocal       string `json:"pause_end_local,omitempty"`       // "HH:MM"
	StartHour           int    `json:"start_hour"`                      // 0..23
	DurationHours       int    `json:"duration_hours"`                  // 3..9
	SettleMinutes       int    `json:"settle_minutes,omitempty"`        // legacy backward-compat
	MinFreeDiskGB       *int   `json:"min_free_disk_gb,omitempty"`      // default 100, 0 = disabled
	MinKeepDays         int    `json:"min_keep_days"`                   // 0 = Off, 1..7 days
	UnwatchedExpireDays int    `json:"unwatched_expire_days"`           // 0 = Off, 7, 14, 21, 30 days
}

// AutomatePacerState persists multi-list sequential adaptive pacing state across restarts.
type AutomatePacerState struct {
	CurrentListID               int            `json:"current_list_id,omitempty"`
	CurrentCycleID              string         `json:"current_cycle_id,omitempty"`
	ListStartedAt               string         `json:"list_started_at,omitempty"`
	SettleDeadlineAt            string         `json:"settle_deadline_at,omitempty"`
	NextListEligibleAt          string         `json:"next_list_eligible_at,omitempty"`
	LastRunListID               int            `json:"last_run_list_id,omitempty"`
	DiskGuardBlocked            bool           `json:"disk_guard_blocked,omitempty"`
	DiskGuardDetail             string         `json:"disk_guard_detail,omitempty"`
	ActiveCycleReplacements     map[string]int `json:"active_cycle_replacements,omitempty"`
	LastAdaptiveEstimateSec     float64        `json:"last_adaptive_estimate_sec,omitempty"`
	ActiveEstimatedRemainingSec float64        `json:"active_estimated_remaining_sec,omitempty"`
	LastActiveWindowDay         string         `json:"last_active_window_day,omitempty"`
	QuietHoursActiveTracked     *bool          `json:"quiet_hours_active_tracked,omitempty"`
}

// AutomateJobForecastItem represents a projected upcoming Automate run in the 48h schedule queue.
type AutomateJobForecastItem struct {
	ListID               int     `json:"list_id"`
	AutomateID           int     `json:"automate_id"`
	ListName             string  `json:"list_name"`
	ScheduledAt          string  `json:"scheduled_at"`
	Priority             int     `json:"priority"`
	CarryOver            bool    `json:"carry_over,omitempty"`
	EstimatedDownloads   int     `json:"estimated_downloads"`
	PendingDeletions     int     `json:"pending_deletions,omitempty"`
	EstimatedDurationSec float64 `json:"estimated_duration_sec,omitempty"`
	Reason               string  `json:"reason,omitempty"`
	DailyLimit           int     `json:"daily_limit,omitempty"`
	UserPriorityRank     int     `json:"user_priority_rank,omitempty"`
	PriorityScore        float64 `json:"priority_score,omitempty"`
	PriorityReason       string  `json:"priority_reason,omitempty"`
	PriorityLabel        string  `json:"priority_label,omitempty"`
}

// AutomateJobCompletedItem summarizes a completed or recently failed Automate list job in the last 24h.
type AutomateJobCompletedItem struct {
	RunID        string `json:"run_id"`
	ListID       int    `json:"list_id"`
	ListName     string `json:"list_name"`
	Trigger      string `json:"trigger"`
	Status       string `json:"status"`
	OrderedCount int    `json:"ordered_count"`
	Summary      string `json:"summary,omitempty"`
	StartedAt    string `json:"started_at"`
	FinishedAt   string `json:"finished_at,omitempty"`
	DurationMs   int64  `json:"duration_ms,omitempty"`
}

// AutomateJobForecast aggregates the next immediate job and 48h dynamic upcoming job queue.
type AutomateJobForecast struct {
	GeneratedAt       string                     `json:"generated_at"`
	TotalDemandPerDay int                        `json:"total_demand_per_day"`
	GlobalDailyLimit  int                        `json:"global_daily_limit"`
	FairShareActive   bool                       `json:"fair_share_active"`
	NextJob           *AutomateJobForecastItem   `json:"next_job,omitempty"`
	Jobs              []AutomateJobForecastItem  `json:"jobs"`
	Completed24h      []AutomateJobCompletedItem `json:"completed_24h,omitempty"`
	Quarantined       []AutomateQuarantineEntry  `json:"quarantined,omitempty"`
}

// SiloProfileRef describes a discovered Silo user profile for watched-status cleanup.
type SiloProfileRef struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	ProfileID   string `json:"profile_id"`
	ProfileName string `json:"profile_name"`
	IsPrimary   bool   `json:"is_primary"`
	IsChild     bool   `json:"is_child"`
	SameAccount bool   `json:"same_account"`
}

// AutomateWatchedSettings configures global household watched-detection and grace-period cleanup rules.
type AutomateWatchedSettings struct {
	Mode               string `json:"mode"`                           // "admin_only", "single_profile", "all_profiles"
	SelectedProfileID  string `json:"selected_profile_id,omitempty"`
	GracePeriodHours   int    `json:"grace_period_hours"`             // legacy hours field, kept synced
	GracePeriodMinutes int    `json:"grace_period_minutes"`           // 0, 5, 10, 15, 20, 30, 45, 60, 120, 180, 360, 720, 1440, 2880, 4320
}

// DateTimeSettings configures global timezone and Radarr-style date/time presentation.
type DateTimeSettings struct {
	Timezone          string `json:"timezone"`            // "auto" default, or IANA timezone e.g. "Europe/Copenhagen"
	FirstDayOfWeek    string `json:"first_day_of_week"`   // "monday" default | "sunday"
	TimeFormat        string `json:"time_format"`         // "24h" default | "12h"
	ShortDateFormat   string `json:"short_date_format"`   // "DD/MM/YYYY" default, "DD.MM.YYYY", "YYYY-MM-DD", "MM/DD/YYYY", "DD MMM YYYY", "MMM D YYYY"
	LongDateFormat    string `json:"long_date_format"`    // "dddd, D MMMM, YYYY" default | "dddd, MMMM D, YYYY"
	ShowRelativeDates bool   `json:"show_relative_dates"` // default true
}

// AutomateHistoryEntry records a persistent Automate action for the History tab.
type AutomateHistoryEntry struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Kind      string `json:"kind"` // "ordered", "replaced", "watched_cleanup", "watchdog", "failed", "unavailable"
	ListID    int    `json:"list_id,omitempty"`
	ListName  string `json:"list_name,omitempty"`
	Title     string `json:"title,omitempty"`
	Year      int    `json:"year,omitempty"`
	TMDBID    int    `json:"tmdb_id,omitempty"`
	Detail    string `json:"detail"`
}

// AutomateCandidatePreview describes a candidate movie returned by read-only candidate preview.
type AutomateCandidatePreview struct {
	TMDBID      int     `json:"tmdb_id"`
	IMDBID      string  `json:"imdb_id,omitempty"`
	Title       string  `json:"title"`
	Year        int     `json:"year,omitempty"`
	MediaType   string  `json:"media_type"`
	IMDbRating  float64 `json:"imdb_rating,omitempty"`
	Votes       int64   `json:"votes,omitempty"`
	Score       float64 `json:"score,omitempty"`
	ReleaseDate string  `json:"release_date,omitempty"`
}

// WatchdogReport summarizes a 24/7 Watchdog self-healing reconciliation pass.
type WatchdogReport struct {
	Timestamp       string   `json:"timestamp"`
	Trigger         string   `json:"trigger"`
	ReconciledCount int      `json:"reconciled_count"`
	OrphansDeleted  int      `json:"orphans_deleted"`
	LocksCleared    int      `json:"locks_cleared"`
	AdoptedCount    int      `json:"adopted_count,omitempty"`
	ReleasedCount   int      `json:"released_count,omitempty"`
	ReassignedCount int      `json:"reassigned_count,omitempty"`
	Actions         []string `json:"actions,omitempty"`
	Error           string   `json:"error,omitempty"`
}

// TagReconcileReport summarizes Radarr/Sonarr managed-tag discovery and ownership release.
type TagReconcileReport struct {
	Checked         bool     `json:"checked"`
	AdoptedCount    int      `json:"adopted_count"`
	ReleasedCount   int      `json:"released_count"`
	ReassignedCount int      `json:"reassigned_count"`
	Actions         []string `json:"actions,omitempty"`
}

// AutomateTaggedMovie represents a verified nexus-automate movie in Radarr belonging to an Automate list.
type AutomateTaggedMovie struct {
	RadarrMovieID int    `json:"radarr_movie_id"`
	TMDBID        int    `json:"tmdb_id"`
	Title         string `json:"title"`
	Year          int    `json:"year,omitempty"`
}

// AutomateListRunResult summarizes a single list's outcome during an Automate execution cycle.
type AutomateListRunResult struct {
	ListID            int      `json:"list_id"`
	AutomateID        int      `json:"automate_id"`
	ListName          string   `json:"list_name"`
	OrderedCount      int      `json:"ordered_count"`
	TargetCount       int      `json:"target_count,omitempty"`
	DeliveredCount    int      `json:"delivered_count,omitempty"`
	InProgressCount   int      `json:"in_progress_count,omitempty"`
	DeletedCount      int      `json:"deleted_count,omitempty"`
	ReplacementsCount int      `json:"replacements_count,omitempty"`
	UnmatchedCount    int      `json:"unmatched_count,omitempty"`
	FailedCount       int      `json:"failed_count,omitempty"`
	OrderedTitles     []string `json:"ordered_titles,omitempty"`
	SkippedInSilo     int      `json:"skipped_in_silo,omitempty"`
	SkippedInArr      int      `json:"skipped_in_arr,omitempty"`
	SkippedQuota      int      `json:"skipped_quota,omitempty"`
	SkippedSonarr     int      `json:"skipped_sonarr,omitempty"`
	SkippedInvalid    int      `json:"skipped_invalid,omitempty"`
	SkippedUnreleased int      `json:"skipped_unreleased,omitempty"`
	QuotaUsed24h      int      `json:"quota_used_24h"`
	DailyLimit        int      `json:"daily_limit"`
	SkipReason        string   `json:"skip_reason,omitempty"`
	SkipDetail        string   `json:"skip_detail,omitempty"`
	StartedAt         string   `json:"started_at,omitempty"`
	EndedAt           string   `json:"ended_at,omitempty"`
	StatusTone        string   `json:"status_tone,omitempty"` // "success", "warning", "error", "in_progress"
	Error             string   `json:"error,omitempty"`
}

// AutomateRunSummary captures the latest Automate execution summary for UI display and persistence.
type AutomateRunSummary struct {
	RunID             string                  `json:"run_id,omitempty"`
	Timestamp         string                  `json:"timestamp"`
	StartedAt         string                  `json:"started_at,omitempty"`
	EndedAt           string                  `json:"ended_at,omitempty"`
	Trigger           string                  `json:"trigger"`
	TotalOrdered      int                     `json:"total_ordered"`
	TotalSkipped      int                     `json:"total_skipped"`
	DeliveredCount    int                     `json:"delivered_count,omitempty"`
	InProgressCount   int                     `json:"in_progress_count,omitempty"`
	DeletedCount      int                     `json:"deleted_count,omitempty"`
	ReplacementsCount int                     `json:"replacements_count,omitempty"`
	UnmatchedCount    int                     `json:"unmatched_count,omitempty"`
	FailedCount       int                     `json:"failed_count,omitempty"`
	StatusTone        string                  `json:"status_tone,omitempty"` // "success", "warning", "error", "in_progress"
	SonarrPaused      bool                    `json:"sonarr_paused"`
	Notice            string                  `json:"notice,omitempty"`
	ListResults       []AutomateListRunResult `json:"list_results,omitempty"`
	Error             string                  `json:"error,omitempty"`
}

// LogEntry represents a single persisted diagnostic log record.
type LogEntry struct {
	Timestamp  string         `json:"timestamp"`
	Level      string         `json:"level"`                 // "DEBUG", "INFO", "WARN", "ERROR"
	Category   string         `json:"category"`              // Legacy category or module mirror
	Module     string         `json:"module,omitempty"`      // "SYNC", "AUTOMATE", "EVENT", "CREDENTIALS", "SONARR", "RADARR", "TMDB", "POSTER", "CONFIG", "SYSTEM"
	RunID      string         `json:"run_id,omitempty"`      // e.g. "sync-20261201-141005-a3f1"
	Step       string         `json:"step,omitempty"`        // e.g. "TRIGGER", "EVAL_RULE", "VAR", "API_CALL", "COMPLETE"
	DurationMs int64          `json:"duration_ms,omitempty"` // Execution or call duration in ms
	Message    string         `json:"message"`
	Details    string         `json:"details,omitempty"`
	Meta       map[string]any `json:"meta,omitempty"`
}

// RateLimitInfo tracks MDBList daily API quota usage and reset timing.
type RateLimitInfo struct {
	Plan        string `json:"plan"`
	Limit       int    `json:"limit"`
	Used        int    `json:"used"`
	Remaining   int    `json:"remaining"`
	ResetUnix   int64  `json:"reset_unix"`
	LastChecked string `json:"last_checked"`
}

// MDBListMeta describes an MDBList list returned by the user/liked/external/watchlist/official endpoints.
type MDBListMeta struct {
	ID             int      `json:"id"`
	Name           string   `json:"name"`
	Slug           string   `json:"slug,omitempty"`
	UserName       string   `json:"user_name"`
	Description    *string  `json:"description"`
	MediaType      *string  `json:"mediatype"` // "movie", "show", "mixed", or nil
	Items          int      `json:"items"`
	Movies         int      `json:"movies,omitempty"`
	Shows          int      `json:"shows,omitempty"`
	Likes          int      `json:"likes"`
	Type           string   `json:"type"`     // "dynamic", "static", "ai", "feed", "watchlist", "official"
	Category       string   `json:"category"` // "own", "liked", "external", "watchlist", "official"
	Private        bool     `json:"private"`
	LastUpdatedAt  *string  `json:"last_updated_at"`
	PreviewPosters []string `json:"preview_posters,omitempty"`
}

// CatalogEntry represents a deduplicated MDBList entry indexed in DiscoverIndex.
type CatalogEntry struct {
	MDBListMeta
	Tags       map[string]bool `json:"-"` // "official", "top", "curated", "franchise", "popular"
	MediaScope string          `json:"-"` // "movie", "show", or ""
}

// DiscoverIndex stores the unified 30-minute discover catalog across all browse and search modes.
type DiscoverIndex struct {
	BuiltAt        time.Time
	Entries        []CatalogEntry
	TopPool        []CatalogEntry
	CuratedPool    []CatalogEntry
	ByID           map[int]*CatalogEntry
	ByOfficialSlug map[string]*CatalogEntry
}

// MDBListUserLimits stores account quota ceilings and query counters from GET /user.
type MDBListUserLimits struct {
	Lists              int `json:"lists"`
	ListsItems         int `json:"lists_items"`
	ExternalLists      int `json:"external_lists"`
	AILists            int `json:"ai_lists"`
	CatalogQueries     int `json:"catalog_queries"`
	CatalogQueriesUsed int `json:"catalog_queries_used"`
}

// MDBListProfile stores the user's MDBList identity, supporter status, and quota counters.
type MDBListProfile struct {
	UserID            int               `json:"user_id"`
	Username          string            `json:"username"`
	Name              string            `json:"name"`
	AvatarURL         string            `json:"avatar_url"`
	DateJoined        string            `json:"date_joined"`
	IsSupporter       bool              `json:"is_supporter"`
	PatronStatus      string            `json:"patron_status"`
	Plan              string            `json:"plan"`
	RewardTier        int               `json:"reward_tier,omitempty"`
	AvatarFrame       string            `json:"avatar_frame,omitempty"`
	NameStyle         string            `json:"name_style,omitempty"`
	Limits            MDBListUserLimits `json:"limits"`
	ListsUsed         int               `json:"lists_used"`
	ExternalListsUsed int               `json:"external_lists_used"`
	AIListsUsed       int               `json:"ai_lists_used"`
}

// MDBListTopGenre describes a watched genre bucket from GET /user/stats.
type MDBListTopGenre struct {
	Name  string  `json:"name"`
	Count int     `json:"count"`
	Pct   float64 `json:"pct"`
}

// MDBListPace tracks projected annual pace relative to the prior year.
type MDBListPace struct {
	Projection float64 `json:"projection"`
	Direction  string  `json:"direction"`
	Label      string  `json:"label"`
}

// MDBListStatsSummary captures yearly headline counts and top genre.
type MDBListStatsSummary struct {
	YearRuntimeHours float64         `json:"year_runtime_hours"`
	YearMovies       int             `json:"year_movies"`
	YearShows        int             `json:"year_shows"`
	YearEpisodes     int             `json:"year_episodes"`
	TopGenre         MDBListTopGenre `json:"top_genre"`
}

// MDBListMovieStats captures movie watch statistics.
type MDBListMovieStats struct {
	Year             int          `json:"year"`
	LastYear         int          `json:"last_year"`
	AllTime          int          `json:"all_time"`
	RuntimeHours     float64      `json:"runtime_hours"`
	YearRuntimeHours float64      `json:"year_runtime_hours"`
	AvgRating        float64      `json:"avg_rating"`
	RatingPct        float64      `json:"rating_pct"`
	Rated            int          `json:"rated"`
	Pace             *MDBListPace `json:"pace,omitempty"`
}

// MDBListShowStats captures TV show watch statistics.
type MDBListShowStats struct {
	Year       int          `json:"year"`
	LastYear   int          `json:"last_year"`
	AllTime    int          `json:"all_time"`
	Watched    int          `json:"watched"`
	Completed  int          `json:"completed"`
	InProgress int          `json:"in_progress"`
	Dropped    int          `json:"dropped"`
	AvgRating  float64      `json:"avg_rating"`
	RatingPct  float64      `json:"rating_pct"`
	Rated      int          `json:"rated"`
	Pace       *MDBListPace `json:"pace,omitempty"`
}

// MDBListEpisodeStats captures episode watch statistics.
type MDBListEpisodeStats struct {
	Year             int          `json:"year"`
	LastYear         int          `json:"last_year"`
	AllTime          int          `json:"all_time"`
	RuntimeHours     float64      `json:"runtime_hours"`
	YearRuntimeHours float64      `json:"year_runtime_hours"`
	AvgRating        float64      `json:"avg_rating"`
	RatingPct        float64      `json:"rating_pct"`
	Rated            int          `json:"rated"`
	Pace             *MDBListPace `json:"pace,omitempty"`
}

// MDBListRuntimeStats captures total watch time across current year and all-time.
type MDBListRuntimeStats struct {
	YearHours     float64      `json:"year_hours"`
	YearDays      float64      `json:"year_days"`
	LastYearHours float64      `json:"last_year_hours"`
	AllTimeHours  float64      `json:"all_time_hours"`
	AllTimeDays   float64      `json:"all_time_days"`
	MovieHours    float64      `json:"movie_hours"`
	EpisodeHours  float64      `json:"episode_hours"`
	Pace          *MDBListPace `json:"pace,omitempty"`
}

// MDBListStatsGenres captures the top genre distribution list from GET /user/stats.
type MDBListStatsGenres struct {
	Total int               `json:"total"`
	Items []MDBListTopGenre `json:"items"`
}

// MDBListWatchActivityTotals summarizes active/streak day metrics from GET /user/stats.
type MDBListWatchActivityTotals struct {
	ActiveDays    int     `json:"active_days"`
	DarkDays      int     `json:"dark_days"`
	AvgMinutes    float64 `json:"avg_minutes"`
	CurrentStreak int     `json:"current_streak"`
	LongestStreak int     `json:"longest_streak"`
}

// MDBListWatchActivity captures nested watch activity totals.
type MDBListWatchActivity struct {
	Summary struct {
		Total MDBListWatchActivityTotals `json:"total"`
	} `json:"summary"`
}

// MDBListStats captures the user's watch history statistics from GET /user/stats.
type MDBListStats struct {
	CurrentYear    FlexInt              `json:"current_year"`
	LastYear       FlexInt              `json:"last_year"`
	FirstWatchedAt string               `json:"first_watched_at"`
	LastWatchedAt  string               `json:"last_watched_at"`
	Summary        MDBListStatsSummary  `json:"summary"`
	Movies         MDBListMovieStats    `json:"movies"`
	Shows          MDBListShowStats     `json:"shows"`
	Episodes       MDBListEpisodeStats  `json:"episodes"`
	Runtime        MDBListRuntimeStats  `json:"runtime"`
	Genres         MDBListStatsGenres   `json:"genres"`
	WatchActivity  MDBListWatchActivity `json:"watch_activity"`
}

// MDBListAchievement represents a single badge or in-progress milestone from GET /user/achievements.
type MDBListAchievement struct {
	Code           string   `json:"code"`
	Period         string   `json:"period"`
	Family         string   `json:"family"`
	Category       string   `json:"category"`
	Tier           int      `json:"tier"`
	TierName       string   `json:"tier_name"`
	Title          string   `json:"title"`
	Description    string   `json:"description"`
	Icon           string   `json:"icon"`
	Threshold      float64  `json:"threshold"`
	RarityPct      float64  `json:"rarity_pct"`
	Unlocked       bool     `json:"unlocked"`
	UnlockedAt     string   `json:"unlocked_at"`
	PinnedOrder    *int     `json:"pinned_order"`
	Progress       float64  `json:"progress"`
	TimesEarned    int      `json:"times_earned,omitempty"`
	EarnedThisYear FlexBool `json:"earned_this_year,omitempty"`
}

// MDBListAchievementsSummary holds unlocked totals, top earned badges, and closest in-progress achievements.
type MDBListAchievementsSummary struct {
	Unlocked int                  `json:"unlocked"`
	Total    int                  `json:"total"`
	Badges   []MDBListAchievement `json:"badges"`
	UpNext   []MDBListAchievement `json:"up_next"`
}

// DiscoverListResult annotates a discovered MDBList entry with whether it is already liked.
type DiscoverListResult struct {
	MDBListMeta
	AlreadyLiked bool `json:"already_liked"`
}

// PosterEmojiLayer defines a free-placed color Twemoji sticker layer on a Nexus collection poster.
type PosterEmojiLayer struct {
	ID        string  `json:"id"`
	Emoji     string  `json:"emoji"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Scale     float64 `json:"scale"`
	Rotation  float64 `json:"rotation"`
	AboveText *bool   `json:"above_text,omitempty"`
}

// PosterEmojiInfo describes a bundled color Twemoji asset available in the Poster Designer picker.
type PosterEmojiInfo struct {
	Code     string `json:"code"`
	Emoji    string `json:"emoji"`
	Label    string `json:"label"`
	Category string `json:"category"`
	DataURL  string `json:"data_url,omitempty"`
}

// TMDBBackdropSettings configures Nexus GUI background slides, dissolve timing, and Ken Burns motion.
type TMDBBackdropSettings struct {
	SlideIntervalSec int    `json:"slide_interval_sec"` // 5..30, default 15
	FadeDurationSec  int    `json:"fade_duration_sec"`  // 1..10, default 5
	KenBurnsMode     string `json:"ken_burns_mode"`     // "zoom_out" (default), "zoom_in", "off"
}

// PosterConfig describes typography, background, gradient overlay, vignette, emojis, emblem, and status-dot styling.
type PosterConfig struct {
	FontFamily           string             `json:"font_family"`
	TextColor            string             `json:"text_color"`
	Uppercase            *bool              `json:"uppercase,omitempty"`
	Align                string             `json:"align"` // "fit", "left", "center", "right"
	AutoFitLines         *bool              `json:"auto_fit_lines,omitempty"`
	TextScale            float64            `json:"text_scale"`
	MinFontSize          int                `json:"min_font_size,omitempty"`
	LetterSpacing        float64            `json:"letter_spacing,omitempty"`
	AutoLineBreak        *bool              `json:"auto_line_break,omitempty"`
	BackgroundType       string             `json:"background_type,omitempty"` // "artwork" or "gradient"
	ArtworkURL           string             `json:"artwork_url,omitempty"`
	BlurAmount           float64            `json:"blur_amount"` // 0.00..0.90
	OverlayTopColor      string             `json:"overlay_top_color,omitempty"`
	OverlayTopOpacity    *float64           `json:"overlay_top_opacity,omitempty"`
	OverlayBottomOpacity *float64           `json:"overlay_bottom_opacity,omitempty"`
	PrimaryColor         string             `json:"primary_color"`
	SecondaryColor       string             `json:"secondary_color"`
	GradientStyle        string             `json:"gradient_style"` // "linear", "radial", "solid"
	GradientAngle        int                `json:"gradient_angle"`
	Vignette             float64            `json:"vignette"`
	ShowEmblem           *bool              `json:"show_emblem,omitempty"`
	EmblemOpacity        *float64           `json:"emblem_opacity,omitempty"` // 0.10..1.0
	ShowStatusDot        *bool              `json:"show_status_dot,omitempty"`
	EmojiLayers          []PosterEmojiLayer `json:"emoji_layers,omitempty"`
}

// PosterTemplate stores a reusable poster design preset.
type PosterTemplate struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	BuiltIn bool         `json:"built_in,omitempty"`
	Config  PosterConfig `json:"config"`
}

// PosterMasterSettings stores global Master Settings for Nexus Poster Designer.
type PosterMasterSettings struct {
	SchemaVersion     int              `json:"schema_version,omitempty"`
	EnabledByDefault  *bool            `json:"enabled_by_default,omitempty"`
	DefaultTemplateID string           `json:"default_template_id"`
	DefaultConfig     PosterConfig     `json:"default_config"`
	Templates         []PosterTemplate `json:"templates"`
}

// PosterFontInfo describes an embedded Google Font family available in Poster Designer.
type PosterFontInfo struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Style    string `json:"style"`
	Category string `json:"category,omitempty"`
}

// CollectionPosterSpec contains every deterministic input to render and hash a collection poster.
type CollectionPosterSpec struct {
	Text               string       `json:"text"`
	Config             PosterConfig `json:"config"`
	ResolvedArtworkURL string       `json:"resolved_artwork_url,omitempty"`
	SyncEnabled        bool         `json:"sync_enabled"`
	AutoSyncLibrary    bool         `json:"auto_sync_library"`
	AutomateState      string       `json:"automate_state,omitempty"`
	BackgroundBytes    []byte       `json:"-"`
}

// ListSyncRule stores per-list sync configuration and last known Silo collection state.
type ListSyncRule struct {
	ListID                 int           `json:"list_id"`
	Enabled                bool          `json:"enabled"`
	CustomTitle            string        `json:"custom_title"`
	Description            string        `json:"description"`
	LastSyncedDescription  string        `json:"last_synced_description,omitempty"`
	LibraryIDs             []string      `json:"library_ids"`
	SortOrder              string        `json:"sort_order"`
	HideWhenEmpty          bool          `json:"hide_when_empty"`
	MaxItems               int           `json:"max_items"`
	SiloCollectionID       string        `json:"silo_collection_id"`
	DeletedInSilo          bool          `json:"deleted_in_silo"`
	PendingLibraryPush     bool          `json:"pending_library_push,omitempty"`
	PendingTitlePush       bool          `json:"pending_title_push,omitempty"`
	PendingDescriptionPush bool          `json:"pending_description_push,omitempty"`
	PosterEnabled          *bool         `json:"poster_enabled,omitempty"`
	PosterAutoTitle        *bool         `json:"poster_auto_title,omitempty"`
	PosterUseDefault       *bool         `json:"poster_use_default,omitempty"`
	PosterText             string        `json:"poster_text,omitempty"`
	PosterTemplateID       string        `json:"poster_template_id,omitempty"`
	PosterCustom           *PosterConfig `json:"poster_custom,omitempty"`
	PosterAutoArtworkURL   string        `json:"poster_auto_artwork_url,omitempty"`
	LastPosterHash           string        `json:"last_poster_hash,omitempty"`
	SiloPosterIsCollage      bool          `json:"silo_poster_is_collage,omitempty"`
	PendingPosterPush        bool          `json:"pending_poster_push,omitempty"`
	AutomateID               int           `json:"automate_id,omitempty"`
	AutomateEnabled          bool          `json:"automate_enabled"`
	AutomateConfigured       bool          `json:"automate_configured"`
	AutomateQualityProfileID int           `json:"automate_quality_profile_id,omitempty"`
	AutomateRootFolder       string        `json:"automate_root_folder,omitempty"`
	AutomateDailyLimit         int           `json:"automate_daily_limit,omitempty"`
	AutomateDeleteWatched      bool          `json:"automate_delete_watched,omitempty"`
	AutomateUnmonitorCompleted *bool         `json:"automate_unmonitor_completed,omitempty"`
	AutomateMedia              string        `json:"automate_media,omitempty"`
	AutomateGetMode          string        `json:"automate_get_mode,omitempty"`
	AutomateMinVotes         int           `json:"automate_min_votes,omitempty"`
	AutomateMinIMDb          float64       `json:"automate_min_imdb,omitempty"`
	AutomateYearMin          int           `json:"automate_year_min,omitempty"`
	AutomateYearMax          int           `json:"automate_year_max,omitempty"`
	AutomatePriority         int           `json:"automate_priority,omitempty"`
	AutomateUserPriorityRank int           `json:"automate_user_priority_rank,omitempty"`
	AutomateLastRunAt        string        `json:"automate_last_run_at,omitempty"`
	LastSyncAt               string        `json:"last_sync_at"`
	LastMatchedCount         int           `json:"last_matched_count"`
	LastTotalCount           int           `json:"last_total_count"`
	LastStatus               string        `json:"last_status"`
}

// PluginState is persisted to state.json across plugin restarts.
type PluginState struct {
	MDBListAPIKey                string                       `json:"mdblist_api_key"`
	SiloAPIKey                   string                       `json:"silo_api_key"`
	TMDBAPIKey                   string                       `json:"tmdb_api_key,omitempty"`
	SiloBaseURL                  string                       `json:"silo_base_url"`
	AutoSyncOnEvent              *bool                        `json:"auto_sync_on_event"`
	OpenMDBListInBrowser         *bool                        `json:"open_mdblist_in_browser,omitempty"`
	DebugLogging                 bool                         `json:"debug_logging"`
	ScheduleIntervalMinutes      *int                         `json:"schedule_interval_minutes,omitempty"`
	NextScheduledSyncAt          string                       `json:"next_scheduled_sync_at,omitempty"`
	NextAutomateID               int                          `json:"next_automate_id"`
	SABnzbd                      SABnzbdServerConfig          `json:"sabnzbd"`
	SABnzbdPausedNZOs            []string                     `json:"sabnzbd_paused_nzos,omitempty"`
	FailSafe                     AutomateFailSafeStatus       `json:"fail_safe,omitempty"`
	Radarr                       ArrServerConfig              `json:"radarr"`
	Sonarr                       ArrServerConfig              `json:"sonarr"`
	AutomateConfig               AutomateGlobalConfig         `json:"automate_config"`
	AutomatePacer                AutomatePacerState           `json:"automate_pacer"`
	AutomateWatched              AutomateWatchedSettings      `json:"automate_watched"`
	DateTimeSettings             *DateTimeSettings            `json:"date_time_settings,omitempty"`
	AutomateHistory              []AutomateHistoryEntry       `json:"automate_history,omitempty"`
	AutomateOrderHistory         map[int][]AutomateOrderEntry `json:"automate_order_history,omitempty"`
	AutomateOrders               []AutomateOrderRecord               `json:"automate_orders,omitempty"`
	AutomateUnavailableCooldowns map[int]string                      `json:"automate_unavailable_cooldowns,omitempty"`
	AutomateQuarantine           map[string]AutomateQuarantineEntry  `json:"automate_quarantine,omitempty"`
	AutomateListExhausted        map[int]bool                        `json:"automate_list_exhausted,omitempty"`
	PendingCarryOver             map[int]bool                        `json:"pending_carry_over,omitempty"`
	AutomateTimingArchive        AutomateTimingArchive               `json:"automate_timing_archive,omitempty"`
	LastAutomateRun              *AutomateRunSummary                 `json:"last_automate_run,omitempty"`
	RecentAutomateRuns           []AutomateRunSummary         `json:"recent_automate_runs,omitempty"`
	AutomateStats                AutomateStatsState           `json:"automate_stats,omitempty"`
	LastWatchdogReport           *WatchdogReport              `json:"last_watchdog_report,omitempty"`
	PosterSettings          PosterMasterSettings        `json:"poster_settings"`
	TMDBSettings            TMDBBackdropSettings        `json:"tmdb_settings"`
	HeroBackdropCache       []HeroBackdrop              `json:"hero_backdrop_cache,omitempty"`
	HeroBackdropCachedAt    string                      `json:"hero_backdrop_cached_at,omitempty"`
	RateLimit               RateLimitInfo               `json:"rate_limit"`
	Profile                 *MDBListProfile             `json:"profile,omitempty"`
	Stats                   *MDBListStats               `json:"stats,omitempty"`
	Achievements            *MDBListAchievementsSummary `json:"achievements,omitempty"`
	CachedLists             []MDBListMeta               `json:"cached_lists"`
	Rules                   map[int]*ListSyncRule       `json:"rules"`
	LastFullSync            string                      `json:"last_full_sync"`
	LastSyncTrigger         string                      `json:"last_sync_trigger"` // "manual", "scheduled", or "event"
	LastRefreshAt           string                      `json:"last_refresh_at"`
	Telegram                TelegramConfig              `json:"telegram,omitempty"`
	NexusTalk               NexusTalkConfig             `json:"nexus_talk,omitempty"`
}

// TelegramAuthorizedChat represents a paired 1-on-1 private chat or closed household group chat.
type TelegramAuthorizedChat struct {
	ChatID     int64  `json:"chat_id"`
	Type       string `json:"type"` // "private", "group", "supergroup"
	Title      string `json:"title,omitempty"`
	Username   string `json:"username,omitempty"`
	FirstName  string `json:"first_name,omitempty"`
	PairedAt   string `json:"paired_at"`
	BotIsAdmin bool   `json:"bot_is_admin,omitempty"`
}

// TelegramConfig persists Telegram Bot connection, pairing, and 2-way verification state.
type TelegramConfig struct {
	BotToken          string                   `json:"bot_token,omitempty"`
	BotID             int64                    `json:"bot_id,omitempty"`
	BotUsername       string                   `json:"bot_username,omitempty"`
	BotName           string                   `json:"bot_name,omitempty"`
	ConnectedAt       string                   `json:"connected_at,omitempty"`
	LastUpdateID      int64                    `json:"last_update_id,omitempty"`
	PairingCode       string                   `json:"pairing_code,omitempty"`
	PairingExpiresAt  string                   `json:"pairing_expires_at,omitempty"`
	AuthorizedChats   []TelegramAuthorizedChat `json:"authorized_chats,omitempty"`
	TwoWayVerified    bool                     `json:"two_way_verified"`
	TwoWayVerifiedAt  string                   `json:"two_way_verified_at,omitempty"`
	LastTestSentAt    string                   `json:"last_test_sent_at,omitempty"`
	LastError         string                   `json:"last_error,omitempty"`
	MenuConfiguredAt  string                   `json:"menu_configured_at,omitempty"`
}

// TelegramPublicState exposes Telegram bot state to the UI without leaking the raw bot token.
type TelegramPublicState struct {
	Configured       bool                     `json:"configured"`
	HasBotToken      bool                     `json:"has_bot_token"`
	BotID            int64                    `json:"bot_id,omitempty"`
	BotUsername      string                   `json:"bot_username,omitempty"`
	BotName          string                   `json:"bot_name,omitempty"`
	ConnectedAt      string                   `json:"connected_at,omitempty"`
	PairingCode      string                   `json:"pairing_code,omitempty"`
	PairingExpiresAt string                   `json:"pairing_expires_at,omitempty"`
	DeepLink         string                   `json:"deep_link,omitempty"`
	AuthorizedChats  []TelegramAuthorizedChat `json:"authorized_chats"`
	TwoWayVerified   bool                     `json:"two_way_verified"`
	TwoWayVerifiedAt string                   `json:"two_way_verified_at,omitempty"`
	LastTestSentAt   string                   `json:"last_test_sent_at,omitempty"`
	LastError        string                   `json:"last_error,omitempty"`
	PollerRunning    bool                     `json:"poller_running"`
}

// NexusTalkPreset stores a named download preset (up to 10) for Nexus Talk.
// Optional Sonarr fields are reserved for seamless future TV show support.
type NexusTalkPreset struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Order             int    `json:"order,omitempty"`
	RootFolder        string `json:"root_folder"`
	ProfileMode       string `json:"profile_mode"` // "existing" or "custom"
	RadarrProfileID   int    `json:"radarr_profile_id,omitempty"`
	RadarrProfileName string `json:"radarr_profile_name,omitempty"`
	MinQuality        string `json:"min_quality,omitempty"`
	MaxQuality        string `json:"max_quality,omitempty"`
	AllowUpgrades     bool   `json:"allow_upgrades,omitempty"`
	CopyFromProfileID int    `json:"copy_from_profile_id,omitempty"`
	SonarrProfileID   int    `json:"sonarr_profile_id,omitempty"`
	SonarrRootFolder  string `json:"sonarr_root_folder,omitempty"`
}

// TelegramNotificationPrefs controls Telegram delivery, Quiet Hours, and silent notification modes.
type TelegramNotificationPrefs struct {
	NotifyNewDownload     *bool `json:"notify_new_download,omitempty"`
	NotifyFailed          *bool `json:"notify_failed,omitempty"`
	NotifyDeletionWarning *bool `json:"notify_deletion_warning,omitempty"`
	NotifyDailySummary    *bool `json:"notify_daily_summary,omitempty"`
	RespectQuietHours     *bool `json:"respect_quiet_hours,omitempty"`
	SilentStatusUpdates   *bool `json:"silent_status_updates,omitempty"`
	SilentAllMessages     *bool `json:"silent_all_messages,omitempty"`
}

// NexusTalkItem tracks a title ordered via Nexus Talk for the pinned Silo collection & sofa control.
type NexusTalkItem struct {
	TMDBID             int    `json:"tmdb_id"`
	IMDBID             string `json:"imdb_id,omitempty"`
	MediaType          string `json:"media_type"` // "movie" (or future "tv")
	Title              string `json:"title"`
	Year               int    `json:"year,omitempty"`
	PosterURL          string `json:"poster_url,omitempty"`
	ProviderID         string `json:"provider_id,omitempty"`
	ProviderName       string `json:"provider_name,omitempty"`
	PresetID           string `json:"preset_id,omitempty"`
	PresetName         string `json:"preset_name,omitempty"`
	Status             string `json:"status,omitempty"`
	ProtectedKeep      bool   `json:"protected_keep,omitempty"`
	RequestedAt        string `json:"requested_at"`
	DeliveredAt        string `json:"delivered_at,omitempty"`
	TelegramMessageID  int64  `json:"telegram_message_id,omitempty"`
	TelegramChatID     int64  `json:"telegram_chat_id,omitempty"`
	RadarrMovieID      int    `json:"radarr_movie_id,omitempty"`
	SiloContentID      string `json:"silo_content_id,omitempty"`
}

// NexusTalkSearchCandidate holds an item from a /search or /express 1-10 disambiguation list.
type NexusTalkSearchCandidate struct {
	TMDBID    int     `json:"tmdb_id,omitempty"`
	IMDBID    string  `json:"imdb_id,omitempty"`
	Title     string  `json:"title"`
	Year      int     `json:"year,omitempty"`
	Rating    float64 `json:"rating,omitempty"`
	Runtime   int     `json:"runtime,omitempty"`
	PosterURL string  `json:"poster_url,omitempty"`
	InSilo    bool    `json:"in_silo,omitempty"`
	InRadarr  bool    `json:"in_radarr,omitempty"`
}

// NexusTalkPendingRequest tracks a link/search card awaiting user action (/download, /express, /watchlist, or preset pick).
type NexusTalkPendingRequest struct {
	ID                string                     `json:"id"`
	ChatID            int64                      `json:"chat_id"`
	CardMessageID     int64                      `json:"card_message_id,omitempty"`
	PromptMessageID   int64                      `json:"prompt_message_id,omitempty"`
	Step              string                     `json:"step"` // "choose_action", "choose_preset", or "choose_candidate"
	ChoiceMode        string                     `json:"choice_mode,omitempty"` // "search" or "express"
	Candidates        []NexusTalkSearchCandidate `json:"candidates,omitempty"`
	ProviderID        string                     `json:"provider_id,omitempty"`
	ProviderName      string           `json:"provider_name,omitempty"`
	CanonicalURL      string           `json:"canonical_url,omitempty"`
	MediaType         string           `json:"media_type"` // "movie" or "tv"
	TMDBID            int              `json:"tmdb_id,omitempty"`
	IMDBID            string           `json:"imdb_id,omitempty"`
	Title             string           `json:"title"`
	Year              int              `json:"year,omitempty"`
	PosterURL         string           `json:"poster_url,omitempty"`
	Rating            float64          `json:"rating,omitempty"`
	Runtime           int              `json:"runtime,omitempty"`
	InSilo            bool             `json:"in_silo,omitempty"`
	InRadarr          bool             `json:"in_radarr,omitempty"`
	ExistingQuality   string           `json:"existing_quality,omitempty"`
	CreatedAt         string           `json:"created_at"`
}

// NexusTalkConfig stores Nexus Talk presets, notification preferences, requested items, and message mappings.
type NexusTalkConfig struct {
	Presets              []NexusTalkPreset           `json:"presets,omitempty"`
	DefaultPresetID      string                      `json:"default_preset_id,omitempty"`
	Notifications        TelegramNotificationPrefs   `json:"notifications,omitempty"`
	Items                []NexusTalkItem             `json:"items,omitempty"`
	PendingRequests      []NexusTalkPendingRequest   `json:"pending_requests,omitempty"`
	MessageTMDBMap       map[string]int              `json:"message_tmdb_map,omitempty"`    // "<chat_id>:<message_id>" -> tmdb_id
	ChatPromptModes      map[string]string           `json:"chat_prompt_modes,omitempty"` // "<chat_id>" -> "search" | "express"
	LastDailySummaryDate string                      `json:"last_daily_summary_date,omitempty"`
}

// NexusTalkNotificationsView exposes concrete bool values of notification settings to the UI.
type NexusTalkNotificationsView struct {
	NotifyNewDownload     bool `json:"notify_new_download"`
	NotifyFailed          bool `json:"notify_failed"`
	NotifyDeletionWarning bool `json:"notify_deletion_warning"`
	NotifyDailySummary    bool `json:"notify_daily_summary"`
	RespectQuietHours     bool `json:"respect_quiet_hours"`
	SilentStatusUpdates   bool `json:"silent_status_updates"`
	SilentAllMessages     bool `json:"silent_all_messages"`
}

// NexusTalkPublicConfig exposes Nexus Talk configuration to the UI.
type NexusTalkPublicConfig struct {
	Presets         []NexusTalkPreset          `json:"presets"`
	MaxPresets      int                        `json:"max_presets"`
	DefaultPresetID string                     `json:"default_preset_id"`
	Notifications   NexusTalkNotificationsView `json:"notifications"`
	ItemCount       int                        `json:"item_count"`
}

// ShareProviderInfo describes an active ShareProvider in ShareProviderRegistry.
type ShareProviderInfo struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Domains     []string `json:"domains"`
	Description string   `json:"description,omitempty"`
}

// SiloLibrary represents a configured media library in Silo Server.
type SiloLibrary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"` // "movies" or "series"
	Enabled bool   `json:"enabled"`
}

// SchedulerInfo summarizes the internal Go scheduler state for Nexus.
type SchedulerInfo struct {
	Enabled          bool   `json:"enabled"`
	IntervalMinutes  int    `json:"interval_minutes"`
	NextRunAt        string `json:"next_run_at,omitempty"`
	LastRunAt        string `json:"last_run_at,omitempty"`
	LastTrigger      string `json:"last_trigger,omitempty"`
	AutomateTakeover bool   `json:"automate_takeover"`
}

// JobRequest represents an asynchronous background task queued for runJobWorker.
type JobRequest struct {
	Kind         string // "refresh", "sync", "event_sync"
	SingleListID int
	Trigger      string
}

// HeroBackdrop represents a widescreen backdrop artwork candidate tailored to the user's library taste.
type HeroBackdrop struct {
	Title       string `json:"title"`
	Year        int    `json:"year,omitempty"`
	MediaType   string `json:"media_type"`
	BackdropURL string `json:"backdrop_url"`
}

// TMDBSearchResult represents a single Movie or TV match returned by GET /api/tmdb/search.
type TMDBSearchResult struct {
	ID        int    `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Year      int    `json:"year,omitempty"`
	PosterURL string `json:"poster_url,omitempty"`
}

// CredentialStatus describes the live validation status of a single configured provider credential.
type CredentialStatus struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Tier        string `json:"tier"` // "required" or "optional"
	Configured  bool   `json:"configured"`
	Valid       bool   `json:"valid"`
	Status      string `json:"status"` // "valid", "invalid", or "not_configured"
	LastChecked string `json:"last_checked,omitempty"`
	ErrorDetail string `json:"error_detail,omitempty"`
}

// PosterCatalogResponse models the static Poster Studio catalog returned by GET /api/poster/catalog.
type PosterCatalogResponse struct {
	BuiltinPosterTemplates []PosterTemplate `json:"builtin_poster_templates"`
	PosterFonts            []PosterFontInfo `json:"poster_fonts"`
	PosterEmojis           []PosterEmojiInfo `json:"poster_emojis"`
}

// StateResponse models the full JSON payload returned by GET /api/state.
type StateResponse struct {
	PluginVersion          string                      `json:"plugin_version"`
	HasMDBListKey          bool                        `json:"has_mdblist_key"`
	HasSiloKey             bool                        `json:"has_silo_key"`
	HasTMDBKey             bool                        `json:"has_tmdb_key"`
	IsSupporter            bool                        `json:"is_supporter"`
	CacheEpoch             uint64                      `json:"cache_epoch"`
	Credentials            []CredentialStatus          `json:"credentials"`
	CredentialsCheckedAt   string                      `json:"credentials_checked_at"`
	AutoSyncOnEvent        bool                        `json:"auto_sync_on_event"`
	OpenMDBListInBrowser   bool                        `json:"open_mdblist_in_browser"`
	DebugLogging           bool                        `json:"debug_logging"`
	SonarrPaused           bool                        `json:"sonarr_paused"`
	LastAutomateRun        *AutomateRunSummary         `json:"last_automate_run,omitempty"`
	RecentAutomateRuns           []AutomateRunSummary            `json:"recent_automate_runs,omitempty"`
	PosterSettings               PosterMasterSettings            `json:"poster_settings"`
	TMDBSettings                 TMDBBackdropSettings            `json:"tmdb_settings"`
	RateLimit                    RateLimitInfo                   `json:"rate_limit"`
	Profile                      *MDBListProfile                 `json:"profile"`
	Stats                        *MDBListStats                   `json:"stats"`
	Achievements                 *MDBListAchievementsSummary     `json:"achievements"`
	HeroBackdrops                []HeroBackdrop                  `json:"hero_backdrops,omitempty"`
	WatchlistID                  int                             `json:"watchlist_id"`
	PosterBackfillRunning        bool                            `json:"poster_backfill_running"`
	Lists                        []MDBListMeta                   `json:"lists"`
	Rules                        map[int]*ListSyncRule           `json:"rules"`
	Libraries                    []SiloLibrary                   `json:"libraries"`
	Scheduler                    SchedulerInfo                   `json:"scheduler"`
	NextScheduledSyncAt          string                          `json:"next_scheduled_sync_at,omitempty"`
	SABnzbd                      SABnzbdPublicConfig             `json:"sabnzbd"`
	SABnzbdStatus                *SABnzbdProbeResult             `json:"sabnzbd_status,omitempty"`
	FailSafe                     AutomateFailSafeStatus          `json:"fail_safe"`
	Radarr                       ArrServerPublicConfig           `json:"radarr"`
	Sonarr                       ArrServerPublicConfig           `json:"sonarr"`
	AutomateActiveCount          int                             `json:"automate_active_count"`
	AutomateMaxLists             int                             `json:"automate_max_lists"`
	NextAutomateID               int                             `json:"next_automate_id"`
	AutomateQuotaUsed            map[int]int                     `json:"automate_quota_used,omitempty"`
	AutomateGlobalMovieQuotaUsed int                             `json:"automate_global_movie_quota_used"`
	AutomateGlobalMovieQuotaCap  int                             `json:"automate_global_movie_quota_limit"`
	AutomateGlobalShowQuotaUsed  int                             `json:"automate_global_show_quota_used"`
	AutomateGlobalShowQuotaCap   int                             `json:"automate_global_show_quota_limit"`
	AutomateOrders               []AutomateOrderRecord           `json:"automate_orders,omitempty"`
	AutomateHasActiveOrders      bool                            `json:"automate_has_active_orders"`
	AutomateListRuntime          map[int]AutomateListRuntimeInfo `json:"automate_list_runtime,omitempty"`
	AutomateConfig               AutomateGlobalConfig            `json:"automate_config"`
	AutomatePacer                AutomatePacerState              `json:"automate_pacer"`
	AutomateWatched              AutomateWatchedSettings         `json:"automate_watched"`
	DateTimeSettings             DateTimeSettings                `json:"date_time_settings"`
	AutomateHistory              []AutomateHistoryEntry          `json:"automate_history,omitempty"`
	AutomateSiloProfiles         []SiloProfileRef                `json:"automate_silo_profiles,omitempty"`
	AutomateQuietHoursActive     bool                            `json:"automate_quiet_hours_active"`
	AutomateQuietHoursUntil      string                          `json:"automate_quiet_hours_until,omitempty"`
	LastWatchdogReport           *WatchdogReport                 `json:"last_watchdog_report,omitempty"`
	AutomateStats                AutomateStatsOverview           `json:"automate_stats"`
	AutomateJobForecast          *AutomateJobForecast            `json:"automate_job_forecast,omitempty"`
	Job                    JobStatus                   `json:"job"`
	LastFullSync           string                      `json:"last_full_sync"`
	LastSyncTrigger        string                      `json:"last_sync_trigger"`
	LastRefreshAt          string                      `json:"last_refresh_at"`
	SiloPublicURL          string                      `json:"silo_public_url"`
	HostLanguage           string                      `json:"host_language"`
	Telegram               TelegramPublicState         `json:"telegram"`
	NexusTalk              NexusTalkPublicConfig       `json:"nexus_talk"`
	ShareProviders         []ShareProviderInfo         `json:"share_providers"`
	NexusTalkStatus        *NexusTalkStatusSummary     `json:"nexus_talk_status,omitempty"`
	NexusTalkListID        int                         `json:"nexus_talk_list_id"`
}

// JobStatus exposes current background job progress to the Admin UI.
type JobStatus struct {
	Running   bool   `json:"running"`
	Kind      string `json:"kind"`
	Detail    string `json:"detail"`
	LastError string `json:"last_error"`
}

type mdblistRating struct {
	Source string   `json:"source"`
	Value  *float64 `json:"value"`
	Score  *float64 `json:"score"`
	Votes  *int64   `json:"votes"`
}

type mdblistEntry struct {
	ID          int             `json:"id"`
	TMDBID      int             `json:"tmdb_id,omitempty"`
	MediaType   string          `json:"mediatype"`
	IMDBID      string          `json:"imdb_id"`
	TVDBID      int             `json:"tvdb_id"`
	Title       string          `json:"title"`
	Rank        int             `json:"rank"`
	Poster      string          `json:"poster,omitempty"`
	ReleaseDate string          `json:"release_date,omitempty"`
	ReleaseYear int             `json:"release_year,omitempty"`
	Runtime     int             `json:"runtime,omitempty"`
	AddedAt     string          `json:"added_at,omitempty"`
	Ratings     []mdblistRating `json:"ratings,omitempty"`
	IDs         struct {
		TMDB int    `json:"tmdb"`
		IMDB string `json:"imdb"`
		TVDB int    `json:"tvdb"`
	} `json:"ids"`
}

// AutomateStatCounters holds cumulative Automate execution counters for a time bucket.
type AutomateStatCounters struct {
	OrderedCount        int   `json:"ordered_count"`
	DeliveredCount      int   `json:"delivered_count"`
	WatchedCount        int   `json:"watched_count"`
	DeletedWatchedCount int   `json:"deleted_watched_count"`
	FreedBytes          int64 `json:"freed_bytes"`
	FillUpCount         int   `json:"fillup_count"`
	SkippedCount        int   `json:"skipped_count"`
}

// AutomateStatsState persists real-activity-only UTC daily counters and archive rollups in state.json.
type AutomateStatsState struct {
	Daily              map[string]AutomateStatCounters         `json:"daily,omitempty"`
	DailyByList        map[string]map[int]AutomateStatCounters `json:"daily_by_list,omitempty"`
	ArchiveAllTime     AutomateStatCounters                    `json:"archive_all_time,omitempty"`
	ArchiveListAllTime map[int]AutomateStatCounters            `json:"archive_list_all_time,omitempty"`
	LastActiveAt       string                                  `json:"last_active_at,omitempty"`
	Backfilled         bool                                    `json:"backfilled,omitempty"`
}

// AutomateStatsWindowSummary summarizes Automate statistics for a rolling window.
type AutomateStatsWindowSummary struct {
	AutomateStatCounters
	RunsCount          int     `json:"runs_count,omitempty"`
	WarningsCount      int     `json:"warnings_count,omitempty"`
	ErrorsCount        int     `json:"errors_count,omitempty"`
	ProtectedKeepCount int     `json:"protected_keep_count,omitempty"`
	RevertedCount      int     `json:"reverted_count,omitempty"`
	PacerPauseCount    int     `json:"pacer_pause_count,omitempty"`
	QuotaStopCount     int     `json:"quota_stop_count,omitempty"`
	WatchdogCount      int     `json:"watchdog_count,omitempty"`
	WatchThroughPct    float64 `json:"watch_through_pct"`
	AvgSecondsPerTitle float64 `json:"avg_seconds_per_title,omitempty"`
}

// AutomateListStatsSummary exposes rolling statistics and delivery timing for a single MDBList automated by Nexus.
type AutomateListStatsSummary struct {
	ListID                   int                                   `json:"list_id"`
	ListName                 string                                `json:"list_name"`
	Module                   string                                `json:"module,omitempty"`
	AutomateID               int                                   `json:"automate_id,omitempty"`
	Active                   bool                                  `json:"active"`
	BadgeLabel               string                                `json:"badge_label,omitempty"`
	Windows                  map[string]AutomateStatsWindowSummary `json:"windows"`
	LastActiveAt             string                                `json:"last_active_at,omitempty"`
	EstimatedSecondsPerTitle float64                               `json:"estimated_seconds_per_title,omitempty"`
	LastJobDurationSeconds   float64                               `json:"last_job_duration_seconds,omitempty"`
	LastJobTitles            int                                   `json:"last_job_titles,omitempty"`
}

// AutomateStatsOverview aggregates all rolling windows and per-list Automate breakdowns for UI and API responses.
type AutomateStatsOverview struct {
	ShowFrontCard            bool                                  `json:"show_front_card"`
	LastActiveAt             string                                `json:"last_active_at,omitempty"`
	Windows                  map[string]AutomateStatsWindowSummary `json:"windows"`
	Lists                    []AutomateListStatsSummary            `json:"lists"`
	GlobalAvgSecondsPerTitle float64                               `json:"global_avg_seconds_per_title,omitempty"`
	TimingSampleCount        int                                   `json:"timing_sample_count,omitempty"`
	QualityTiers             map[string]*AutomateQualityTierTiming `json:"quality_tiers,omitempty"`
}

type siloCatalogItem struct {
	ContentID  string   `json:"content_id"`
	Type       string   `json:"type"`
	Title      string   `json:"title,omitempty"`
	Year       int      `json:"year,omitempty"`
	Status     string   `json:"status,omitempty"`
	AddedAt    string   `json:"added_at,omitempty"`
	TMDBID     string   `json:"tmdb_id"`
	TVDBID     string   `json:"tvdb_id"`
	IMDBID     string   `json:"imdb_id"`
	LibraryIDs []string `json:"library_ids"`
}
