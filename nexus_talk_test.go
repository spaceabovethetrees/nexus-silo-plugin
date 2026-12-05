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

	// Verify 512x512 PNG logo (non-uniform pixel variance: #1c1d21 bg + white emblem), QR SVG & local QR PNG generation
	pngBytes, err := RenderNexusLogoPNG()
	if err != nil {
		t.Fatalf("RenderNexusLogoPNG failed: %v", err)
	}
	logoImg, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("png.Decode(RenderNexusLogoPNG) failed: %v", err)
	}
	lb := logoImg.Bounds()
	if lb.Dx() != 512 || lb.Dy() != 512 {
		t.Fatalf("expected 512x512 PNG, got %dx%d", lb.Dx(), lb.Dy())
	}
	darkBgPixels, brightWhitePixels := 0, 0
	for y := lb.Min.Y; y < lb.Max.Y; y++ {
		for x := lb.Min.X; x < lb.Max.X; x++ {
			r16, g16, b16, _ := logoImg.At(x, y).RGBA()
			r8, g8, b8 := uint8(r16>>8), uint8(g16>>8), uint8(b16>>8)
			if r8 == 0x1c && g8 == 0x1d && b8 == 0x21 {
				darkBgPixels++
			} else if r8 >= 230 && g8 >= 230 && b8 >= 230 {
				brightWhitePixels++
			}
		}
	}
	if darkBgPixels < 150000 || brightWhitePixels < 4000 {
		t.Fatalf("expected non-blank logo with #1c1d21 background and white emblem pixels, got bg=%d white=%d", darkBgPixels, brightWhitePixels)
	}

	svg, err := GenerateQRCodeSVG(pub.DeepLink)
	if err != nil || !strings.Contains(svg, "<svg") || !strings.Contains(svg, "<path") {
		t.Fatalf("GenerateQRCodeSVG failed: err=%v svg=%s", err, svg)
	}
	qrPNG, err := GenerateQRCodePNG(pub.DeepLink)
	if err != nil {
		t.Fatalf("GenerateQRCodePNG failed: %v", err)
	}
	qrImg, err := png.Decode(bytes.NewReader(qrPNG))
	if err != nil || qrImg.Bounds().Dx() < 150 || qrImg.Bounds().Dx() != qrImg.Bounds().Dy() {
		t.Fatalf("expected square local QR PNG, got bounds=%v err=%v", qrImg, err)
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
					return jsonResponse(200, []arrTagRecord{
						{ID: 7, Label: AutomateTagLabel},
						{ID: 8, Label: NexusTalkTagLabel},
					}), nil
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

	// Set p2 as /express default
	app.mu.Lock()
	app.state.NexusTalk.DefaultPresetID = p2.ID
	app.mu.Unlock()
	enableTestMockSABAndSonarr(app)

	// 2. Share IMDb link -> sends preview card with [/download], [/express], [/watchlist]
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{
		MessageID: 100,
		Chat:      TelegramChat{ID: 1001, Type: "private"},
		Text:      "https://www.imdb.com/title/tt0052357/?ref_=ext_shr_lnk",
	})
	if len(app.state.NexusTalk.PendingRequests) != 1 {
		t.Fatalf("expected 1 pending request, got %d", len(app.state.NexusTalk.PendingRequests))
	}
	reqID := app.state.NexusTalk.PendingRequests[0].ID
	if !strings.Contains(nexusTalkText("en", "btn_express"), "/express") {
		t.Fatalf("expected btn_express to render /express")
	}
	if !strings.Contains(nexusTalkText("en", "help_text"), "/express") || strings.Contains(nexusTalkText("en", "help_text"), "/justdownload") {
		t.Fatalf("expected help_text to advertise /express rather than /justdownload")
	}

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

	// 5. Test /express <link> immediately uses p2 ("Nexus Talk - UHD") with zero prompts (and silent /justdownload alias compatibility)
	radarrMovies = nil
	app.mu.Lock()
	app.state.AutomateOrders = nil
	app.mu.Unlock()
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{
		MessageID: 103,
		Chat:      TelegramChat{ID: 1001, Type: "private"},
		Text:      "/express https://www.themoviedb.org/movie/426-vertigo",
	})
	if len(addedRadarrMovies) != 2 || addedRadarrMovies[1].QualityProfileID != p2.RadarrProfileID || addedRadarrMovies[1].RootFolderPath != "/movies-uhd" {
		t.Fatalf("expected /express order with UHD preset, got %+v", addedRadarrMovies)
	}
	// Legacy /justdownload command alias still resolves cleanly
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{
		MessageID: 1103,
		Chat:      TelegramChat{ID: 1001, Type: "private"},
		Text:      "/justdownload",
	})
	app.mu.RLock()
	promptModeAlias := app.state.NexusTalk.ChatPromptModes["1001"]
	app.mu.RUnlock()
	if promptModeAlias != "express" {
		t.Fatalf("expected bare /justdownload alias to activate express prompt mode, got %q", promptModeAlias)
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

	// Ensure dynamic extractUIAssetsFromHTML matches parsed CSS/JS in ui/index.html.
	extCSS, extJS := extractUIAssetsFromHTML(htmlStr)
	if strings.Join(parsedCSS, ",") != strings.Join(extCSS, ",") {
		t.Fatalf("extractUIAssetsFromHTML CSS mismatch:\nindex.html=%v\nextracted=%v", parsedCSS, extCSS)
	}
	if strings.Join(parsedJS, ",") != strings.Join(extJS, ",") {
		t.Fatalf("extractUIAssetsFromHTML JS mismatch:\nindex.html=%v\nextracted=%v", parsedJS, extJS)
	}

	// Ensure nexus-talk-ui.js specifically is present and embedded HTML cache builds cleanly with __NEXUS_EN_BASE.
	if rawNT, err := embeddedUI.ReadFile("ui/js/nexus-talk-ui.js"); err != nil || len(rawNT) == 0 {
		t.Fatalf("expected ui/js/nexus-talk-ui.js in embeddedUI: err=%v len=%d", err, len(rawNT))
	}
	app := newTestAppForAutomate(t)
	bundled, err := app.getCachedUIBaseHTML()
	if err != nil || !strings.Contains(bundled, "renderNexusTalkCard") {
		t.Fatalf("getCachedUIBaseHTML failed or missing nexus-talk-ui.js bundle: err=%v", err)
	}
	enRe := regexp.MustCompile(`window\.__NEXUS_EN_BASE\s*=\s*(\{.*?\});\s*</script>`)
	enM := enRe.FindStringSubmatch(bundled)
	if len(enM) < 2 {
		t.Fatalf("expected window.__NEXUS_EN_BASE JSON injected into bundled index.html")
	}
	var enParsed map[string]string
	if err := json.Unmarshal([]byte(enM[1]), &enParsed); err != nil {
		t.Fatalf("expected valid JSON in window.__NEXUS_EN_BASE: %v", err)
	}
	if enParsed["settingsBtn"] == "" || enParsed["notFetched"] == "" || enParsed["masterSettingsTitle"] == "" {
		t.Fatalf("expected critical fallback keys in window.__NEXUS_EN_BASE, got %v", len(enParsed))
	}
	if strings.Contains(bundled, "./styles.css") || strings.Contains(bundled, "./app.js") {
		t.Fatalf("unexpected legacy styles.css/app.js reference in bundled HTML")
	}
}

