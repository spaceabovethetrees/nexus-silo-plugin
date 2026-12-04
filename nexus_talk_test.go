package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func jsonResponse(status int, body any) *http.Response {
	raw, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(raw)),
	}
}

func htmlResponse(status int, finalURL, htmlBody string) *http.Response {
	req, _ := http.NewRequest(http.MethodGet, finalURL, nil)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(htmlBody)),
		Request:    req,
	}
}

func TestShareProviderRegistry_VertigoCanonicalURLsAndSSRF(t *testing.T) {
	mockCli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			switch {
			case strings.Contains(u, "rottentomatoes.com/m/vertigo"):
				return htmlResponse(200, "https://www.rottentomatoes.com/m/vertigo", `
					<html><head>
						<meta property="og:title" content="Vertigo">
						<script type="application/ld+json">{"@context":"https://schema.org","@type":"Movie","name":"Vertigo","dateCreated":"1958-05-09"}</script>
					</head></html>`), nil
			case strings.Contains(u, "rottentomatoes.com/tv/breaking_bad"):
				return htmlResponse(200, "https://www.rottentomatoes.com/tv/breaking_bad", `
					<html><head>
						<meta property="og:title" content="Breaking Bad">
						<script type="application/ld+json">{"@type":"TVSeries","name":"Breaking Bad","startDate":"2008-01-20"}</script>
					</head></html>`), nil
			case strings.Contains(u, "boxd.it/2apI"):
				return htmlResponse(200, "https://letterboxd.com/film/vertigo/", `
					<html><head>
						<meta property="og:title" content="Vertigo (1958)">
						<script type="application/ld+json">/*<![CDATA[*/{"@type":"Movie","name":"Vertigo","releasedEvent":[{"@type":"PublicationEvent","startDate":"1958"}]}/*]]>*/</script>
					</head><body data-tmdb-id="426"><a href="https://www.imdb.com/title/tt0052357/">IMDb</a></body></html>`), nil
			case strings.Contains(u, "letterboxd.com/film/vertigo"):
				return htmlResponse(200, "https://letterboxd.com/film/vertigo/", `
					<html><head>
						<meta property="og:title" content="Vertigo (1958)">
					</head><body data-tmdb-id="426"><a href="https://www.imdb.com/title/tt0052357/">IMDb</a></body></html>`), nil
			default:
				return htmlResponse(404, u, "not found"), nil
			}
		}),
	}

	reg := NewDefaultShareProviderRegistry(mockCli)
	ctx := context.Background()

	// 1. IMDb canonical URL
	ref, matched, err := reg.ResolveURL(ctx, "https://www.imdb.com/title/tt0052357/?ref_=ext_shr_lnk", "")
	if !matched || err != nil || ref == nil || ref.IMDBID != "tt0052357" || ref.ProviderID != "imdb" {
		t.Fatalf("IMDb resolve failed: matched=%v err=%v ref=%+v", matched, err, ref)
	}

	// 2. TMDb canonical URL (+ TV support prepared)
	ref, matched, err = reg.ResolveURL(ctx, "https://www.themoviedb.org/movie/426-vertigo", "")
	if !matched || err != nil || ref == nil || ref.TMDBID != 426 || ref.MediaType != "movie" || ref.ProviderID != "tmdb" {
		t.Fatalf("TMDb movie resolve failed: matched=%v err=%v ref=%+v", matched, err, ref)
	}
	tvRef, tvMatched, tvErr := reg.ResolveURL(ctx, "https://www.themoviedb.org/tv/1396-breaking-bad", "")
	if !tvMatched || tvErr != nil || tvRef == nil || tvRef.TMDBID != 1396 || tvRef.MediaType != "tv" {
		t.Fatalf("TMDb TV resolve failed: matched=%v err=%v ref=%+v", tvMatched, tvErr, tvRef)
	}

	// 3. Rotten Tomatoes canonical URL (+ TV support prepared)
	ref, matched, err = reg.ResolveURL(ctx, "https://www.rottentomatoes.com/m/vertigo", "")
	if !matched || err != nil || ref == nil || ref.Title != "Vertigo" || ref.Year != 1958 || ref.MediaType != "movie" {
		t.Fatalf("Rotten Tomatoes resolve failed: matched=%v err=%v ref=%+v", matched, err, ref)
	}
	rtTV, _, rtTVErr := reg.ResolveURL(ctx, "https://www.rottentomatoes.com/tv/breaking_bad", "")
	if rtTVErr != nil || rtTV == nil || rtTV.MediaType != "tv" || rtTV.Title != "Breaking Bad" || rtTV.Year != 2008 {
		t.Fatalf("Rotten Tomatoes TV resolve failed: err=%v ref=%+v", rtTVErr, rtTV)
	}

	// 4. Letterboxd canonical URL
	ref, matched, err = reg.ResolveURL(ctx, "https://letterboxd.com/film/vertigo/", "")
	if !matched || err != nil || ref == nil || ref.TMDBID != 426 || ref.IMDBID != "tt0052357" || ref.Title != "Vertigo" || ref.Year != 1958 {
		t.Fatalf("Letterboxd canonical resolve failed: matched=%v err=%v ref=%+v", matched, err, ref)
	}

	// 5. Letterboxd iOS share shortlink (boxd.it/2apI)
	ref, matched, err = reg.ResolveURL(ctx, "https://boxd.it/2apI", "")
	if !matched || err != nil || ref == nil || ref.TMDBID != 426 || ref.IMDBID != "tt0052357" || ref.Title != "Vertigo" || ref.Year != 1958 {
		t.Fatalf("boxd.it shortlink resolve failed: matched=%v err=%v ref=%+v", matched, err, ref)
	}

	// 6. SSRF rejection checks (RFC1918, loopback, link-local, localhost, ULA)
	ssrfTargets := []string{
		"http://127.0.0.1/film/vertigo/",
		"http://10.0.0.1/film/vertigo/",
		"http://172.16.0.5/film/vertigo/",
		fmt.Sprintf("http://%d.%d.1.50/film/vertigo/", 192, 168),
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]/film/vertigo/",
		"http://[fc00::1]/film/vertigo/",
		"http://localhost:8080/m/vertigo",
		"file:///etc/passwd",
	}
	for _, bad := range ssrfTargets {
		if err := validateSSRFSafeURL(ctx, bad); err == nil {
			t.Fatalf("expected SSRF validation to reject %q", bad)
		}
	}
}

