package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	shareLinkFetchTimeout   = 8 * time.Second
	shareLinkMaxRedirects   = 5
	shareLinkMaxHTMLHeadBytes = 64 * 1024
)

// ResolvedMediaRef represents the deterministic media identity extracted from a shared URL or app link.
type ResolvedMediaRef struct {
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	CanonicalURL string `json:"canonical_url"`
	MediaType    string `json:"media_type"` // "movie" or "tv"
	IMDBID       string `json:"imdb_id,omitempty"`
	TMDBID       int    `json:"tmdb_id,omitempty"`
	Title        string `json:"title,omitempty"`
	Year         int    `json:"year,omitempty"`
}

// ShareProvider defines a pluggable link/share-sheet parser for Nexus Talk.
type ShareProvider interface {
	ID() string
	DisplayName() string
	Domains() []string
	MatchAndResolve(ctx context.Context, rawURL string, rawText string) (*ResolvedMediaRef, error)
}

// ShareProviderRegistry holds ordered ShareProviders and exposes active provider metadata to the UI.
type ShareProviderRegistry struct {
	providers []ShareProvider
}

// NewDefaultShareProviderRegistry creates the standard Nexus Talk registry with IMDb, TMDb, Rotten Tomatoes, and Letterboxd.
func NewDefaultShareProviderRegistry(cli *http.Client) *ShareProviderRegistry {
	if cli == nil {
		cli = NewSSRFSafeHTTPClient()
	}
	return &ShareProviderRegistry{
		providers: []ShareProvider{
			&IMDbShareProvider{},
			&TMDBShareProvider{},
			&RottenTomatoesShareProvider{cli: cli},
			&LetterboxdShareProvider{cli: cli},
		},
	}
}

// ListProviderInfo returns active ShareProvider descriptors for the Settings -> Nexus Talk info box.
func (r *ShareProviderRegistry) ListProviderInfo() []ShareProviderInfo {
	if r == nil {
		return nil
	}
	out := make([]ShareProviderInfo, 0, len(r.providers))
	for _, p := range r.providers {
		desc := ""
		switch p.ID() {
		case "imdb":
			desc = "Direct title links & mobile share links (imdb.com)"
		case "tmdb":
			desc = "Movie & TV links (themoviedb.org)"
		case "rottentomatoes":
			desc = "Movie & TV pages via JSON-LD & OpenGraph (rottentomatoes.com)"
		case "letterboxd":
			desc = "Film pages & iOS boxd.it shortlinks (letterboxd.com)"
		}
		out = append(out, ShareProviderInfo{
			ID:          p.ID(),
			Name:        p.DisplayName(),
			Domains:     append([]string(nil), p.Domains()...),
			Description: desc,
		})
	}
	return out
}

// ResolveURL attempts to resolve rawURL against every registered ShareProvider.
func (r *ShareProviderRegistry) ResolveURL(ctx context.Context, rawURL, rawText string) (*ResolvedMediaRef, bool, error) {
	if r == nil {
		return nil, false, nil
	}
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Host == "" {
		return nil, false, nil
	}
	host := strings.ToLower(strings.TrimPrefix(parsed.Hostname(), "www."))
	host = strings.TrimPrefix(host, "m.")
	for _, p := range r.providers {
		matchedDomain := false
		for _, dom := range p.Domains() {
			d := strings.ToLower(strings.TrimPrefix(dom, "www."))
			if host == d || strings.HasSuffix(host, "."+d) {
				matchedDomain = true
				break
			}
		}
		if !matchedDomain {
			continue
		}
		ref, resErr := p.MatchAndResolve(ctx, rawURL, rawText)
		if resErr != nil {
			return nil, true, resErr
		}
		if ref != nil {
			return ref, true, nil
		}
	}
	return nil, false, nil
}

// isBlockedSSRFIP returns true if ip is loopback, RFC1918 private, link-local, CGNAT, multicast, ULA, or unspecified.
func isBlockedSSRFIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 100.64.0.0/10 (Carrier-grade NAT / RFC 6598)
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		// 0.0.0.0/8 ("this network")
		if ip4[0] == 0 {
			return true
		}
		// 192.0.0.0/24, 198.18.0.0/15 (benchmarking), 240.0.0.0/4 (reserved)
		if (ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 0) ||
			(ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19)) ||
			ip4[0] >= 240 {
			return true
		}
	}
	return false
}

