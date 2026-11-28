package main

// WatchlistListID is the reserved sentinel ID used for the user's personal MDBList Watchlist.
const WatchlistListID = -1

// LogEntry represents a single persisted diagnostic log record.
type LogEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`    // "INFO", "WARN", "ERROR"
	Category  string `json:"category"` // "SYNC", "REFRESH", "API", "COLLECTION", "CONFIG", "EVENT"
	Message   string `json:"message"`
	Details   string `json:"details,omitempty"`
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
	Source         string   `json:"source,omitempty"`
	Type           string   `json:"type"`     // "dynamic", "static", "ai", "feed", "watchlist", "official"
	Category       string   `json:"category"` // "own", "liked", "external", "watchlist", "official"
	Private        bool     `json:"private"`
	LastUpdatedAt  *string  `json:"last_updated_at"`
	PreviewPosters []string `json:"preview_posters,omitempty"`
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
	Limits            MDBListUserLimits `json:"limits"`
	ListsUsed         int               `json:"lists_used"`
	ExternalListsUsed int               `json:"external_lists_used"`
	AIListsUsed       int               `json:"ai_lists_used"`
}

// MDBListTopGenre describes the user's top watched genre from GET /user/stats.
type MDBListTopGenre struct {
	Name  string  `json:"name"`
	Count int     `json:"count"`
	Pct   float64 `json:"pct"`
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
	Year         int     `json:"year"`
	LastYear     int     `json:"last_year"`
	AllTime      int     `json:"all_time"`
	RuntimeHours float64 `json:"runtime_hours"`
	AvgRating    float64 `json:"avg_rating"`
	Rated        int     `json:"rated"`
}

// MDBListShowStats captures TV show watch statistics.
type MDBListShowStats struct {
	Year       int     `json:"year"`
	LastYear   int     `json:"last_year"`
	AllTime    int     `json:"all_time"`
	Completed  int     `json:"completed"`
	InProgress int     `json:"in_progress"`
	AvgRating  float64 `json:"avg_rating"`
	Rated      int     `json:"rated"`
}

// MDBListEpisodeStats captures episode watch statistics.
type MDBListEpisodeStats struct {
	Year         int     `json:"year"`
	LastYear     int     `json:"last_year"`
	AllTime      int     `json:"all_time"`
	RuntimeHours float64 `json:"runtime_hours"`
}

// MDBListRuntimeStats captures total watch time across current year and all-time.
type MDBListRuntimeStats struct {
	YearHours    float64 `json:"year_hours"`
	YearDays     float64 `json:"year_days"`
	AllTimeHours float64 `json:"all_time_hours"`
	AllTimeDays  float64 `json:"all_time_days"`
}

// MDBListStats captures the user's watch history statistics from GET /user/stats.
type MDBListStats struct {
	CurrentYear    int                 `json:"current_year"`
	LastYear       int                 `json:"last_year"`
	FirstWatchedAt string              `json:"first_watched_at"`
	LastWatchedAt  string              `json:"last_watched_at"`
	Summary        MDBListStatsSummary `json:"summary"`
	Movies         MDBListMovieStats   `json:"movies"`
	Shows          MDBListShowStats    `json:"shows"`
	Episodes       MDBListEpisodeStats `json:"episodes"`
	Runtime        MDBListRuntimeStats `json:"runtime"`
}

// MDBListAchievement represents a single badge or in-progress milestone from GET /user/achievements.
type MDBListAchievement struct {
	Code        string  `json:"code"`
	Period      string  `json:"period"`
	Family      string  `json:"family"`
	Category    string  `json:"category"`
	Tier        string  `json:"tier"`
	TierName    string  `json:"tier_name"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Icon        string  `json:"icon"`
	Threshold   float64 `json:"threshold"`
	RarityPct   float64 `json:"rarity_pct"`
	Unlocked    bool    `json:"unlocked"`
	UnlockedAt  string  `json:"unlocked_at"`
	PinnedOrder *int    `json:"pinned_order"`
	Progress    float64 `json:"progress"`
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

