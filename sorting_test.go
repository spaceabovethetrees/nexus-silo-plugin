package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func int64Ptr(v int64) *int64 { return &v }

func newSortingTestApp(t *testing.T, handler http.Handler) *App {
	t.Helper()
	app := newTestAppForTracer(t)
	if handler != nil {
		cli := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, r)
				return rec.Result(), nil
			}),
		}
		app.httpCli = cli
		app.siloCli = cli
	}
	return app
}

func TestLegacyStateMigrationPreserveOrderToSortOrder(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	legacyJSON := `{
  "mdblist_api_key": "k1",
  "silo_api_key": "k2",
  "rules": {
    "101": { "list_id": 101, "enabled": true, "preserve_order": false, "library_ids": ["lib1"] },
    "102": { "list_id": 102, "enabled": true, "preserve_order": true, "library_ids": ["lib1"] },
    "103": { "list_id": 103, "enabled": false, "library_ids": ["lib1"] },
    "104": { "list_id": 104, "enabled": true, "sort_order": "imdb_desc", "preserve_order": false }
  }
}`
	if err := os.WriteFile(statePath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacy state: %v", err)
	}

	app := &App{
		statePath: statePath,
		logPath:   filepath.Join(dir, "sync.log"),
		logDir:    filepath.Join(dir, "logs"),
	}
	app.loadState()

	if got := app.state.Rules[101].SortOrder; got != SortOrderSiloKeep {
		t.Fatalf("rule 101 expected %q, got %q", SortOrderSiloKeep, got)
	}
	if got := app.state.Rules[102].SortOrder; got != SortOrderMDBListDefault {
		t.Fatalf("rule 102 expected %q, got %q", SortOrderMDBListDefault, got)
	}
	if got := app.state.Rules[103].SortOrder; got != SortOrderMDBListDefault {
		t.Fatalf("rule 103 expected %q, got %q", SortOrderMDBListDefault, got)
	}
	if got := app.state.Rules[104].SortOrder; got != SortOrderIMDBDesc {
		t.Fatalf("rule 104 expected %q, got %q", SortOrderIMDBDesc, got)
	}
}

func TestMDBListFetchNoSortParamAndMovieShowMerge(t *testing.T) {
	var seenQuery string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/lists/500/items/":
			// Static list: newest has highest rank (movies 564, 560; shows 563, 559)
			_, _ = w.Write([]byte(`{
				"movies": [
					{"id": 1, "title": "Movie Newest", "rank": 564, "poster": "/m564.jpg", "release_date": "2024-01-01"},
					{"id": 2, "title": "Movie Older", "rank": 560, "poster": "/m560.jpg", "release_date": "2020-01-01"}
				],
				"shows": [
					{"id": 3, "title": "Show Second", "rank": 563, "poster": "/s563.jpg", "release_date": "2023-01-01"},
					{"id": 4, "title": "Show Oldest", "rank": 559, "poster": "/s559.jpg", "release_date": "2019-01-01"}
				],
				"pagination": {"offset": 0, "limit": 1000, "total": 4, "has_more": false}
			}`))
		case "/lists/501/items/":
			// Dynamic list: ascending rank (movies 1, 3; shows 2, 4)
			_, _ = w.Write([]byte(`{
				"movies": [
					{"id": 11, "title": "Dyn Movie 1", "rank": 1, "poster": "/d1.jpg"},
					{"id": 12, "title": "Dyn Movie 3", "rank": 3, "poster": "/d3.jpg"}
				],
				"shows": [
					{"id": 13, "title": "Dyn Show 2", "rank": 2, "poster": "/d2.jpg"},
					{"id": 14, "title": "Dyn Show 4", "rank": 4, "poster": "/d4.jpg"}
				],
				"pagination": {"offset": 0, "limit": 1000, "total": 4, "has_more": false}
			}`))
		default:
			http.NotFound(w, r)
		}
	})

	app := newSortingTestApp(t, handler)
	app.mdblistBaseURL = "https://mdblist.mock"
	app.mu.Lock()
	app.state.MDBListAPIKey = "test-mdb-key"
	app.mu.Unlock()

	// Static list with MaxItems=2 must merge movies+shows and sort BEFORE truncating!
	itemsStatic, postersStatic, err := app.fetchMDBListItemsForMetaSorted(context.Background(), MDBListMeta{ID: 500, Category: "own"}, 2, SortOrderMDBListDefault, "manual")
	if err != nil {
		t.Fatalf("fetch static failed: %v", err)
	}
	if strings.Contains(seenQuery, "sort=") {
		t.Fatalf("must never pass ?sort= to MDBList, got query %q", seenQuery)
	}
	if !strings.Contains(seenQuery, "append_to_response=ratings") {
		t.Fatalf("expected append_to_response with ratings, got query %q", seenQuery)
	}
	if len(itemsStatic) != 2 || itemsStatic[0].Title != "Movie Newest" || itemsStatic[1].Title != "Show Second" {
		t.Fatalf("static mdblist_default + MaxItems=2 failed: %+v", itemsStatic)
	}
	if len(postersStatic) != 2 || !strings.HasSuffix(postersStatic[0], "/m564.jpg") || !strings.HasSuffix(postersStatic[1], "/s563.jpg") {
		t.Fatalf("unexpected static preview posters: %+v", postersStatic)
	}

	// Static list reversed -> oldest rank 559 first
	itemsStaticRev, _, err := app.fetchMDBListItemsForMetaSorted(context.Background(), MDBListMeta{ID: 500, Category: "own"}, 0, SortOrderMDBListReverse, "manual")
	if err != nil {
		t.Fatalf("fetch static reverse failed: %v", err)
	}
	gotRev := []int{itemsStaticRev[0].Rank, itemsStaticRev[1].Rank, itemsStaticRev[2].Rank, itemsStaticRev[3].Rank}
	if gotRev[0] != 559 || gotRev[1] != 560 || gotRev[2] != 563 || gotRev[3] != 564 {
		t.Fatalf("static mdblist_reverse unexpected ranks: %v", gotRev)
	}

	// Dynamic list default -> ascending 1, 2, 3, 4
	itemsDyn, _, err := app.fetchMDBListItemsForMetaSorted(context.Background(), MDBListMeta{ID: 501, Category: "own"}, 0, SortOrderMDBListDefault, "manual")
	if err != nil {
		t.Fatalf("fetch dynamic failed: %v", err)
	}
	gotDyn := []int{itemsDyn[0].Rank, itemsDyn[1].Rank, itemsDyn[2].Rank, itemsDyn[3].Rank}
	if gotDyn[0] != 1 || gotDyn[1] != 2 || gotDyn[2] != 3 || gotDyn[3] != 4 {
		t.Fatalf("dynamic mdblist_default unexpected ranks: %v", gotDyn)
	}

	// Dynamic list reverse -> 4, 3, 2, 1
	itemsDynRev, _, err := app.fetchMDBListItemsForMetaSorted(context.Background(), MDBListMeta{ID: 501, Category: "own"}, 0, SortOrderMDBListReverse, "manual")
	if err != nil {
		t.Fatalf("fetch dynamic reverse failed: %v", err)
	}
	gotDynRev := []int{itemsDynRev[0].Rank, itemsDynRev[1].Rank, itemsDynRev[2].Rank, itemsDynRev[3].Rank}
	if gotDynRev[0] != 4 || gotDynRev[1] != 3 || gotDynRev[2] != 2 || gotDynRev[3] != 1 {
		t.Fatalf("dynamic mdblist_reverse unexpected ranks: %v", gotDynRev)
	}
}