func TestNexusTalkPolishesPollTimeoutInteractiveCommandsAndSiloSync(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.telegramAPIBase = "https://mock.telegram.local"
	app.mu.Lock()
	app.state.SiloAPIKey = "silo-ok"
	app.state.MDBListAPIKey = "mdb-ok"
	app.state.Telegram.BotToken = "777888999:TEST_TOKEN_SECRET_XYZ_1234567890"
	app.state.Telegram.BotUsername = "home_nexus_bot"
	app.state.Telegram.AuthorizedChats = []TelegramAuthorizedChat{{ChatID: 2002, Type: "private", Title: "LivingRoom"}}
	nowLocal := time.Now()
	app.state.AutomateConfig = normalizeAutomateGlobalConfig(AutomateGlobalConfig{
		PauseEnabled:  true,
		StartHour:     nowLocal.Hour(),
		DurationHours: 4,
	})
	app.state.Rules[501] = &ListSyncRule{
		ListID:          501,
		Enabled:         true,
		CustomTitle:     "Tim Burton Movies",
		AutomateEnabled: true,
		AutomateID:      2,
	}
	app.state.AutomateOrders = []AutomateOrderRecord{
		{
			ID:               "ord-q-1",
			ListID:           NexusTalkListID,
			Title:            "Vertigo",
			Year:             1958,
			TMDBID:           426,
			IMDBID:           "tt0052357",
			RadarrMovieID:    99,
			QualityName:      "Bluray-2160p",
			Status:           AutomateOrderStatusDownloading,
			ProgressPct:      45,
			NexusTalkRequest: true,
			NexusTalkChatID:  2002,
			OrderedAt:        time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339),
		},
	}
	app.state.NexusTalk.Items = []NexusTalkItem{
		{
			TMDBID:      426,
			IMDBID:      "tt0052357",
			Title:       "Vertigo",
			Year:        1958,
			RequestedAt: time.Now().UTC().Format(time.RFC3339),
			Status:      AutomateOrderStatusDownloading,
		},
	}
	app.state.Radarr = ArrServerConfig{
		Enabled: true,
		URL:     "https://mock.radarr.local",
		APIKey:  "radarr-ok",
	}
	// Seed stale false "silo invalid" status from a hypothetical startup hiccup
	app.credCheckedAt = time.Now().UTC().Format(time.RFC3339)
	app.credStatuses = []CredentialStatus{
		{ID: "mdblist", Name: "MDBList API Key", Tier: CredentialTierRequired, Configured: true, Valid: true, Status: CredentialStatusValid},
		{ID: "silo", Name: "Silo Server API Key", Tier: CredentialTierRequired, Configured: true, Valid: false, Status: CredentialStatusInvalid, ErrorDetail: "HTTP 503"},
	}
	app.mu.Unlock()

	var mu sync.Mutex
	var sentMsgs []map[string]any
	var markupEdits []map[string]any
	var siloCollectionItems []string
	var pollErrMode string

	app.httpCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "mock.telegram.local" {
				parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
				method := parts[len(parts)-1]
				switch method {
				case "getUpdates":
					if pollErrMode == "timeout" {
						return nil, context.DeadlineExceeded
					}
					if pollErrMode == "headers_timeout" {
						return nil, fmt.Errorf("Get %q: net/http: timeout awaiting response headers", r.URL.String())
					}
					if pollErrMode == "409" {
						return jsonResponse(409, map[string]any{"ok": false, "error_code": 409, "description": "Conflict"}), nil
					}
					return jsonResponse(200, map[string]any{"ok": true, "result": []any{}}), nil
				case "sendMessage", "sendPhoto":
					raw, _ := io.ReadAll(r.Body)
					var p map[string]any
					_ = json.Unmarshal(raw, &p)
					p["_method"] = method
					mu.Lock()
					sentMsgs = append(sentMsgs, p)
					msgID := 800 + len(sentMsgs)
					mu.Unlock()
					return jsonResponse(200, map[string]any{"ok": true, "result": map[string]any{"message_id": msgID}}), nil
				case "editMessageReplyMarkup":
					raw, _ := io.ReadAll(r.Body)
					var p map[string]any
					_ = json.Unmarshal(raw, &p)
					mu.Lock()
					markupEdits = append(markupEdits, p)
					mu.Unlock()
					return jsonResponse(200, map[string]any{"ok": true, "result": true}), nil
				case "answerCallbackQuery":
					return jsonResponse(200, map[string]any{"ok": true, "result": true}), nil
				}
			}
			if r.URL.Host == "mock.radarr.local" {
				switch r.URL.Path {
				case "/api/v3/queue":
					var qw radarrQualityWrapper
					qw.Quality.Name = "Bluray-2160p"
					return jsonResponse(200, []radarrQueueRecord{{
						ID:       701,
						MovieID:  99,
						Title:    "Vertigo.1958.2160p.UHD.BluRay.REMUX-RAWRELEASE",
						Size:     1000,
						SizeLeft: 400,
						TimeLeft: "00:05:00",
						Quality:  &qw,
					}}), nil
				case "/api/v3/movie":
					return jsonResponse(200, []radarrMovieRecord{}), nil
				case "/api/v3/movie/lookup":
					return jsonResponse(200, []radarrLookupMovie{{
						Title:  "Psycho",
						Year:   1960,
						TMDBID: 539,
						IMDBID: "tt0054215",
						Status: "released",
					}}), nil
				}
			}
			return jsonResponse(404, map[string]any{"error": "not found"}), nil
		}),
	}
	app.siloCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/api/v2/admin/collections" && r.Method == http.MethodGet:
				return jsonResponse(200, map[string]any{"items": []any{}}), nil
			case r.URL.Path == "/api/v2/admin/collections" && r.Method == http.MethodPost:
				return jsonResponse(201, map[string]any{"id": "col-nt", "title": "Nexus Talk", "management_key": "nexus-talk"}), nil
			case r.URL.Path == "/api/v2/admin/collections/col-nt" && r.Method == http.MethodPatch:
				return jsonResponse(200, map[string]any{"id": "col-nt"}), nil
			case strings.HasPrefix(r.URL.Path, "/api/v2/admin/collections/col-nt/items/") && r.Method == http.MethodPut:
				cid := strings.TrimPrefix(r.URL.Path, "/api/v2/admin/collections/col-nt/items/")
				mu.Lock()
				siloCollectionItems = append(siloCollectionItems, cid)
				mu.Unlock()
				return jsonResponse(204, nil), nil
			case r.URL.Path == "/api/v2/admin/collections/col-nt/items":
				return jsonResponse(200, map[string]any{"items": []any{}}), nil
			case r.URL.Path == "/api/v2/admin/catalog/items":
				return jsonResponse(200, map[string]any{
					"items": []any{
						map[string]any{"content_id": "cid-426", "type": "movie", "title": "Vertigo", "year": 1958, "tmdb_id": "426", "imdb_id": "tt0052357"},
					},
					"page": map[string]any{"has_more": false},
				}), nil
			}
			return jsonResponse(404, map[string]any{"error": "not found"}), nil
		}),
	}

	ctx := context.Background()

	// 1. Suppress normal long-poll timeout errors; record HTTP 409 conflicts.
	pollErrMode = "timeout"
	if err := app.pollTelegramUpdatesOnce(ctx, 25); err != nil {
		t.Fatalf("expected nil on context.DeadlineExceeded long-poll timeout, got %v", err)
	}
	pollErrMode = "headers_timeout"
	if err := app.pollTelegramUpdatesOnce(ctx, 25); err != nil {
		t.Fatalf("expected nil on awaiting headers timeout, got %v", err)
	}
	if app.state.Telegram.LastError != "" {
		t.Fatalf("expected suppressed poll timeout not to populate LastError, got %q", app.state.Telegram.LastError)
	}
	pollErrMode = "409"
	if err := app.pollTelegramUpdatesOnce(ctx, 25); err == nil || !strings.Contains(app.state.Telegram.LastError, "409") {
		t.Fatalf("expected 409 error recorded, err=%v lastError=%q", err, app.state.Telegram.LastError)
	}
	pollErrMode = ""
	if err := app.pollTelegramUpdatesOnce(ctx, 25); err != nil || app.state.Telegram.LastError != "" {
		t.Fatalf("expected clean poll to clear LastError, err=%v lastError=%q", err, app.state.Telegram.LastError)
	}

	// 2. Successful Silo collection sync self-heals stale "silo invalid" status & syncs Nexus Talk immediately.
	if err := app.SyncAllEnabled(ctx, NexusTalkListID, "nexus_talk_delivered"); err != nil {
		t.Fatalf("SyncAllEnabled(NexusTalkListID) failed after Silo traffic self-heal: %v", err)
	}
	if !app.isSiloValid() {
		t.Fatalf("expected Silo credential marked valid immediately after working Silo traffic")
	}
	if len(siloCollectionItems) != 1 || siloCollectionItems[0] != "cid-426" {
		t.Fatalf("expected Nexus Talk item cid-426 synced immediately to Silo collection, got %v", siloCollectionItems)
	}

	// 3. /status formats Quiet Hours in local HH:MM (never T...Z ISO) and /queue shows clean title/quality.
	enableTestMockSABAndSonarr(app)
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{MessageID: 1, Chat: TelegramChat{ID: 2002, Type: "private"}, Text: "/status"})
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{MessageID: 2, Chat: TelegramChat{ID: 2002, Type: "private"}, Text: "/queue"})
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{MessageID: 3, Chat: TelegramChat{ID: 2002, Type: "private"}, Text: "/run"})

	// 4. Bare /search prompts user -> next reply resolves title card cleanly.
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{MessageID: 4, Chat: TelegramChat{ID: 2002, Type: "private"}, Text: "/search"})
	app.handleIncomingTelegramMessage(ctx, &TelegramMessage{MessageID: 5, Chat: TelegramChat{ID: 2002, Type: "private"}, Text: "Psycho (1960)"})

	// 5. Post-delivery poster card sends even during Quiet Hours with single IMDb link + [Keep]/[Delete].
	app.notifyNexusTalkOrderProgress(ctx, &app.state.AutomateOrders[0], time.Now().UTC(), "delivered", "")

	mu.Lock()
	var statusTxt, queueTxt, runTxt, promptTxt, searchCardTxt, deliveredCardTxt string
	for _, m := range sentMsgs {
		txt, _ := m["text"].(string)
		if txt == "" {
			txt, _ = m["caption"].(string)
		}
		switch {
		case strings.Contains(txt, "Nexus Status"):
			statusTxt = txt
		case strings.Contains(txt, "Nexus Download Queue") || strings.Contains(txt, "Nexus Radarr Queue"):
			queueTxt = txt
		case strings.Contains(txt, "Run Automate List") || strings.Contains(txt, "Quiet Hours are active until"):
			runTxt = txt
		case strings.Contains(txt, "What movie would you like to search"):
			promptTxt = txt
		case strings.Contains(txt, "Psycho (1960)"):
			searchCardTxt = txt
		case strings.Contains(txt, "imdb.com/title/tt0052357"):
			deliveredCardTxt = txt
		}
	}
	mu.Unlock()

	if statusTxt == "" || strings.Contains(statusTxt, "T") && strings.Contains(statusTxt, "Z") {
		t.Fatalf("expected /status local HH:MM Quiet Hours without UTC ISO, got %q", statusTxt)
	}
	if !strings.Contains(queueTxt, "Vertigo (1958)") || strings.Contains(queueTxt, "REMUX-RAWRELEASE") {
		t.Fatalf("expected /queue clean movie title without raw filename, got %q", queueTxt)
	}
	if !strings.Contains(runTxt, "Quiet Hours are active until") {
		t.Fatalf("expected /run to surface Quiet Hours status & list menu, got %q", runTxt)
	}
	if promptTxt == "" || searchCardTxt == "" {
		t.Fatalf("expected bare /search interactive follow-up flow, prompt=%q card=%q", promptTxt, searchCardTxt)
	}
	if !strings.Contains(deliveredCardTxt, "Vertigo (1958)") {
		t.Fatalf("expected delivered poster card with canonical IMDb link even during Quiet Hours, got %q", deliveredCardTxt)
	}

	// Verify inline button tap clears reply markup immediately.
	app.handleTelegramCallbackQuery(ctx, &TelegramCallbackQuery{
		ID:      "cb-keep-now",
		Data:    "nt:keep:426",
		Message: &TelegramMessage{MessageID: 806, Chat: TelegramChat{ID: 2002, Type: "private"}},
	})
	if len(markupEdits) == 0 {
		t.Fatalf("expected inline keyboard cleared immediately upon callback tap")
	}
}