func validateSSRFSafeURL(ctx context.Context, rawURL string) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid URL")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q", scheme)
	}
	host := strings.TrimSpace(parsed.Hostname())
	if host == "" {
		return fmt.Errorf("missing hostname")
	}
	lowerHost := strings.ToLower(host)
	if lowerHost == "localhost" || strings.HasSuffix(lowerHost, ".localhost") || strings.HasSuffix(lowerHost, ".local") || strings.HasSuffix(lowerHost, ".internal") {
		return fmt.Errorf("blocked local/internal host %q", host)
	}
	if literalIP := net.ParseIP(host); literalIP != nil {
		if isBlockedSSRFIP(literalIP) {
			return fmt.Errorf("blocked private/loopback IP %s", host)
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("DNS lookup failed for %s: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("no IP addresses resolved for %s", host)
	}
	for _, ip := range ips {
		if isBlockedSSRFIP(ip) {
			return fmt.Errorf("blocked resolved private/loopback IP %s for %s", ip.String(), host)
		}
	}
	return nil
}

// NewSSRFSafeHTTPClient creates an HTTP client that blocks RFC1918/loopback/link-local IPs at dial time and across redirects.
func NewSSRFSafeHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 15 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				host = address
			}
			ip := net.ParseIP(host)
			if isBlockedSSRFIP(ip) {
				return fmt.Errorf("SSRF guard blocked dial to restricted IP %s", host)
			}
			return nil
		},
	}
	tr := &http.Transport{
		Proxy:                 nil, // Never allow proxy bypass of SSRF guard
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: shareLinkFetchTimeout,
	}
	return &http.Client{
		Timeout:   shareLinkFetchTimeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= shareLinkMaxRedirects {
				return fmt.Errorf("stopped after %d redirects", shareLinkMaxRedirects)
			}
			return validateSSRFSafeURL(req.Context(), req.URL.String())
		},
	}
}

func fetchHTMLHeadSafe(ctx context.Context, cli *http.Client, rawURL string) (finalURL string, htmlHead string, err error) {
	if cli == nil {
		cli = NewSSRFSafeHTTPClient()
	}
	// If using standard SSRF transport, explicitly pre-validate URL (test transports can mock round-tripper without DNS).
	if _, isStd := cli.Transport.(*http.Transport); isStd {
		if vErr := validateSSRFSafeURL(ctx, rawURL); vErr != nil {
			return "", "", vErr
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; NexusTalk/1.6)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := cli.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return "", "", fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, rawURL)
	}
	final := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, shareLinkMaxHTMLHeadBytes))
	if err != nil {
		return final, "", err
	}
	return final, string(body), nil
}

var (
	imdbTitleIDRe      = regexp.MustCompile(`(?i)/title/(tt\d{6,10})`)
	tmdbPathRe         = regexp.MustCompile(`(?i)/(movie|tv)/(\d+)(?:-[^/?#]+)?`)
	rtPathRe           = regexp.MustCompile(`(?i)^/(m|tv)/([^/?#]+)`)
	letterboxdFilmRe   = regexp.MustCompile(`(?i)^/film/([^/?#]+)`)
	letterboxdTMDBAttr = regexp.MustCompile(`(?i)data-tmdb-id=["'](\d+)["']`)
	letterboxdTMDBURL  = regexp.MustCompile(`(?i)themoviedb\.org/(movie|tv)/(\d+)`)
	imdbAnyURLRe       = regexp.MustCompile(`(?i)imdb\.com/title/(tt\d{6,10})`)
	jsonLDScriptRe     = regexp.MustCompile(`(?is)<script[^>]+type=["']application/ld\+json["'][^>]*>(.*?)</script>`)
	metaTagRe          = regexp.MustCompile(`(?is)<meta\s+([^>]+)>`)
	metaAttrRe         = regexp.MustCompile(`(?i)(property|name|content)\s*=\s*("([^"]*)"|'([^']*)')`)
	htmlTitleTagRe     = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	titleYearParenRe   = regexp.MustCompile(`^(.*?)\s*\((\d{4})\)\s*$`)
	year4DigitRe       = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	urlExtractRe       = regexp.MustCompile(`https?://[^\s<>"'\)]+`)
)