func TestAllSortOrderCriteria(t *testing.T) {
	ctx := context.Background()

	// Mock TMDB handler for TV air dates
	tmdbHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/tv/201":
			_, _ = w.Write([]byte(`{"id":201,"last_air_date":"2026-11-01","next_episode_to_air":{"air_date":"2026-12-15"}}`))
		case "/3/tv/202":
			_, _ = w.Write([]byte(`{"id":202,"last_air_date":"2025-05-10","next_episode_to_air":{"air_date":"2026-12-05"}}`))
		case "/3/tv/203":
			_, _ = w.Write([]byte(`{"id":203,"last_air_date":"2026-11-20","next_episode_to_air":null}`))
		default:
			http.NotFound(w, r)
		}
	})

	app := newSortingTestApp(t, tmdbHandler)
	app.tmdbBaseURL = "https://tmdb.mock/3"
	app.mu.Lock()
	app.state.TMDBAPIKey = "test-tmdb-key"
	app.mu.Unlock()

	baseEntries := func() []mdblistEntry {
		return []mdblistEntry{
			{
				ID: 101, MediaType: "movie", Title: "Charlie", Rank: 30, ReleaseDate: "2022-06-15", ReleaseYear: 2022, Runtime: 95, AddedAt: "2026-01-10T10:00:00",
				Ratings: []mdblistRating{
					{Source: "mdblist", Score: floatPtr(75)},
					{Source: "imdb", Value: floatPtr(7.2), Score: floatPtr(72), Votes: int64Ptr(120000)},
					{Source: "tmdb", Value: floatPtr(70), Score: floatPtr(70), Votes: int64Ptr(4000)},
				},
			},
			{
				ID: 201, MediaType: "series", Title: "alpha show", Rank: 10, ReleaseDate: "2020-03-01", ReleaseYear: 2020, Runtime: 45, AddedAt: "2026-03-05T12:00:00",
				Ratings: []mdblistRating{
					{Source: "mdblist", Score: floatPtr(90)},
					{Source: "imdb", Value: floatPtr(8.9), Score: floatPtr(89), Votes: int64Ptr(500000)},
					{Source: "tmdb", Value: floatPtr(88), Score: floatPtr(88), Votes: int64Ptr(12000)},
				},
			},
			{
				ID: 202, MediaType: "series", Title: "Beta Show", Rank: 20, ReleaseDate: "", ReleaseYear: 2024, Runtime: 0, AddedAt: "2026-02-01T08:00:00",
				Ratings: []mdblistRating{
					{Source: "mdblist", Score: floatPtr(-1)}, // unrated on mdblist
					{Source: "imdb", Value: nil, Score: nil, Votes: nil},
					{Source: "tmdb", Value: floatPtr(62), Score: floatPtr(62), Votes: int64Ptr(1500)},
				},
			},
			{
				ID: 203, MediaType: "series", Title: "Delta Ended", Rank: 5, ReleaseDate: "2018-11-20", ReleaseYear: 2018, Runtime: 150, AddedAt: "",
				Ratings: []mdblistRating{
					{Source: "mdblist", Score: floatPtr(60)},
					{Source: "imdb", Value: floatPtr(6.1), Score: floatPtr(61), Votes: int64Ptr(50000)},
					{Source: "tmdb", Value: nil, Score: nil, Votes: nil},
				},
			},
		}
	}

	idsOf := func(entries []mdblistEntry) []int {
		out := make([]int, len(entries))
		for i, e := range entries {
			out[i] = e.ID
		}
		return out
	}
	assertOrder := func(name string, got, want []int) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: len %d != %d", name, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v, want %v", name, got, want)
			}
		}
	}

	// added_desc (missing added_at last)
	e := baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderAddedDesc)
	assertOrder("added_desc", idsOf(e), []int{201, 202, 101, 203})

	// added_asc (missing added_at last)
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderAddedAsc)
	assertOrder("added_asc", idsOf(e), []int{101, 202, 201, 203})

	// added_desc fallback when added_at missing on all items (static list descending rank)
	noAdded := []mdblistEntry{
		{ID: 1, Rank: 500},
		{ID: 2, Rank: 200},
		{ID: 3, Rank: 10},
	}
	app.SortMDBListEntries(ctx, noAdded, SortOrderAddedDesc)
	assertOrder("added_desc_fallback", idsOf(noAdded), []int{1, 2, 3})
	app.SortMDBListEntries(ctx, noAdded, SortOrderAddedAsc)
	assertOrder("added_asc_fallback", idsOf(noAdded), []int{3, 2, 1})

	// release_desc & release_asc (release_year fallback)
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderReleaseDesc)
	assertOrder("release_desc", idsOf(e), []int{202, 101, 201, 203})
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderReleaseAsc)
	assertOrder("release_asc", idsOf(e), []int{203, 201, 101, 202})

	// tv_last_air_desc (203: 2026-11-20, 201: 2026-11-01, 202: 2025-05-10, 101 movie: 2022-06-15)
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderTVLastAirDesc)
	assertOrder("tv_last_air_desc", idsOf(e), []int{203, 201, 202, 101})

	// tv_next_air_asc (upcoming soonest first: 202 [Dec 5], 201 [Dec 15]; remaining sorted release_date desc: 101 [2022], 203 [2018])
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderTVNextAirAsc)
	assertOrder("tv_next_air_asc", idsOf(e), []int{202, 201, 101, 203})

	// Graceful fallback without TMDB key
	app.mu.Lock()
	app.state.TMDBAPIKey = ""
	app.mu.Unlock()
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderTVLastAirDesc)
	assertOrder("tv_last_air_desc_no_tmdb", idsOf(e), []int{202, 101, 201, 203})

	// score_desc & score_asc (unrated -1 last)
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderScoreDesc)
	assertOrder("score_desc", idsOf(e), []int{201, 101, 203, 202})
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderScoreAsc)
	assertOrder("score_asc", idsOf(e), []int{203, 101, 201, 202})

	// imdb_desc & imdb_asc (unrated 202 last)
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderIMDBDesc)
	assertOrder("imdb_desc", idsOf(e), []int{201, 101, 203, 202})
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderIMDBAsc)
	assertOrder("imdb_asc", idsOf(e), []int{203, 101, 201, 202})

	// tmdb_desc & tmdb_asc (unrated 203 last)
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderTMDBDesc)
	assertOrder("tmdb_desc", idsOf(e), []int{201, 101, 202, 203})
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderTMDBAsc)
	assertOrder("tmdb_asc", idsOf(e), []int{202, 101, 201, 203})

	// popularity_desc (500k, 120k, 50k, 1.5k)
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderPopularityDesc)
	assertOrder("popularity_desc", idsOf(e), []int{201, 101, 203, 202})

	// runtime_desc & runtime_asc (zero runtime 202 last in both)
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderRuntimeDesc)
	assertOrder("runtime_desc", idsOf(e), []int{203, 101, 201, 202})
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderRuntimeAsc)
	assertOrder("runtime_asc", idsOf(e), []int{201, 101, 203, 202})

	// title_asc & title_desc (case-insensitive)
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderTitleAsc)
	assertOrder("title_asc", idsOf(e), []int{201, 202, 101, 203})
	e = baseEntries()
	app.SortMDBListEntries(ctx, e, SortOrderTitleDesc)
	assertOrder("title_desc", idsOf(e), []int{203, 101, 202, 201})
}