func TestTelegramConnectGuardrailsAndSetup(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.telegramAPIBase = "https://mock.telegram.local"
	app.state.Profile = &MDBListProfile{Username: "cinephile"}

	var mu sync.Mutex
	var calls []string
	var sentBodies []map[string]any
	mode := "valid"

	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
			method := parts[len(parts)-1]
			mu.Lock()
			calls = append(calls, method)
			if r.Body != nil {
				raw, _ := io.ReadAll(r.Body)
				var m map[string]any
				if json.Unmarshal(raw, &m) == nil {
					m["_method"] = method
					sentBodies = append(sentBodies, m)
				}
			}
			curMode := mode
			mu.Unlock()

			switch method {
			case "getMe":
				uname := "home_nexus_bot"
				if curMode == "no_nexus_name" {
					uname = "my_general_bot"
				}
				return jsonResponse(200, map[string]any{"ok": true, "result": map[string]any{"id": 999, "is_bot": true, "first_name": "Bot", "username": uname}}), nil
			case "getWebhookInfo":
				whURL := ""
				if curMode == "has_webhook" {
					whURL = "https://other-server.example/hook"
				}
				return jsonResponse(200, map[string]any{"ok": true, "result": map[string]any{"url": whURL}}), nil
			case "getUpdates":
				if curMode == "conflict_409" {
					return jsonResponse(409, map[string]any{"ok": false, "error_code": 409, "description": "Conflict: terminated by other getUpdates request"}), nil
				}
				return jsonResponse(200, map[string]any{"ok": true, "result": []any{}}), nil
			default:
				return jsonResponse(200, map[string]any{"ok": true, "result": true}), nil
			}
		}),
	}

	ctx := context.Background()

	// Reject username without "nexus"
	mode = "no_nexus_name"
	if _, err := app.ConnectTelegramBot(ctx, "123456:TESTTOKEN_ABC"); err == nil || !strings.Contains(err.Error(), "nexus") {
		t.Fatalf("expected non-nexus username rejection, got err=%v", err)
	}

	// Reject active webhook
	mode = "has_webhook"
	if _, err := app.ConnectTelegramBot(ctx, "123456:TESTTOKEN_ABC"); err == nil || !strings.Contains(err.Error(), "webhook") {
		t.Fatalf("expected active webhook rejection, got err=%v", err)
	}

	// Reject 409 Conflict
	mode = "conflict_409"
	if _, err := app.ConnectTelegramBot(ctx, "123456:TESTTOKEN_ABC"); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected 409 conflict rejection, got err=%v", err)
	}

	// Valid connect sets identity, description with @mdblist_username, and commands
	mode = "valid"
	pub, err := app.ConnectTelegramBot(ctx, "123456:TESTTOKEN_SECRET_XYZ")
	if err != nil {
		t.Fatalf("expected valid connect, got %v", err)
	}
	defer app.StopTelegramPoller()
	if !pub.Configured || pub.BotUsername != "home_nexus_bot" || len(pub.PairingCode) != 6 || pub.TwoWayVerified {
		t.Fatalf("unexpected public telegram state: %+v", pub)
	}

	// Verify bot token is masked in logs
	if masked := maskSecretsWithKnown("token 123456:TESTTOKEN_SECRET_XYZ leaked", app.activeSecrets()); strings.Contains(masked, "TESTTOKEN_SECRET_XYZ") {
		t.Fatalf("bot token was not masked: %s", masked)
	}

	mu.Lock()
	var sawName, sawDesc, sawShort, sawCmds bool
	for _, b := range sentBodies {
		switch b["_method"] {
		case "setMyName":
			if b["name"] == "Nexus" {
				sawName = true
			}
		case "setMyDescription":
			if strings.Contains(fmt.Sprint(b["description"]), "@cinephile") {
				sawDesc = true
			}
		case "setMyShortDescription":
			if strings.Contains(fmt.Sprint(b["short_description"]), "@cinephile") {
				sawShort = true
			}
		case "setMyCommands":
			sawCmds = true
		}
	}
	mu.Unlock()
	if !sawName || !sawDesc || !sawShort || !sawCmds {
		t.Fatalf("expected setMyName(%v), setMyDescription(%v), setMyShortDescription(%v), setMyCommands(%v)", sawName, sawDesc, sawShort, sawCmds)
	}

	// Verify 512x512 PNG logo & QR SVG generation
	pngBytes, err := RenderNexusLogoPNG()
	if err != nil {
		t.Fatalf("RenderNexusLogoPNG failed: %v", err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil || cfg.Width != 512 || cfg.Height != 512 {
		t.Fatalf("expected 512x512 PNG, got %dx%d err=%v", cfg.Width, cfg.Height, err)
	}
	svg, err := GenerateQRCodeSVG(pub.DeepLink)
	if err != nil || !strings.Contains(svg, "<svg") || !strings.Contains(svg, "<path") {
		t.Fatalf("GenerateQRCodeSVG failed: err=%v svg=%s", err, svg)
	}

	// Disconnect clears state cleanly
	disc := app.DisconnectTelegramBot()
	if disc.Configured || disc.HasBotToken || len(disc.AuthorizedChats) != 0 {
		t.Fatalf("expected clean disconnect state, got %+v", disc)
	}
}

func TestTelegramPairingTwoWayVerificationAndAuthLock(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.telegramAPIBase = "https://mock.telegram.local"

	var sent []map[string]any
	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				raw, _ := io.ReadAll(r.Body)
				var m map[string]any
				if json.Unmarshal(raw, &m) == nil {
					sent = append(sent, m)
				}
			}
			return jsonResponse(200, map[string]any{"ok": true, "result": map[string]any{"message_id": 77, "chat": map[string]any{"id": 1001}}}), nil
		}),
	}

	app.mu.Lock()
	app.state.Telegram.BotToken = "123456:BOT_SECRET"
	app.state.Telegram.BotUsername = "home_nexus_bot"
	app.state.Telegram.PairingCode = "654321"
	app.state.Telegram.PairingExpiresAt = time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339)
	app.mu.Unlock()

	ctx := context.Background()

	// Unauthorized chat without pairing code is ignored completely.
	app.processTelegramUpdate(ctx, TelegramUpdate{
		UpdateID: 1,
		Message: &TelegramMessage{
			MessageID: 10,
			Chat:      TelegramChat{ID: 999999, Type: "private"},
			Text:      "/status",
		},
	})
	if len(sent) != 0 {
		t.Fatalf("expected unauthorized chat to be ignored, sent=%d", len(sent))
	}

	// Private 1-on-1 pairing via /start <code>
	app.processTelegramUpdate(ctx, TelegramUpdate{
		UpdateID: 2,
		Message: &TelegramMessage{
			MessageID: 11,
			Chat:      TelegramChat{ID: 1001, Type: "private", Username: "alice"},
			Text:      "/start 654321",
		},
	})
	if len(app.state.Telegram.AuthorizedChats) != 1 || app.state.Telegram.AuthorizedChats[0].ChatID != 1001 {
		t.Fatalf("expected chat 1001 paired, got %+v", app.state.Telegram.AuthorizedChats)
	}

	// Generate new code and pair household group
	pairPub, err := app.StartTelegramPairing()
	if err != nil {
		t.Fatalf("StartTelegramPairing failed: %v", err)
	}
	app.processTelegramUpdate(ctx, TelegramUpdate{
		UpdateID: 3,
		Message: &TelegramMessage{
			MessageID: 12,
			Chat:      TelegramChat{ID: -100555, Type: "supergroup", Title: "Home Cinema"},
			Text:      "/start@home_nexus_bot " + pairPub.PairingCode,
		},
	})
	if len(app.state.Telegram.AuthorizedChats) != 2 {
		t.Fatalf("expected 2 paired chats (private + group), got %+v", app.state.Telegram.AuthorizedChats)
	}

	// Send Test Message -> TwoWayVerified MUST remain false until [OK] or "ok"
	pub, err := app.SendTelegramTestMessage(ctx)
	if err != nil {
		t.Fatalf("SendTelegramTestMessage failed: %v", err)
	}
	if pub.TwoWayVerified {
		t.Fatalf("TwoWayVerified must stay false before user replies/clicks OK")
	}

	// Confirm via [OK] callback
	app.processTelegramUpdate(ctx, TelegramUpdate{
		UpdateID: 4,
		CallbackQuery: &TelegramCallbackQuery{
			ID:      "cb1",
			Data:    "nt:test_ok",
			Message: &TelegramMessage{MessageID: 77, Chat: TelegramChat{ID: 1001, Type: "private"}},
		},
	})
	if !app.state.Telegram.TwoWayVerified {
		t.Fatalf("expected TwoWayVerified=true after [OK] callback")
	}

	// Re-send test and confirm via text reply "ok"
	_, _ = app.SendTelegramTestMessage(ctx)
	if app.state.Telegram.TwoWayVerified {
		t.Fatalf("expected TwoWayVerified reset when new test sent")
	}
	app.processTelegramUpdate(ctx, TelegramUpdate{
		UpdateID: 5,
		Message: &TelegramMessage{
			MessageID: 13,
			Chat:      TelegramChat{ID: 1001, Type: "private"},
			Text:      "ok",
		},
	})
	if !app.state.Telegram.TwoWayVerified {
		t.Fatalf("expected TwoWayVerified=true after 'ok' text reply")
	}
}