// extractURLsFromMessage collects URLs from Telegram message entities and plain text.
func extractURLsFromMessage(msg *TelegramMessage) []string {
	if msg == nil {
		return nil
	}
	seen := make(map[string]bool)
	var urls []string
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		trimmed = strings.TrimRight(trimmed, ".,;:!?")
		if trimmed == "" || seen[trimmed] {
			return
		}
		if u, err := url.Parse(trimmed); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			seen[trimmed] = true
			urls = append(urls, trimmed)
		}
	}
	for _, ent := range msg.Entities {
		if ent.Type == "text_link" && ent.URL != "" {
			add(ent.URL)
		}
	}
	for _, ent := range msg.CaptionEntities {
		if ent.Type == "text_link" && ent.URL != "" {
			add(ent.URL)
		}
	}
	combined := msg.Text
	if msg.Caption != "" {
		combined += "\n" + msg.Caption
	}
	for _, match := range urlExtractRe.FindAllString(combined, -1) {
		add(match)
	}
	return urls
}

// --- Provider 1: IMDb ---

type IMDbShareProvider struct{}

func (p *IMDbShareProvider) ID() string          { return "imdb" }
func (p *IMDbShareProvider) DisplayName() string { return "IMDb" }
func (p *IMDbShareProvider) Domains() []string   { return []string{"imdb.com"} }

func (p *IMDbShareProvider) MatchAndResolve(ctx context.Context, rawURL string, rawText string) (*ResolvedMediaRef, error) {
	_ = ctx
	_ = rawText
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, err
	}
	m := imdbTitleIDRe.FindStringSubmatch(parsed.Path)
	if len(m) < 2 {
		return nil, fmt.Errorf("no IMDb title ID found in URL")
	}
	imdbID := strings.ToLower(m[1])
	return &ResolvedMediaRef{
		ProviderID:   p.ID(),
		ProviderName: p.DisplayName(),
		CanonicalURL: fmt.Sprintf("https://www.imdb.com/title/%s/", imdbID),
		MediaType:    "movie", // Resolved definitively via Radarr/TMDb lookup
		IMDBID:       imdbID,
	}, nil
}

// --- Provider 2: TMDb ---

type TMDBShareProvider struct{}

func (p *TMDBShareProvider) ID() string          { return "tmdb" }
func (p *TMDBShareProvider) DisplayName() string { return "TMDb" }
func (p *TMDBShareProvider) Domains() []string   { return []string{"themoviedb.org"} }

func (p *TMDBShareProvider) MatchAndResolve(ctx context.Context, rawURL string, rawText string) (*ResolvedMediaRef, error) {
	_ = ctx
	_ = rawText
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, err
	}
	m := tmdbPathRe.FindStringSubmatch(parsed.Path)
	if len(m) < 3 {
		return nil, fmt.Errorf("no TMDb movie or TV ID found in URL")
	}
	mt := strings.ToLower(m[1])
	id, err := strconv.Atoi(m[2])
	if err != nil || id <= 0 {
		return nil, fmt.Errorf("invalid TMDb ID in URL")
	}
	return &ResolvedMediaRef{
		ProviderID:   p.ID(),
		ProviderName: p.DisplayName(),
		CanonicalURL: fmt.Sprintf("https://www.themoviedb.org/%s/%d", mt, id),
		MediaType:    mt,
		TMDBID:       id,
	}, nil
}

// --- Provider 3: Rotten Tomatoes ---

type RottenTomatoesShareProvider struct {
	cli *http.Client
}

func (p *RottenTomatoesShareProvider) ID() string          { return "rottentomatoes" }
func (p *RottenTomatoesShareProvider) DisplayName() string { return "Rotten Tomatoes" }
func (p *RottenTomatoesShareProvider) Domains() []string   { return []string{"rottentomatoes.com"} }

func (p *RottenTomatoesShareProvider) MatchAndResolve(ctx context.Context, rawURL string, rawText string) (*ResolvedMediaRef, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, err
	}
	m := rtPathRe.FindStringSubmatch(parsed.Path)
	if len(m) < 3 {
		return nil, fmt.Errorf("unsupported Rotten Tomatoes URL path")
	}
	mediaType := "movie"
	if strings.EqualFold(m[1], "tv") {
		mediaType = "tv"
	}
	finalURL, htmlHead, fetchErr := fetchHTMLHeadSafe(ctx, p.cli, rawURL)
	if fetchErr != nil {
		return nil, fetchErr
	}
	title, year, imdbID, tmdbID := extractHTMLMetadata(htmlHead)
	if title == "" {
		// Fallback to text or slug
		title, year = parseTitleAndYearFromText(rawText)
		if title == "" {
			title = strings.ReplaceAll(strings.TrimSpace(m[2]), "_", " ")
		}
	}
	canon := finalURL
	if canon == "" {
		canon = rawURL
	}
	return &ResolvedMediaRef{
		ProviderID:   p.ID(),
		ProviderName: p.DisplayName(),
		CanonicalURL: canon,
		MediaType:    mediaType,
		IMDBID:       imdbID,
		TMDBID:       tmdbID,
		Title:        title,
		Year:         year,
	}, nil
}