func TestManifestRoutesMatchServeMux(t *testing.T) {
	type manifestRoute struct {
		ID           string `json:"id"`
		Method       string `json:"method"`
		Path         string `json:"path"`
		StaticAsset  bool   `json:"static_asset"`
		Navigable    bool   `json:"navigable"`
	}
	var doc struct {
		Capabilities []struct {
			ID         string `json:"id"`
			HTTPRoutes *struct {
				Routes []manifestRoute `json:"routes"`
			} `json:"http_routes"`
		} `json:"capabilities"`
		HTTPRoutes []manifestRoute `json:"http_routes"`
	}
	if err := json.Unmarshal(manifestJSON, &doc); err != nil {
		t.Fatalf("unmarshal embedded manifest.json: %v", err)
	}
	var capRoutes []manifestRoute
	for _, cap := range doc.Capabilities {
		if cap.HTTPRoutes != nil {
			capRoutes = cap.HTTPRoutes.Routes
			break
		}
	}
	if len(capRoutes) == 0 || len(doc.HTTPRoutes) == 0 {
		t.Fatalf("expected non-empty capability and top-level http_routes in manifest.json")
	}
	if len(capRoutes) != len(doc.HTTPRoutes) {
		t.Fatalf("manifest route arrays length mismatch: cap=%d top=%d", len(capRoutes), len(doc.HTTPRoutes))
	}
	app := newTestAppForAutomate(t)
	mux := app.buildHTTPMux()

	for i := range capRoutes {
		cr := capRoutes[i]
		tr := doc.HTTPRoutes[i]
		if cr != tr {
			t.Fatalf("manifest route mismatch at %d: cap=%+v top=%+v", i, cr, tr)
		}
		if cr.Path == "/styles.css" || cr.Path == "/app.js" {
			t.Fatalf("legacy dead asset route still declared in manifest.json: %+v", cr)
		}
		var samplePaths []string
		switch cr.Method + " " + cr.Path {
		case "GET /locales/*":
			samplePaths = []string{"/locales/en.json"}
		case "GET /api/automate/lists/*":
			samplePaths = []string{"/api/automate/lists/1/preview"}
		default:
			sp := cr.Path
			sp = strings.ReplaceAll(sp, "{list_id}", "1")
			sp = strings.ReplaceAll(sp, "{id}", "1")
			samplePaths = []string{sp}
		}
		for _, samplePath := range samplePaths {
			req := httptest.NewRequest(cr.Method, "http://plugin.local"+samplePath, nil)
			_, pattern := mux.Handler(req)
			if pattern == "" {
				t.Fatalf("manifest route %s %s (sample %s) has no matching handler in buildHTTPMux()", cr.Method, cr.Path, samplePath)
			}
			if cr.Path == "/" && cr.Method == http.MethodGet {
				rr := httptest.NewRecorder()
				mux.ServeHTTP(rr, req)
				if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "window.__NEXUS_EN_BASE") {
					t.Fatalf("GET / failed: code=%d hasBase=%v", rr.Code, strings.Contains(rr.Body.String(), "window.__NEXUS_EN_BASE"))
				}
			}
		}
	}
}