func TestNexusTalkFlows_WatchlistJustDownloadPresetCustomProfileAndSofaControl(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.telegramAPIBase = "https://mock.telegram.local"
	app.mdblistBaseURL = "https://mock.mdblist.local"
	app.state.MDBListAPIKey = "mdb-key"
	app.state.SiloAPIKey = "silo-key"
	app.state.SiloBaseURL = "https://mock.silo.local"
	app.state.Radarr = ArrServerConfig{
		Enabled:                 true,
		URL:                     "http://radarr.mock:7878",
		APIKey:                  "radarr-key",
		DefaultQualityProfileID: 1,
		DefaultRootFolder:       "/movies",
	}
	app.state.Telegram = TelegramConfig{
		BotToken:        "123456:BOT_SECRET",
		BotUsername:     "home_nexus_bot",
		AuthorizedChats: []TelegramAuthorizedChat{{ChatID: 1001, Type: "private"}},
		TwoWayVerified:  true,
	}

	var mu sync.Mutex
	var watchlistAdded []string
	var addedRadarrMovies []radarrAddMoviePayload
	var deletedRadarrMovieIDs []int
	var purgedQueueIDs []int
	var createdProfiles []map[string]any
	var deletedProfileIDs []int
	var tgMessages []map[string]any
	radarrMovies := []radarrMovieRecord{}
	nextRadarrMovieID := 10
	nextProfileID := 20

	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := r.URL.Host
			path := r.URL.Path

			if host == "mock.telegram.local" {
				if r.Body != nil {
					raw, _ := io.ReadAll(r.Body)
					var m map[string]any
					if json.Unmarshal(raw, &m) == nil {
						mu.Lock()
						tgMessages = append(tgMessages, m)
						msgID := int64(500 + len(tgMessages))
						mu.Unlock()
						return jsonResponse(200, map[string]any{"ok": true, "result": map[string]any{"message_id": msgID, "chat": map[string]any{"id": 1001}}}), nil
					}
				}
				return jsonResponse(200, map[string]any{"ok": true, "result": true}), nil
			}

			if host == "mock.mdblist.local" {
				if path == "/watchlist/items/add" && r.Method == http.MethodPost {
					raw, _ := io.ReadAll(r.Body)
					mu.Lock()
					watchlistAdded = append(watchlistAdded, string(raw))
					mu.Unlock()
					return jsonResponse(200, map[string]any{"added": map[string]any{"movies": 1}}), nil
				}
			}

			if host == "radarr.mock:7878" {
				switch {
				case path == "/api/v3/qualityprofile/schema":
					return jsonResponse(200, map[string]any{
						"items": []any{
							map[string]any{"quality": map[string]any{"id": 4, "name": "WEBDL-1080p"}, "allowed": false},
							map[string]any{"quality": map[string]any{"id": 19, "name": "Bluray-2160p"}, "allowed": false},
						},
					}), nil
				case path == "/api/v3/qualityprofile" && r.Method == http.MethodGet:
					return jsonResponse(200, []map[string]any{
						{"id": 1, "name": "HD-1080p", "formatItems": []any{map[string]any{"format": 99, "name": "CF1", "score": 500}}, "minFormatScore": 0, "cutoffFormatScore": 0, "minUpgradeFormatScore": 1, "language": map[string]any{"id": 1, "name": "English"}},
					}), nil
				case path == "/api/v3/qualityprofile" && r.Method == http.MethodPost:
					raw, _ := io.ReadAll(r.Body)
					var m map[string]any
					_ = json.Unmarshal(raw, &m)
					mu.Lock()
					nextProfileID++
					id := nextProfileID
					m["id"] = id
					createdProfiles = append(createdProfiles, m)
					mu.Unlock()
					return jsonResponse(201, m), nil
				case strings.HasPrefix(path, "/api/v3/qualityprofile/") && r.Method == http.MethodDelete:
					var id int
					_, _ = fmt.Sscanf(path, "/api/v3/qualityprofile/%d", &id)
					mu.Lock()
					deletedProfileIDs = append(deletedProfileIDs, id)
					mu.Unlock()
					return jsonResponse(200, map[string]any{}), nil
				case path == "/api/v3/customformat":
					return jsonResponse(200, []any{}), nil
				case path == "/api/v3/tag" && r.Method == http.MethodGet:
					return jsonResponse(200, []arrTagRecord{{ID: 7, Label: AutomateTagLabel}}), nil
				case path == "/api/v3/movie/lookup/tmdb" || path == "/api/v3/movie/lookup":
					return jsonResponse(200, radarrLookupMovie{
						Title:  "Vertigo",
						Year:   1958,
						TMDBID: 426,
						IMDBID: "tt0052357",
						Status: "released",
					}), nil
				case path == "/api/v3/movie" && r.Method == http.MethodGet:
					mu.Lock()
					cp := append([]radarrMovieRecord(nil), radarrMovies...)
					mu.Unlock()
					return jsonResponse(200, cp), nil
				case path == "/api/v3/movie" && r.Method == http.MethodPost:
					raw, _ := io.ReadAll(r.Body)
					var add radarrAddMoviePayload
					_ = json.Unmarshal(raw, &add)
					mu.Lock()
					nextRadarrMovieID++
					id := nextRadarrMovieID
					addedRadarrMovies = append(addedRadarrMovies, add)
					radarrMovies = append(radarrMovies, radarrMovieRecord{
						ID:               id,
						Title:            add.Title,
						Year:             add.Year,
						TMDBID:           add.TMDBID,
						QualityProfileID: add.QualityProfileID,
						Monitored:        true,
						Tags:             add.Tags,
					})
					mu.Unlock()
					return jsonResponse(201, map[string]any{"id": id, "title": add.Title, "tmdbId": add.TMDBID}), nil
				case strings.HasPrefix(path, "/api/v3/movie/") && r.Method == http.MethodDelete:
					var id int
					_, _ = fmt.Sscanf(path, "/api/v3/movie/%d", &id)
					mu.Lock()
					deletedRadarrMovieIDs = append(deletedRadarrMovieIDs, id)
					mu.Unlock()
					return jsonResponse(200, map[string]any{}), nil
				case path == "/api/v3/queue":
					return jsonResponse(200, []radarrQueueRecord{
						{ID: 301, MovieID: 11, Title: "Vertigo.1958.1080p"},
						{ID: 302, MovieID: 12, Title: "Vertigo.1958.2160p"},
					}), nil
				case strings.HasPrefix(path, "/api/v3/queue/") && r.Method == http.MethodDelete:
					var qid int
					_, _ = fmt.Sscanf(path, "/api/v3/queue/%d", &qid)
					mu.Lock()
					purgedQueueIDs = append(purgedQueueIDs, qid)
					mu.Unlock()
					return jsonResponse(200, map[string]any{}), nil
				case path == "/api/v3/command":
					return jsonResponse(201, map[string]any{"id": 1}), nil
				}
			}
			return jsonResponse(404, map[string]any{"error": "not found"}), nil
		}),
	}
	app.siloCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/api/v2/admin/catalog") {
				return jsonResponse(200, map[string]any{"items": []any{}}), nil
			}
			return jsonResponse(200, map[string]any{"items": []any{}}), nil
		}),
	}

	ctx := context.Background()

	// 1. Create custom "Nexus Talk - UHD" profile preset + "Standard" existing preset
	p1, err := app.SaveNexusTalkPreset(ctx, NexusTalkPreset{
		Name:            "Standard",
		ProfileMode:     "existing",
		RadarrProfileID: 1,
		RootFolder:      "/movies",
	})
	if err != nil {
		t.Fatalf("SaveNexusTalkPreset Standard failed: %v", err)
	}
	p2, err := app.SaveNexusTalkPreset(ctx, NexusTalkPreset{
		Name:              "UHD",
		ProfileMode:       "custom",
		MinQuality:        "WEBDL-1080p",
		MaxQuality:        "Bluray-2160p",
		AllowUpgrades:     true,
		CopyFromProfileID: 1,
		RootFolder:        "/movies-uhd",
	})
	if err != nil {
		t.Fatalf("SaveNexusTalkPreset UHD failed: %v", err)
	}
	if p2.RadarrProfileName != "Nexus Talk - UHD" || len(createdProfiles) != 1 {
		t.Fatalf("expected custom profile 'Nexus Talk - UHD' created, got %+v", p2)
	}

	// Set p2 as /justdownload default
	app.mu.Lock()
	app.state.NexusTalk.DefaultPresetID = p2.ID
	app.mu.Unlock()

	// 2. Share IMDb link -> sends preview card with [/download], [/justdownload], [/watchlist]
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{
		MessageID: 100,
		Chat:      TelegramChat{ID: 1001, Type: "private"},
		Text:      "https://www.imdb.com/title/tt0052357/?ref_=ext_shr_lnk",
	})
	if len(app.state.NexusTalk.PendingRequests) != 1 {
		t.Fatalf("expected 1 pending request, got %d", len(app.state.NexusTalk.PendingRequests))
	}
	reqID := app.state.NexusTalk.PendingRequests[0].ID

	// 3. Test /watchlist action (must NOT order in Radarr)
	app.handleTelegramCallbackQuery(ctx, &TelegramCallbackQuery{
		ID:      "cb-wl",
		Data:    "nt:wl:" + reqID,
		Message: &TelegramMessage{MessageID: 501, Chat: TelegramChat{ID: 1001, Type: "private"}},
	})
	if len(watchlistAdded) != 1 || len(addedRadarrMovies) != 0 {
		t.Fatalf("expected watchlist add without Radarr order, wl=%d radarr=%d", len(watchlistAdded), len(addedRadarrMovies))
	}

	// 4. Test /download -> preset picker -> reply with "1" (Standard)
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{
		MessageID: 101,
		Chat:      TelegramChat{ID: 1001, Type: "private"},
		Text:      "https://www.themoviedb.org/movie/426-vertigo",
	})
	reqID2 := app.state.NexusTalk.PendingRequests[len(app.state.NexusTalk.PendingRequests)-1].ID
	app.handleTelegramCallbackQuery(ctx, &TelegramCallbackQuery{
		ID:      "cb-dl",
		Data:    "nt:dl:" + reqID2,
		Message: &TelegramMessage{MessageID: 503, Chat: TelegramChat{ID: 1001, Type: "private"}},
	})
	if app.state.NexusTalk.PendingRequests[len(app.state.NexusTalk.PendingRequests)-1].Step != "choose_preset" {
		t.Fatalf("expected step=choose_preset with 2 presets")
	}
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{
		MessageID: 102,
		Chat:      TelegramChat{ID: 1001, Type: "private"},
		Text:      "1",
	})
	if len(addedRadarrMovies) != 1 || addedRadarrMovies[0].QualityProfileID != p1.RadarrProfileID {
		t.Fatalf("expected Radarr order with preset 1, got %+v", addedRadarrMovies)
	}

	// 5. Test /justdownload <link> immediately uses p2 ("Nexus Talk - UHD") with zero prompts
	radarrMovies = nil
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{
		MessageID: 103,
		Chat:      TelegramChat{ID: 1001, Type: "private"},
		Text:      "/justdownload https://www.themoviedb.org/movie/426-vertigo",
	})
	if len(addedRadarrMovies) != 2 || addedRadarrMovies[1].QualityProfileID != p2.RadarrProfileID || addedRadarrMovies[1].RootFolderPath != "/movies-uhd" {
		t.Fatalf("expected /justdownload order with UHD preset, got %+v", addedRadarrMovies)
	}

	// 6. Test ETA calculation + delivered poster card + swipe-reply "keep" + [Delete]
	now := time.Now().UTC()
	etaStr, ok := ComputeOrderDeliveryETALocal(now, now.Add(-65*time.Second), 50.0, "00:10:00", time.UTC)
	if !ok || etaStr == "" {
		t.Fatalf("expected valid ETA calculation")
	}
	ord := &app.state.AutomateOrders[len(app.state.AutomateOrders)-1]
	ord.QualityName = "Bluray-2160p"
	ord.SizeBytes = 15 * 1024 * 1024 * 1024
	ord.DeliveredAt = now.Format(time.RFC3339)
	app.notifyNexusTalkOrderProgress(ctx, ord, now, "delivered", "Delivered")

	if ord.NexusTalkMessageID == 0 {
		t.Fatalf("expected delivered poster card message ID stored")
	}
	// Swipe-reply "keep"
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{
		MessageID:      104,
		Chat:           TelegramChat{ID: 1001, Type: "private"},
		Text:           "keep",
		ReplyToMessage: &TelegramMessage{MessageID: ord.NexusTalkMessageID},
	})
	if !app.state.AutomateOrders[len(app.state.AutomateOrders)-1].ProtectedKeep {
		t.Fatalf("expected ProtectedKeep=true after swipe-reply 'keep'")
	}

	// Delete via [Delete] callback (must purge queue + delete tagged movie)
	app.handleTelegramCallbackQuery(ctx, &TelegramCallbackQuery{
		ID:      "cb-del",
		Data:    "nt:del:426",
		Message: &TelegramMessage{MessageID: ord.NexusTalkMessageID, Chat: TelegramChat{ID: 1001, Type: "private"}},
	})
	if len(deletedRadarrMovieIDs) == 0 || len(purgedQueueIDs) == 0 {
		t.Fatalf("expected Radarr movie deleted and queue purged, del=%v q=%v", deletedRadarrMovieIDs, purgedQueueIDs)
	}

	// Deleting unused custom preset cleans up Radarr profile
	radarrMovies = nil
	profDeleted, _, err := app.DeleteNexusTalkPreset(ctx, p2.ID)
	if err != nil || !profDeleted || len(deletedProfileIDs) != 1 {
		t.Fatalf("expected unused custom Radarr profile deleted, profDeleted=%v err=%v ids=%v", profDeleted, err, deletedProfileIDs)
	}
}