func TestRandomEventSyncPreservesExistingOrderAndSiloKeepSkipsOrder(t *testing.T) {
	var mu sync.Mutex
	orderCalls := 0
	lastOrderedIDs := []string(nil)
	existingMembers := []string{"m-3", "m-1", "m-2"}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/lists/700/items/":
			_, _ = w.Write([]byte(`{
				"movies": [
					{"id": 1, "title": "One", "rank": 1},
					{"id": 2, "title": "Two", "rank": 2},
					{"id": 3, "title": "Three", "rank": 3},
					{"id": 4, "title": "Four", "rank": 4}
				],
				"shows": [],
				"pagination": {"offset": 0, "limit": 1000, "total": 4, "has_more": false}
			}`))
		case r.URL.Path == "/api/v2/admin/collections":
			_, _ = w.Write([]byte(`{"items":[{"id":"col-700","title":"Test List","management_key":"mdblist:700","library_ids":["lib1"]}]}`))
		case r.URL.Path == "/api/v2/admin/collections/col-700" && r.Method == http.MethodPatch:
			_, _ = w.Write([]byte(`{"id":"col-700"}`))
		case r.URL.Path == "/api/v2/admin/collections/col-700/items" && r.Method == http.MethodGet:
			mu.Lock()
			defer mu.Unlock()
			var items []map[string]any
			for i, cid := range existingMembers {
				items = append(items, map[string]any{"media_item_id": cid, "position": i})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "page": map[string]any{"has_more": false}})
		case strings.HasPrefix(r.URL.Path, "/api/v2/admin/collections/col-700/items/") && r.URL.Path != "/api/v2/admin/collections/col-700/items/order" && r.Method == http.MethodPut:
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v2/admin/collections/col-700/items/order" && r.Method == http.MethodPut:
			var body struct {
				OrderedIDs []string `json:"ordered_ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			orderCalls++
			lastOrderedIDs = body.OrderedIDs
			existingMembers = append([]string(nil), body.OrderedIDs...)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ordered_ids":[]}`))
		case r.URL.Path == "/api/v2/admin/catalog/items":
			mt := r.URL.Query().Get("type")
			if mt == "series" {
				_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[
				{"content_id":"m-1","type":"movie","tmdb_id":"1","library_ids":["lib1"]},
				{"content_id":"m-2","type":"movie","tmdb_id":"2","library_ids":["lib1"]},
				{"content_id":"m-3","type":"movie","tmdb_id":"3","library_ids":["lib1"]},
				{"content_id":"m-4","type":"movie","tmdb_id":"4","library_ids":["lib1"]}
			],"page":{"has_more":false}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	app := newSortingTestApp(t, handler)
	app.mdblistBaseURL = "https://mdblist.mock"
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key"
	app.state.SiloAPIKey = "silo-key"
	app.state.SiloBaseURL = "https://silo.mock"
	disabledPoster := false
	app.state.PosterSettings.EnabledByDefault = &disabledPoster
	app.state.CachedLists = []MDBListMeta{{ID: 700, Name: "Test List", Category: "own"}}
	app.state.Rules = map[int]*ListSyncRule{
		700: {ListID: 700, Enabled: true, LibraryIDs: []string{"lib1"}, SortOrder: SortOrderRandom, SiloCollectionID: "col-700"},
	}
	app.mu.Unlock()

	// 1. Event sync with SortOrderRandom must keep existing relative order m-3 -> m-1 -> m-2 and insert m-4
	if err := app.SyncAllEnabled(context.Background(), 700, "event"); err != nil {
		t.Fatalf("event sync random failed: %v", err)
	}
	mu.Lock()
	gotIDs := append([]string(nil), lastOrderedIDs...)
	callsAfterEvent := orderCalls
	mu.Unlock()
	if callsAfterEvent != 1 || len(gotIDs) != 4 {
		t.Fatalf("expected 1 order call with 4 items, got calls=%d ids=%v", callsAfterEvent, gotIDs)
	}
	var withoutNew []string
	for _, id := range gotIDs {
		if id != "m-4" {
			withoutNew = append(withoutNew, id)
		}
	}
	if !sameOrderedIDs(withoutNew, []string{"m-3", "m-1", "m-2"}) {
		t.Fatalf("event_sync reshuffled existing items! got=%v", gotIDs)
	}

	// 2. Switching to silo_keep and running sync must NOT call /items/order even if Silo order differs from MDBList
	app.mu.Lock()
	app.state.Rules[700].SortOrder = SortOrderSiloKeep
	app.mu.Unlock()
	if err := app.SyncAllEnabled(context.Background(), 700, "manual"); err != nil {
		t.Fatalf("silo_keep sync failed: %v", err)
	}
	mu.Lock()
	callsAfterSiloKeep := orderCalls
	mu.Unlock()
	if callsAfterSiloKeep != 1 {
		t.Fatalf("expected silo_keep to skip /items/order, got %d total order calls", callsAfterSiloKeep)
	}
}

