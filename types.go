package main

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

// MDBListMeta describes an MDBList list returned by the user/liked/external endpoints.
type MDBListMeta struct {
	ID            int     `json:"id"`
	Name          string  `json:"name"`
	Slug          string  `json:"slug"`
	UserName      string  `json:"user_name"`
	Description   *string `json:"description"`
	MediaType     *string `json:"mediatype"` // "movie", "show" or nil (mixed)
	Items         int     `json:"items"`
	Type          string  `json:"type"`     // "dynamic", "static", "ai", "feed"
	Category      string  `json:"category"` // "own", "liked", "external"
	Private       bool    `json:"private"`
	LastUpdatedAt *string `json:"last_updated_at"`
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
	MDBListAPIKey   string                `json:"mdblist_api_key"`
	SiloAPIKey      string                `json:"silo_api_key"`
	SiloBaseURL     string                `json:"silo_base_url"`
	AutoSyncOnEvent *bool                 `json:"auto_sync_on_event"`
	RateLimit       RateLimitInfo         `json:"rate_limit"`
	CachedLists     []MDBListMeta         `json:"cached_lists"`
	Rules           map[int]*ListSyncRule `json:"rules"`
	LastFullSync    string                `json:"last_full_sync"`
	LastSyncTrigger string                `json:"last_sync_trigger"` // "manual", "scheduled", or "event"
	LastRefreshAt   string                `json:"last_refresh_at"`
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