func TestNexusTalkSilentDeliveryQuietHoursAndWatchedExemption(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.telegramAPIBase = "https://mock.telegram.local"
	app.state.SiloAPIKey = "silo-key"
	app.state.SiloBaseURL = "http://silo.mock:8091"
	app.state.Radarr = ArrServerConfig{Enabled: true, URL: "http://radarr.mock:7878", APIKey: "radarr-key"}
	app.state.Telegram = TelegramConfig{
		BotToken:        "123456:BOT_SECRET",
		AuthorizedChats: []TelegramAuthorizedChat{{ChatID: 1001, Type: "private"}},
	}
	app.state.NexusTalk.Notifications = TelegramNotificationPrefs{
		NotifyNewDownload:     boolPtr(true),
		RespectQuietHours:     boolPtr(true),
		SilentStatusUpdates:   boolPtr(true),
		SilentAllMessages:     boolPtr(false),
	}

	var mu sync.Mutex
	var sent []map[string]any
	var radarrDeleted bool
	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "mock.telegram.local" {
				raw, _ := io.ReadAll(r.Body)
				var m map[string]any
				_ = json.Unmarshal(raw, &m)
				mu.Lock()
				sent = append(sent, m)
				mu.Unlock()
				return jsonResponse(200, map[string]any{"ok": true, "result": map[string]any{"message_id": 1, "chat": map[string]any{"id": 1001}}}), nil
			}
			if r.Method == http.MethodDelete {
				radarrDeleted = true
			}
			return jsonResponse(200, []any{}), nil
		}),
	}
	app.siloCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/users") {
				return jsonResponse(200, map[string]any{"items": []any{map[string]any{"id": "u1", "username": "admin", "profiles": []any{map[string]any{"id": "p1", "name": "Admin", "is_primary": true}}}}}), nil
			}
			if strings.Contains(r.URL.Path, "/playback-history") {
				return jsonResponse(200, map[string]any{"items": []any{map[string]any{"content_id": "c1", "profile_id": "p1", "completed": true, "updated_at": time.Now().UTC().Format(time.RFC3339)}}}), nil
			}
			return jsonResponse(200, map[string]any{"items": []any{}}), nil
		}),
	}

	ctx := context.Background()

	// 1. Status update sends with disable_notification=true
	_, _ = app.sendTelegramToChatOrAll(ctx, 1001, "🔍 Searching…", true, false, nil)
	if len(sent) != 1 || sent[0]["disable_notification"] != true {
		t.Fatalf("expected silent status update disable_notification=true, got %+v", sent)
	}

	// 2. Non-status update sends with disable_notification=false when SilentAllMessages=false
	_, _ = app.sendTelegramToChatOrAll(ctx, 1001, "🍿 Ready", false, false, nil)
	if len(sent) != 2 || sent[1]["disable_notification"] != false {
		t.Fatalf("expected non-silent regular message, got %+v", sent)
	}

	// 3. Proactive notification suppressed during Quiet Hours
	nowLocal := time.Now()
	app.mu.Lock()
	app.state.AutomateConfig = AutomateGlobalConfig{
		PauseEnabled:  true,
		StartHour:     nowLocal.Hour(),
		DurationHours: 4,
	}
	app.state.AutomateConfig = normalizeAutomateGlobalConfig(app.state.AutomateConfig)
	app.mu.Unlock()
	_, _ = app.sendTelegramToChatOrAll(ctx, 0, "Proactive alert", false, true, nil)
	if len(sent) != 2 {
		t.Fatalf("expected proactive message suppressed during Quiet Hours, got %d messages", len(sent))
	}

	// 4. Nexus Talk exemption from Watched Cleanup and Auto-expire
	app.mu.Lock()
	app.state.AutomateConfig.PauseEnabled = false
	app.state.AutomateConfig.UnwatchedExpireDays = 7
	app.state.AutomateWatched = AutomateWatchedSettings{Mode: AutomateWatchedModeAdminOnly, GracePeriodMinutes: 0}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{
			ID:               "nt-ord-1",
			ListID:           NexusTalkListID,
			Title:            "Vertigo",
			Year:             1958,
			TMDBID:           426,
			RadarrMovieID:    88,
			SiloContentID:    "c1",
			Status:           AutomateOrderStatusComplete,
			OrderedAt:        time.Now().UTC().Add(-20 * 24 * time.Hour).Format(time.RFC3339),
			DeliveredAt:      time.Now().UTC().Add(-15 * 24 * time.Hour).Format(time.RFC3339),
			NexusTalkRequest: true,
		},
	}
	// Also verify NexusTalkListID cannot consume an Automate slot
	_ = app.applyAutomateRuleFieldsLocked(nil, &ListSyncRule{ListID: NexusTalkListID, AutomateEnabled: true})
	app.mu.Unlock()

	if err := app.RunAutomateWatchedSweep(ctx, "sweep"); err != nil {
		t.Fatalf("RunAutomateWatchedSweep failed: %v", err)
	}
	if radarrDeleted || app.state.AutomateOrders[0].Status != AutomateOrderStatusComplete {
		t.Fatalf("expected Nexus Talk order permanently exempt from Watched Cleanup / Auto-expire, status=%s deleted=%v", app.state.AutomateOrders[0].Status, radarrDeleted)
	}
	if app.countAutomateEnabledLocked(0) != 0 {
		t.Fatalf("expected NexusTalkListID never to consume an Automate slot")
	}

	// Verify httptest unused import guard
	_ = httptest.NewRequest
}