func TestOver200ItemOrderingFullBatchAndSplitFallback(t *testing.T) {
	const totalItems = 210

	runScenario := func(t *testing.T, rejectOver200Batch bool) {
		t.Helper()
		var mu sync.Mutex
		siloMembers := make([]string, totalItems)
		siloPos := make(map[string]int, totalItems)
		var mdbMovies []map[string]any
		var catItems []map[string]any
		// Initially Silo has items in reverse order (210..1); MDBList has rank 1..210
		for i := 0; i < totalItems; i++ {
			idNum := i + 1
			cid := fmt.Sprintf("m-%03d", idNum)
			mdbMovies = append(mdbMovies, map[string]any{
				"id": idNum, "title": fmt.Sprintf("Title %03d", idNum), "rank": idNum,
			})
			catItems = append(catItems, map[string]any{
				"content_id": cid, "type": "movie", "tmdb_id": strconv.Itoa(idNum), "library_ids": []string{"lib1"},
			})
			revIdx := totalItems - 1 - i
			siloMembers[revIdx] = cid
			siloPos[cid] = revIdx
		}
		// In split mode, pre-align one item in the tail (idx 205) so we verify it is skipped!
		if rejectOver200Batch {
			cid205 := fmt.Sprintf("m-%03d", 206)
			siloPos[cid205] = 205
		}

		var putOrderLens []int
		var perItemPutPositions []int

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/lists/800/items/":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"movies": mdbMovies,
					"shows":  []any{},
					"pagination": map[string]any{
						"offset": 0, "limit": 1000, "total": totalItems, "has_more": false,
					},
				})
			case r.URL.Path == "/api/v2/admin/collections":
				_, _ = w.Write([]byte(`{"items":[{"id":"col-800","title":"Big List","management_key":"mdblist:800","library_ids":["lib1"]}]}`))
			case r.URL.Path == "/api/v2/admin/collections/col-800" && r.Method == http.MethodPatch:
				_, _ = w.Write([]byte(`{"id":"col-800"}`))
			case r.URL.Path == "/api/v2/admin/catalog/items":
				if r.URL.Query().Get("type") == "series" {
					_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": catItems,
					"page":  map[string]any{"has_more": false},
				})
			case r.URL.Path == "/api/v2/admin/collections/col-800/items" && r.Method == http.MethodGet:
				mu.Lock()
				defer mu.Unlock()
				cur := r.URL.Query().Get("cursor")
				start := 0
				if cur == "p2" {
					start = 200
				}
				end := start + 200
				if end > len(siloMembers) {
					end = len(siloMembers)
				}
				var pageItems []map[string]any
				for _, cid := range siloMembers[start:end] {
					pageItems = append(pageItems, map[string]any{"media_item_id": cid, "position": siloPos[cid]})
				}
				hasMore := end < len(siloMembers)
				nextCur := ""
				if hasMore {
					nextCur = "p2"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": pageItems,
					"page":  map[string]any{"has_more": hasMore, "next_cursor": nextCur},
				})
			case r.URL.Path == "/api/v2/admin/collections/col-800/items/order" && r.Method == http.MethodPut:
				var body struct {
					OrderedIDs []string `json:"ordered_ids"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				defer mu.Unlock()
				putOrderLens = append(putOrderLens, len(body.OrderedIDs))
				if rejectOver200Batch && len(body.OrderedIDs) > 200 {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"detail":"max 200 items"}`))
					return
				}
				for idx, cid := range body.OrderedIDs {
					siloPos[cid] = idx
				}
				if len(body.OrderedIDs) == totalItems {
					siloMembers = append([]string(nil), body.OrderedIDs...)
				}
				_, _ = w.Write([]byte(`{"ordered_ids":[]}`))
			case strings.HasPrefix(r.URL.Path, "/api/v2/admin/collections/col-800/items/") && r.Method == http.MethodPut:
				cid := strings.TrimPrefix(r.URL.Path, "/api/v2/admin/collections/col-800/items/")
				var body struct {
					Position int `json:"position"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				siloPos[cid] = body.Position
				perItemPutPositions = append(perItemPutPositions, body.Position)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		})

		app := newSortingTestApp(t, handler)
		app.mdblistBaseURL = "https://mdblist.mock"
		app.mu.Lock()
		app.state.MDBListAPIKey = "mdb-key"
		app.state.SiloAPIKey = "silo-key"
		app.state.SiloBaseURL = "https://silo.mock"
		disabledPoster := false
		app.state.PosterSettings.EnabledByDefault = &disabledPoster
		app.state.CachedLists = []MDBListMeta{{ID: 800, Name: "Big List", Category: "own"}}
		app.state.Rules = map[int]*ListSyncRule{
			800: {ListID: 800, Enabled: true, LibraryIDs: []string{"lib1"}, SortOrder: SortOrderMDBListDefault, SiloCollectionID: "col-800"},
		}
		app.mu.Unlock()

		if err := app.SyncAllEnabled(context.Background(), 800, "manual"); err != nil {
			t.Fatalf("sync 200+ failed: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if rejectOver200Batch {
			if len(putOrderLens) != 2 || putOrderLens[0] != totalItems || putOrderLens[1] != 200 {
				t.Fatalf("expected fallback /items/order lengths [210, 200], got %v", putOrderLens)
			}
			// Items 200..209 = 10 items, minus 1 pre-aligned at index 205 = 9 updates
			if len(perItemPutPositions) != 9 {
				t.Fatalf("expected 9 tail per-item PUTs (skipping pre-aligned 205), got %d (%v)", len(perItemPutPositions), perItemPutPositions)
			}
			if perItemPutPositions[0] != 200 {
				t.Fatalf("expected 0-based position 200 first, got %d", perItemPutPositions[0])
			}
		} else {
			if len(putOrderLens) != 1 || putOrderLens[0] != totalItems {
				t.Fatalf("expected single full-batch /items/order length %d, got %v", totalItems, putOrderLens)
			}
		}
		for i := 0; i < totalItems; i++ {
			cid := fmt.Sprintf("m-%03d", i+1)
			if siloPos[cid] != i {
				t.Fatalf("expected %s at position %d, got %d", cid, i, siloPos[cid])
			}
		}
	}

	t.Run("FullBatch210", func(t *testing.T) { runScenario(t, false) })
	t.Run("Split200PlusFallback", func(t *testing.T) { runScenario(t, true) })
}

func TestPreviewPostersRefreshEndpoint(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/lists/900/items/" {
			_, _ = w.Write([]byte(`{
				"movies": [
					{"id": 1, "title": "Low Score", "rank": 1, "poster": "/low.jpg", "ratings": [{"source":"mdblist","score":40}]},
					{"id": 2, "title": "Top Score", "rank": 2, "poster": "/top.jpg", "ratings": [{"source":"mdblist","score":95}]}
				],
				"shows": [],
				"pagination": {"offset": 0, "limit": 1000, "total": 2, "has_more": false}
			}`))
			return
		}
		http.NotFound(w, r)
	})

	app := newSortingTestApp(t, handler)
	app.mdblistBaseURL = "https://mdblist.mock"
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key"
	app.state.CachedLists = []MDBListMeta{{ID: 900, Name: "Scored List", Category: "own"}}
	app.state.Rules = map[int]*ListSyncRule{
		900: {ListID: 900, Enabled: true, LibraryIDs: []string{"lib1"}, SortOrder: SortOrderMDBListDefault},
	}
	app.mu.Unlock()

	mux := app.buildHTTPMux()
	req := httptest.NewRequest(http.MethodPost, "/api/lists/preview-posters?list_id=900&sort_order=score_desc", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var out struct {
		OK             bool     `json:"ok"`
		PreviewPosters []string `json:"preview_posters"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(out.PreviewPosters) != 2 || !strings.HasSuffix(out.PreviewPosters[0], "/top.jpg") {
		t.Fatalf("expected /top.jpg first for score_desc, got %v", out.PreviewPosters)
	}
}