func TestAppGracefulShutdownUnderActivePoll(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.ensureLifecycleInit()
	app.telegramAPIBase = "https://mock.telegram.local"
	pollStarted := make(chan struct{}, 1)
	pollCanceled := make(chan struct{}, 1)
	app.telegramCliOnce.Do(func() {})
	app.telegramCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			select {
			case pollStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case pollCanceled <- struct{}{}:
			default:
			}
			return nil, r.Context().Err()
		}),
	}
	app.mu.Lock()
	app.state.Telegram.BotToken = "777888999:TEST_TOKEN_SECRET_XYZ_1234567890"
	app.mu.Unlock()

	app.StartTelegramPoller()
	select {
	case <-pollStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for active Telegram poll to start")
	}

	start := time.Now()
	app.Shutdown()
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("expected Shutdown() to cancel active long-poll in <500ms, took %v", elapsed)
	}
	select {
	case <-pollCanceled:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("expected in-flight Telegram HTTP request context to be canceled on Shutdown()")
	}
}

func TestNexusTalkDownloadStartedAndDelayedETANotifications(t *testing.T) {
	app := newTestAppForAutomate(t)
	app.telegramAPIBase = "https://mock.telegram.local"
	var mu sync.Mutex
	var texts []string
	app.telegramCliOnce.Do(func() {})
	app.telegramCli = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if s, _ := body["text"].(string); s != "" {
				mu.Lock()
				texts = append(texts, s)
				mu.Unlock()
			}
			rec := httptest.NewRecorder()
			_, _ = rec.WriteString(`{"ok":true,"result":{"message_id":77}}`)
			return rec.Result(), nil
		}),
	}

	app.mu.Lock()
	app.state.DateTimeSettings = &DateTimeSettings{Timezone: "UTC", TimeFormat: "24h"}
	app.state.Telegram.BotToken = "777888999:TEST_TOKEN_SECRET_XYZ_1234567890"
	app.state.Telegram.AuthorizedChats = []TelegramAuthorizedChat{{ChatID: 2002, Type: "private"}}
	app.state.NexusTalk.Notifications = TelegramNotificationPrefs{
		NotifyNewDownload:   boolPtr(true),
		NotifyFailed:        boolPtr(true),
		SilentStatusUpdates: boolPtr(true),
		SilentAllMessages:   boolPtr(false),
	}
	ord := AutomateOrderRecord{
		ID:               "ORD-NT-MSG-1",
		ListID:           NexusTalkListID,
		NexusTalkRequest: true,
		NexusTalkChatID:  2002,
		Title:            "Heat",
		Year:             1995,
		TMDBID:           949,
		OwnerTag:         NexusTalkTagLabel,
		Status:           AutomateOrderStatusDownloading,
		QualityName:      "Remux-2160p",
		TimeLeft:         "00:12:00",
	}
	app.state.AutomateOrders = []AutomateOrderRecord{ord}
	app.mu.Unlock()

	ctx := context.Background()
	now := time.Now().UTC()

	// 1. Immediate grab notice sends once and avoids duplicate immediate pings.
	app.notifyNexusTalkOrderProgress(ctx, &ord, now, "downloading_started", "")
	ord.NexusTalkDownloadNotified = true
	app.notifyNexusTalkOrderProgress(ctx, &ord, now.Add(2*time.Second), "downloading_started", "")

	// 2. Follow-up ~25s ETA notification sends ETA cleanly and marks ETASent.
	app.notifyNexusTalkOrderProgress(ctx, &ord, now.Add(26*time.Second), "downloading", "")

	mu.Lock()
	defer mu.Unlock()
	if len(texts) != 2 {
		t.Fatalf("expected exactly 2 Telegram messages (immediate grab + delayed ETA), got %d: %+v", len(texts), texts)
	}
	if !strings.Contains(texts[0], "Downloading") || !strings.Contains(texts[0], "Heat") || !strings.Contains(texts[0], "Remux-2160p") {
		t.Fatalf("expected immediate grab notice to contain Downloading, Heat & Remux-2160p, got %q", texts[0])
	}
	if !strings.Contains(texts[1], "Heat") || !strings.Contains(texts[1], "Est. ready") {
		t.Fatalf("expected delayed follow-up notification to include title & Est. ready ETA, got %q", texts[1])
	}
}