// ListSyncRule stores per-list sync configuration and last known Silo collection state.
type ListSyncRule struct {
	ListID                 int      `json:"list_id"`
	Enabled                bool     `json:"enabled"`
	CustomTitle            string   `json:"custom_title"`
	Description            string   `json:"description"`
	LastSyncedDescription  string   `json:"last_synced_description"`
	DescriptionInitialized bool     `json:"description_initialized"`
	LibraryIDs             []string `json:"library_ids"`
	PreserveOrder      bool     `json:"preserve_order"`
	HideWhenEmpty      bool     `json:"hide_when_empty"`
	MaxItems           int      `json:"max_items"`
	SiloCollectionID   string   `json:"silo_collection_id"`
	DeletedInSilo      bool     `json:"deleted_in_silo"`
	PendingLibraryPush bool     `json:"pending_library_push,omitempty"`
	PendingTitlePush   bool     `json:"pending_title_push,omitempty"`
	LastSyncAt         string   `json:"last_sync_at"`
	LastMatchedCount   int      `json:"last_matched_count"`
	LastTotalCount     int      `json:"last_total_count"`
	LastStatus         string   `json:"last_status"`
}

// PluginState is persisted to state.json across plugin restarts.
type PluginState struct {
	MDBListAPIKey   string                      `json:"mdblist_api_key"`
	SiloAPIKey      string                      `json:"silo_api_key"`
	SiloBaseURL     string                      `json:"silo_base_url"`
	AutoSyncOnEvent *bool                       `json:"auto_sync_on_event"`
	RateLimit       RateLimitInfo               `json:"rate_limit"`
	Profile         *MDBListProfile             `json:"profile,omitempty"`
	Stats           *MDBListStats               `json:"stats,omitempty"`
	Achievements    *MDBListAchievementsSummary `json:"achievements,omitempty"`
	CachedLists     []MDBListMeta               `json:"cached_lists"`
	Rules           map[int]*ListSyncRule       `json:"rules"`
	LastFullSync    string                      `json:"last_full_sync"`
	LastSyncTrigger string                      `json:"last_sync_trigger"` // "manual", "scheduled", or "event"
	LastRefreshAt   string                      `json:"last_refresh_at"`
}

// SiloLibrary represents a configured media library in Silo Server.
type SiloLibrary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"` // "movies" or "series"
	Enabled bool   `json:"enabled"`
}

// SchedulerInfo summarizes the Silo Server scheduled task configuration for this plugin.
type SchedulerInfo struct {
	Found       bool   `json:"found"`
	TaskKey     string `json:"task_key"`
	Enabled     bool   `json:"enabled"`
	State       string `json:"state"`
	TriggerType string `json:"trigger_type"` // "daily", "interval", "manual"
	TimeOfDay   string `json:"time_of_day"`
	IntervalMs  int64  `json:"interval_ms"`
	NextRunAt   string `json:"next_run_at"`
	LastRunAt   string `json:"last_run_at"`
	LastStatus  string `json:"last_status"`
}

// JobRequest represents an asynchronous background task queued for runJobWorker.
type JobRequest struct {
	Kind         string // "refresh", "sync", "event_sync"
	SingleListID int
	Trigger      string
}

// JobStatus exposes current background job progress to the Admin UI.
type JobStatus struct {
	Running   bool   `json:"running"`
	Kind      string `json:"kind"`
	Detail    string `json:"detail"`
	LastError string `json:"last_error"`
}

type mdblistEntry struct {
	ID        int    `json:"id"`
	MediaType string `json:"mediatype"`
	IMDBID    string `json:"imdb_id"`
	TVDBID    int    `json:"tvdb_id"`
	Title     string `json:"title"`
	Rank      int    `json:"rank"`
	Poster    string `json:"poster,omitempty"`
	IDs       struct {
		TMDB int    `json:"tmdb"`
		IMDB string `json:"imdb"`
		TVDB int    `json:"tvdb"`
	} `json:"ids"`
}

type siloCatalogItem struct {
	ContentID  string   `json:"content_id"`
	Type       string   `json:"type"`
	TMDBID     string   `json:"tmdb_id"`
	TVDBID     string   `json:"tvdb_id"`
	IMDBID     string   `json:"imdb_id"`
	LibraryIDs []string `json:"library_ids"`
}