func TestOver200DryRunTraceAndSortOrderLogging(t *testing.T) {
	const totalItems = 205
	var mdbMovies []map[string]any
	var catItems []map[string]any
	for i := 0; i < totalItems; i++ {
		idNum := i + 1
		mdbMovies = append(mdbMovies, map[string]any{
			"id": idNum, "title": fmt.Sprintf("Item %03d", idNum), "rank": idNum,
		})
		catItems = append(catItems, map[string]any{
			"content_id": fmt.Sprintf("m-%03d", idNum), "type": "movie", "tmdb_id": strconv.Itoa(idNum), "library_ids": []string{"lib1"},
		})
	}

	mutated := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet && strings.Contains(r.URL.Path, "/collections") {
			mutated = true
		}
		switch {
		case r.URL.Path == "/lists/950/items/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"movies":     mdbMovies,
				"shows":      []any{},
				"pagination": map[string]any{"offset": 0, "limit": 1000, "total": totalItems, "has_more": false},
			})
		case r.URL.Path == "/api/v2/admin/collections":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.URL.Path == "/api/v2/admin/catalog/items":
			if r.URL.Query().Get("type") == "series" {
				_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": catItems, "page": map[string]any{"has_more": false}})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	app := newSortingTestApp(t, handler)
	app.mdblistBaseURL = "https://mdblist.mock"
	app.mu.Lock()
	app.state.MDBListAPIKey = "mdb-key"
	app.state.SiloAPIKey = "silo-key"
	app.state.SiloBaseURL = "https://silo.mock"
	app.state.DebugAndSimulate = true
	app.state.DryRunMode = true
	app.state.DebugLogging = true
	disabledPoster := false
	app.state.PosterSettings.EnabledByDefault = &disabledPoster
	app.state.CachedLists = []MDBListMeta{{ID: 950, Name: "DryRun 205", Category: "own"}}
	app.state.Rules = map[int]*ListSyncRule{
		950: {ListID: 950, Enabled: true, LibraryIDs: []string{"lib1"}, SortOrder: SortOrderTitleDesc},
	}
	app.mu.Unlock()

	if err := app.SyncAllEnabled(context.Background(), 950, "manual"); err != nil {
		t.Fatalf("dry-run sync 205 failed: %v", err)
	}
	if mutated {
		t.Fatal("dry-run mode must not mutate Silo collections")
	}

	logs := app.readLogs()
	foundReorder := false
	foundSortOrderEval := false
	for _, entry := range logs {
		if entry.Step == "DRY_RUN" && strings.Contains(entry.Message, "REORDER_ITEMS") && strings.Contains(entry.Details, "200+") && strings.Contains(entry.Details, "title_desc") {
			foundReorder = true
		}
		if entry.Step == "EVAL_RULE" && entry.Meta["sort_order"] == SortOrderTitleDesc {
			foundSortOrderEval = true
		}
	}
	if !foundReorder || !foundSortOrderEval {
		t.Fatalf("expected Dry-Run 200+ REORDER_ITEMS and sort_order EVAL_RULE in RunTracer logs (foundReorder=%v foundSortOrderEval=%v)", foundReorder, foundSortOrderEval)
	}
}