// --- Provider 4: Letterboxd (including boxd.it shortlinks) ---

type LetterboxdShareProvider struct {
	cli *http.Client
}

func (p *LetterboxdShareProvider) ID() string          { return "letterboxd" }
func (p *LetterboxdShareProvider) DisplayName() string { return "Letterboxd" }
func (p *LetterboxdShareProvider) Domains() []string   { return []string{"letterboxd.com", "boxd.it"} }

func (p *LetterboxdShareProvider) MatchAndResolve(ctx context.Context, rawURL string, rawText string) (*ResolvedMediaRef, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, err
	}
	host := strings.ToLower(strings.TrimPrefix(parsed.Hostname(), "www."))
	if host != "boxd.it" && !letterboxdFilmRe.MatchString(parsed.Path) {
		return nil, fmt.Errorf("unsupported Letterboxd URL path")
	}

	finalURL, htmlHead, fetchErr := fetchHTMLHeadSafe(ctx, p.cli, rawURL)
	if fetchErr != nil {
		return nil, fetchErr
	}
	if finalURL != "" {
		if fp, pErr := url.Parse(finalURL); pErr == nil {
			fHost := strings.ToLower(strings.TrimPrefix(fp.Hostname(), "www."))
			if fHost != "letterboxd.com" && !strings.HasSuffix(fHost, ".letterboxd.com") {
				return nil, fmt.Errorf("unexpected redirect target host %q", fHost)
			}
		}
	}

	title, year, imdbID, tmdbID := extractHTMLMetadata(htmlHead)
	if tmdbID == 0 {
		if attrM := letterboxdTMDBAttr.FindStringSubmatch(htmlHead); len(attrM) >= 2 {
			tmdbID, _ = strconv.Atoi(attrM[1])
		}
	}
	mediaType := "movie"
	if tmdbID == 0 {
		if uM := letterboxdTMDBURL.FindStringSubmatch(htmlHead); len(uM) >= 3 {
			if strings.EqualFold(uM[1], "tv") {
				mediaType = "tv"
			}
			tmdbID, _ = strconv.Atoi(uM[2])
		}
	}
	if imdbID == "" {
		if iM := imdbAnyURLRe.FindStringSubmatch(htmlHead); len(iM) >= 2 {
			imdbID = strings.ToLower(iM[1])
		}
	}
	if title == "" {
		title, year = parseTitleAndYearFromText(rawText)
	}
	canon := finalURL
	if canon == "" {
		canon = rawURL
	}
	return &ResolvedMediaRef{
		ProviderID:   p.ID(),
		ProviderName: p.DisplayName(),
		CanonicalURL: canon,
		MediaType:    mediaType,
		IMDBID:       imdbID,
		TMDBID:       tmdbID,
		Title:        title,
		Year:         year,
	}, nil
}

// --- HTML JSON-LD / OpenGraph Metadata Extraction ---

func parseTitleAndYearFromText(raw string) (string, int) {
	s := html.UnescapeString(strings.TrimSpace(raw))
	if s == "" {
		return "", 0
	}
	for _, sep := range []string{" | Rotten Tomatoes", " - Rotten Tomatoes", " • Letterboxd", " - Letterboxd", " — Letterboxd"} {
		if idx := strings.Index(s, sep); idx > 0 {
			s = strings.TrimSpace(s[:idx])
		}
	}
	if m := titleYearParenRe.FindStringSubmatch(s); len(m) == 3 {
		yr, _ := strconv.Atoi(m[2])
		return strings.TrimSpace(m[1]), yr
	}
	return s, 0
}

func extractMetaMap(htmlText string) map[string]string {
	out := make(map[string]string)
	for _, m := range metaTagRe.FindAllStringSubmatch(htmlText, -1) {
		attrs := m[1]
		var key, val string
		for _, am := range metaAttrRe.FindAllStringSubmatch(attrs, -1) {
			attrName := strings.ToLower(am[1])
			attrVal := am[3]
			if attrVal == "" {
				attrVal = am[4]
			}
			attrVal = html.UnescapeString(strings.TrimSpace(attrVal))
			if attrName == "property" || attrName == "name" {
				key = strings.ToLower(attrVal)
			} else if attrName == "content" {
				val = attrVal
			}
		}
		if key != "" && val != "" {
			if _, exists := out[key]; !exists {
				out[key] = val
			}
		}
	}
	return out
}