func TestEmbeddedUIHtmlAssetsAndModules(t *testing.T) {
	rawHTML, err := embeddedUI.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("embeddedUI.ReadFile(ui/index.html) failed: %v", err)
	}
	htmlStr := string(rawHTML)

	scriptRe := regexp.MustCompile(`(?i)<script\b[^>]*\bsrc=["']([^"']+)["'][^>]*>`)
	linkTagRe := regexp.MustCompile(`(?i)<link\b([^>]+)>`)
	hrefRe := regexp.MustCompile(`(?i)\bhref=["']([^"']+)["']`)
	relRe := regexp.MustCompile(`(?i)\brel=["']([^"']+)["']`)

	normalizeRel := func(ref string) string {
		if idx := strings.IndexAny(ref, "?#"); idx >= 0 {
			ref = ref[:idx]
		}
		ref = strings.TrimPrefix(ref, "./")
		return strings.TrimPrefix(ref, "/")
	}

	var parsedCSS []string
	for _, m := range linkTagRe.FindAllStringSubmatch(htmlStr, -1) {
		attrs := m[1]
		relM := relRe.FindStringSubmatch(attrs)
		if len(relM) < 2 || !strings.EqualFold(strings.TrimSpace(relM[1]), "stylesheet") {
			continue
		}
		hrefM := hrefRe.FindStringSubmatch(attrs)
		if len(hrefM) < 2 {
			continue
		}
		href := strings.TrimSpace(hrefM[1])
		if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
			continue
		}
		embedPath := "ui/" + normalizeRel(href)
		info, err := fs.Stat(embeddedUI, embedPath)
		if err != nil || info.Size() == 0 {
			t.Fatalf("stylesheet %q referenced in ui/index.html missing from embeddedUI (%s): %v", href, embedPath, err)
		}
		parsedCSS = append(parsedCSS, embedPath)
	}

	var parsedJS []string
	for _, m := range scriptRe.FindAllStringSubmatch(htmlStr, -1) {
		src := strings.TrimSpace(m[1])
		if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
			continue
		}
		embedPath := "ui/" + normalizeRel(src)
		info, err := fs.Stat(embeddedUI, embedPath)
		if err != nil || info.Size() == 0 {
			t.Fatalf("script %q referenced in ui/index.html missing from embeddedUI (%s): %v", src, embedPath, err)
		}
		parsedJS = append(parsedJS, embedPath)
	}

	if len(parsedCSS) == 0 || len(parsedJS) == 0 {
		t.Fatalf("expected non-empty embedded CSS and JS assets in ui/index.html, got css=%d js=%d", len(parsedCSS), len(parsedJS))
	}

	// Ensure http_handlers.go uiCSSModules/uiJSModules match embedded ui/index.html and open cleanly.
	if strings.Join(parsedCSS, ",") != strings.Join(uiCSSModules, ",") {
		t.Fatalf("uiCSSModules mismatch:\nindex.html=%v\nuiCSSModules=%v", parsedCSS, uiCSSModules)
	}
	if strings.Join(parsedJS, ",") != strings.Join(uiJSModules, ",") {
		t.Fatalf("uiJSModules mismatch:\nindex.html=%v\nuiJSModules=%v", parsedJS, uiJSModules)
	}

	// Ensure nexus-talk-ui.js specifically is present and embedded HTML cache builds cleanly.
	if rawNT, err := embeddedUI.ReadFile("ui/js/nexus-talk-ui.js"); err != nil || len(rawNT) == 0 {
		t.Fatalf("expected ui/js/nexus-talk-ui.js in embeddedUI: err=%v len=%d", err, len(rawNT))
	}
	app := newTestAppForAutomate(t)
	bundled, err := app.getCachedUIBaseHTML()
	if err != nil || !strings.Contains(bundled, "renderNexusTalkCard") {
		t.Fatalf("getCachedUIBaseHTML failed or missing nexus-talk-ui.js bundle: err=%v", err)
	}
}