func TestLiveSortingAndOver200VerificationOptional(t *testing.T) {
	if os.Getenv("NEXUS_LIVE_SORT_TEST") != "1" {
		t.Skip("set NEXUS_LIVE_SORT_TEST=1 to run live sorting and 200+ verification")
	}
	mdbKey := strings.TrimSpace(os.Getenv("MDBLIST_API_KEY"))
	siloURL := strings.TrimRight(strings.TrimSpace(os.Getenv("SILO_URL")), "/")
	siloKey := strings.TrimSpace(os.Getenv("SILO_KEY"))
	tmdbKey := strings.TrimSpace(os.Getenv("TMDB_API_KEY"))
	if mdbKey == "" || siloURL == "" || siloKey == "" {
		t.Fatalf("missing required env vars (MDBLIST_API_KEY, SILO_URL, SILO_KEY)")
	}

	app := newTestAppForTracer(t)
	app.mdblistBaseURL = ""
	app.tmdbBaseURL = ""
	app.httpCli = &http.Client{Timeout: 20 * time.Second}
	app.siloCli = &http.Client{Timeout: 20 * time.Second}
	app.mu.Lock()
	app.state.MDBListAPIKey = mdbKey
	app.state.SiloAPIKey = siloKey
	app.state.TMDBAPIKey = tmdbKey
	app.state.SiloBaseURL = siloURL
	disabledPoster := false
	app.state.PosterSettings.EnabledByDefault = &disabledPoster
	app.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	creds, _ := app.ValidateAllCredentials(ctx)
	if !app.areRequiredCredentialsValid() {
		t.Fatalf("live credentials validation failed: %+v", creds)
	}

	// 1. Verify IMDb Watchlist (#249806) sorting across movies + shows without ?sort=
	imdbMeta := MDBListMeta{ID: 249806, Name: "IMDb Watchlist", Category: "own", Type: "static"}
	itemsDef, postersDef, err := app.fetchMDBListItemsForMetaSorted(ctx, imdbMeta, 0, SortOrderMDBListDefault, "manual")
	if err != nil {
		t.Fatalf("fetch IMDb Watchlist mdblist_default failed: %v", err)
	}
	if len(itemsDef) < 100 {
		t.Fatalf("expected large IMDb Watchlist, got %d items", len(itemsDef))
	}
	if itemsDef[0].Rank < itemsDef[len(itemsDef)-1].Rank {
		t.Fatalf("expected IMDb Watchlist mdblist_default rank descending, got first=%d last=%d", itemsDef[0].Rank, itemsDef[len(itemsDef)-1].Rank)
	}
	t.Logf("IMDb Watchlist mdblist_default: count=%d first=%q (rank=%d, type=%s) last=%q (rank=%d, type=%s) posters=%d",
		len(itemsDef), itemsDef[0].Title, itemsDef[0].Rank, itemsDef[0].MediaType, itemsDef[len(itemsDef)-1].Title, itemsDef[len(itemsDef)-1].Rank, itemsDef[len(itemsDef)-1].MediaType, len(postersDef))

	itemsRev, _, err := app.fetchMDBListItemsForMetaSorted(ctx, imdbMeta, 0, SortOrderMDBListReverse, "manual")
	if err != nil {
		t.Fatalf("fetch IMDb Watchlist mdblist_reverse failed: %v", err)
	}
	if itemsRev[0].ID != itemsDef[len(itemsDef)-1].ID || itemsRev[len(itemsRev)-1].ID != itemsDef[0].ID {
		t.Fatalf("mdblist_reverse did not mirror reverse of mdblist_default")
	}

	itemsAddedDesc, _, err := app.fetchMDBListItemsForMetaSorted(ctx, imdbMeta, 0, SortOrderAddedDesc, "manual")
	if err != nil {
		t.Fatalf("fetch IMDb Watchlist added_desc failed: %v", err)
	}
	if itemsAddedDesc[0].ID != itemsDef[0].ID {
		t.Fatalf("expected added_desc fallback to match mdblist_default on static IMDb Watchlist: got %q vs %q", itemsAddedDesc[0].Title, itemsDef[0].Title)
	}

	// 2. Verify 200+ item ordering on live Silo using a temporary isolated test collection (cleaned up automatically).
	catalog, err := app.buildSiloCatalogIndex(ctx)
	if err != nil {
		t.Fatalf("buildSiloCatalogIndex failed: %v", err)
	}
	var sampleCIDs []string
	var sampleLibIDs []string
	libSet := make(map[string]bool)
	for _, ci := range catalog {
		if ci.ContentID == "" {
			continue
		}
		sampleCIDs = append(sampleCIDs, ci.ContentID)
		for _, lid := range ci.LibraryIDs {
			if !libSet[lid] {
				libSet[lid] = true
				sampleLibIDs = append(sampleLibIDs, lid)
			}
		}
		if len(sampleCIDs) >= 210 {
			break
		}
	}
	if len(sampleCIDs) < 205 {
		t.Skipf("Silo catalog has only %d items (<205), skipping live 200+ test", len(sampleCIDs))
	}

	const tmpListID = 999888777
	app.mu.Lock()
	app.state.Rules[tmpListID] = &ListSyncRule{
		ListID:        tmpListID,
		Enabled:       true,
		CustomTitle:   "__nexus_live_200plus_verify__",
		LibraryIDs:    sampleLibIDs,
		SortOrder:     SortOrderMDBListDefault,
		HideWhenEmpty: true,
	}
	app.mu.Unlock()

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		_ = app.DeleteSiloCollection(cleanCtx, tmpListID)
	})

	colID, _, err := app.saveCollectionWithFallback(ctx, nil, "", app.state.Rules[tmpListID], "__nexus_live_200plus_verify__", "", "hidden", "mdblist:999888777", sampleLibIDs[0])
	if err != nil || colID == "" {
		t.Fatalf("create temp live test collection failed: colID=%q err=%v", colID, err)
	}
	app.mu.Lock()
	app.state.Rules[tmpListID].SiloCollectionID = colID
	app.mu.Unlock()

	// Insert in reverse order first so Silo starts unordered
	for i := len(sampleCIDs) - 1; i >= 0; i-- {
		for attempt := 0; attempt < 6; attempt++ {
			_, code, putErr := app.siloRequest(ctx, http.MethodPut, fmt.Sprintf("/api/v2/admin/collections/%s/items/%s", colID, sampleCIDs[i]), map[string]any{
				"position": len(sampleCIDs) - 1 - i,
			}, map[string]string{"If-Match": "*"})
			if putErr == nil {
				break
			}
			if code == http.StatusTooManyRequests {
				time.Sleep(1100 * time.Millisecond)
				continue
			}
			t.Fatalf("insert item %d failed: %v", i, putErr)
		}
	}

	trace := app.StartRunTrace("SYNC", "live_verify", false)
	app.applyCollectionOrder(ctx, trace, colID, "__nexus_live_200plus_verify__", tmpListID, SortOrderMDBListDefault, sampleCIDs, map[string]int{})

	// Read back all items across cursor pages and confirm exact order + contiguous 0..N-1 positions
	var gotIDs []string
	var gotPos []int
	cursor := ""
	for {
		mq := url.Values{}
		mq.Set("limit", "200")
		if cursor != "" {
			mq.Set("cursor", cursor)
		}
		path := "/api/v2/admin/collections/" + colID + "/items?" + mq.Encode()
		raw, _, gErr := app.siloRequest(ctx, http.MethodGet, path, nil, nil)
		if gErr != nil {
			t.Fatalf("get temp collection items failed: %v", gErr)
		}
		var page struct {
			Items []struct {
				MediaItemID string `json:"media_item_id"`
				Position    int    `json:"position"`
			} `json:"items"`
			Page struct {
				NextCursor string `json:"next_cursor"`
				HasMore    bool   `json:"has_more"`
			} `json:"page"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatalf("decode page failed: %v", err)
		}
		for _, it := range page.Items {
			gotIDs = append(gotIDs, it.MediaItemID)
			gotPos = append(gotPos, it.Position)
		}
		if !page.Page.HasMore || page.Page.NextCursor == "" {
			break
		}
		cursor = page.Page.NextCursor
	}
	if !sameOrderedIDs(gotIDs, sampleCIDs) {
		t.Fatalf("live 200+ order mismatch: len(got)=%d len(want)=%d firstGot=%v firstWant=%v", len(gotIDs), len(sampleCIDs), gotIDs[:3], sampleCIDs[:3])
	}
	if !positionsContiguous(gotPos) {
		t.Fatalf("live 200+ positions not contiguous 0..%d: tail=%v", len(sampleCIDs)-1, gotPos[198:])
	}
	t.Logf("Live Silo 200+ verification passed: %d items ordered contiguously 0..%d", len(gotIDs), len(gotIDs)-1)
}