func extractYearFromAny(v any) int {
	switch tv := v.(type) {
	case string:
		if m := year4DigitRe.FindStringSubmatch(tv); len(m) >= 2 {
			yr, _ := strconv.Atoi(m[1])
			return yr
		}
	case float64:
		yr := int(tv)
		if yr >= 1888 && yr <= 2100 {
			return yr
		}
	case map[string]any:
		for _, k := range []string{"startDate", "datePublished", "dateCreated", "releaseDate"} {
			if yr := extractYearFromAny(tv[k]); yr > 0 {
				return yr
			}
		}
	case []any:
		for _, item := range tv {
			if yr := extractYearFromAny(item); yr > 0 {
				return yr
			}
		}
	}
	return 0
}

func extractHTMLMetadata(htmlHead string) (title string, year int, imdbID string, tmdbID int) {
	if imdbM := imdbAnyURLRe.FindStringSubmatch(htmlHead); len(imdbM) >= 2 {
		imdbID = strings.ToLower(imdbM[1])
	}
	if tmdbM := letterboxdTMDBURL.FindStringSubmatch(htmlHead); len(tmdbM) >= 3 {
		tmdbID, _ = strconv.Atoi(tmdbM[2])
	}

	// 1. JSON-LD blocks
	for _, sm := range jsonLDScriptRe.FindAllStringSubmatch(htmlHead, -1) {
		rawJSON := strings.TrimSpace(sm[1])
		// Strip JS comments like /*<![CDATA[*/ ... /*]]>*/ used by Letterboxd
		rawJSON = strings.TrimPrefix(rawJSON, "/*<![CDATA[*/")
		rawJSON = strings.TrimSuffix(rawJSON, "/*]]>*/")
		rawJSON = strings.TrimSpace(rawJSON)
		if rawJSON == "" {
			continue
		}
		var doc any
		if err := json.Unmarshal([]byte(rawJSON), &doc); err != nil {
			continue
		}
		var inspectObj func(obj map[string]any)
		inspectObj = func(obj map[string]any) {
			if obj == nil {
				return
			}
			if name, _ := obj["name"].(string); strings.TrimSpace(name) != "" && title == "" {
				t, y := parseTitleAndYearFromText(name)
				title = t
				if y > 0 && year == 0 {
					year = y
				}
			}
			if year == 0 {
				for _, k := range []string{"dateCreated", "datePublished", "releaseDate", "releasedEvent", "startDate"} {
					if yr := extractYearFromAny(obj[k]); yr > 0 {
						year = yr
						break
					}
				}
			}
			if imdbID == "" {
				if sameAs, _ := obj["sameAs"].(string); sameAs != "" {
					if im := imdbTitleIDRe.FindStringSubmatch(sameAs); len(im) >= 2 {
						imdbID = strings.ToLower(im[1])
					}
				}
			}
			if graph, ok := obj["@graph"].([]any); ok {
				for _, g := range graph {
					if gm, ok := g.(map[string]any); ok {
						inspectObj(gm)
					}
				}
			}
		}
		switch typed := doc.(type) {
		case map[string]any:
			inspectObj(typed)
		case []any:
			for _, el := range typed {
				if m, ok := el.(map[string]any); ok {
					inspectObj(m)
				}
			}
		}
	}

	// 2. OpenGraph / Meta tags fallback
	meta := extractMetaMap(htmlHead)
	for _, k := range []string{"og:title", "twitter:title", "title"} {
		if val := meta[k]; val != "" {
			t, y := parseTitleAndYearFromText(val)
			if title == "" && t != "" {
				title = t
			}
			if year == 0 && y > 0 {
				year = y
			}
		}
	}
	if year == 0 {
		for _, k := range []string{"video:release_date", "release_date", "twitter:data1"} {
			if val := meta[k]; val != "" {
				if yr := extractYearFromAny(val); yr > 0 {
					year = yr
					break
				}
			}
		}
	}

	// 3. HTML <title> tag fallback
	if title == "" || year == 0 {
		if tm := htmlTitleTagRe.FindStringSubmatch(htmlHead); len(tm) >= 2 {
			t, y := parseTitleAndYearFromText(tm[1])
			if title == "" && t != "" {
				title = t
			}
			if year == 0 && y > 0 {
				year = y
			}
		}
	}

	return strings.TrimSpace(title), year, imdbID, tmdbID
}
