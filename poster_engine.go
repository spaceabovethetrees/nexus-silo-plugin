package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	_ "golang.org/x/image/webp"
)

//go:embed assets/fonts/*.ttf
var embeddedFonts embed.FS

const (
	posterWidth          = 1000
	posterHeight         = 1500
	posterJPEGQuality    = 92
	posterMaxTitleRunes  = 44
	posterMaxLines       = 4
	posterMinFontSize    = 46.0
	posterBaseFontSize   = 114.0
	posterMaxExtractSize = 3 << 20 // 3 MiB cap for thumbnail color extraction
)

type fontRegistryEntry struct {
	Info     PosterFontInfo
	Filename string
}

var posterFontCatalog = []fontRegistryEntry{
	{Info: PosterFontInfo{ID: "montserrat", Label: "Montserrat", Style: "Geometric Sans"}, Filename: "assets/fonts/Montserrat-Bold.ttf"},
	{Info: PosterFontInfo{ID: "poppins", Label: "Poppins", Style: "Modern Sans"}, Filename: "assets/fonts/Poppins-Bold.ttf"},
	{Info: PosterFontInfo{ID: "opensans", Label: "Open Sans", Style: "Clean Sans"}, Filename: "assets/fonts/OpenSans-Bold.ttf"},
	{Info: PosterFontInfo{ID: "oswald", Label: "Oswald", Style: "Condensed Display"}, Filename: "assets/fonts/Oswald-Bold.ttf"},
	{Info: PosterFontInfo{ID: "bebas", Label: "Bebas Neue", Style: "Cinema Display"}, Filename: "assets/fonts/BebasNeue-Regular.ttf"},
	{Info: PosterFontInfo{ID: "barlow", Label: "Barlow Condensed", Style: "Editorial Condensed"}, Filename: "assets/fonts/BarlowCondensed-Bold.ttf"},
	{Info: PosterFontInfo{ID: "cormorant", Label: "Cormorant", Style: "Editorial Serif"}, Filename: "assets/fonts/Cormorant-Bold.ttf"},
	{Info: PosterFontInfo{ID: "crimson", Label: "Crimson Text", Style: "Classic Serif"}, Filename: "assets/fonts/CrimsonText-Bold.ttf"},
	{Info: PosterFontInfo{ID: "anton", Label: "Anton", Style: "Impact Poster"}, Filename: "assets/fonts/Anton-Regular.ttf"},
}

var (
	parsedFontsOnce sync.Once
	parsedFonts     map[string]*opentype.Font
	parsedFontsErr  error
)

func loadParsedFonts() (map[string]*opentype.Font, error) {
	parsedFontsOnce.Do(func() {
		parsedFonts = make(map[string]*opentype.Font, len(posterFontCatalog))
		for _, entry := range posterFontCatalog {
			raw, err := embeddedFonts.ReadFile(entry.Filename)
			if err != nil {
				parsedFontsErr = fmt.Errorf("read embedded font %s: %w", entry.Filename, err)
				return
			}
			f, err := opentype.Parse(raw)
			if err != nil {
				parsedFontsErr = fmt.Errorf("parse embedded font %s: %w", entry.Filename, err)
				return
			}
			parsedFonts[entry.Info.ID] = f
		}
	})
	return parsedFonts, parsedFontsErr
}

// GetPosterFontCatalog returns metadata for all embedded Google Fonts.
func GetPosterFontCatalog() []PosterFontInfo {
	out := make([]PosterFontInfo, len(posterFontCatalog))
	for i, item := range posterFontCatalog {
		out[i] = item.Info
	}
	return out
}

// BuiltinPosterTemplates returns curated built-in Nexus Poster Designer presets.
func BuiltinPosterTemplates() []PosterTemplate {
	return []PosterTemplate{
		{
			ID:      "midnight-cinema",
			Name:    "Midnight Cinema",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:     "montserrat",
				TextColor:      "#F8FAFC",
				Align:          "center",
				TextScale:      1.0,
				AutoLineBreak:  boolPtr(true),
				PrimaryColor:   "#0F172A",
				SecondaryColor: "#1E3A5F",
				GradientStyle:  "linear",
				GradientAngle:  135,
				Vignette:       0.45,
				ShowEmblem:     boolPtr(true),
				ShowStatusDot:  boolPtr(true),
			},
		},
		{
			ID:      "crimson-noir",
			Name:    "Crimson Noir",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:     "bebas",
				TextColor:      "#FAF5F5",
				Align:          "center",
				TextScale:      1.08,
				AutoLineBreak:  boolPtr(true),
				PrimaryColor:   "#14090E",
				SecondaryColor: "#6B1226",
				GradientStyle:  "radial",
				GradientAngle:  145,
				Vignette:       0.55,
				ShowEmblem:     boolPtr(true),
				ShowStatusDot:  boolPtr(true),
			},
		},
		{
			ID:      "emerald-vault",
			Name:    "Emerald Vault",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:     "barlow",
				TextColor:      "#ECFDF5",
				Align:          "center",
				TextScale:      1.04,
				AutoLineBreak:  boolPtr(true),
				PrimaryColor:   "#071A16",
				SecondaryColor: "#0F4C3A",
				GradientStyle:  "linear",
				GradientAngle:  145,
				Vignette:       0.42,
				ShowEmblem:     boolPtr(true),
				ShowStatusDot:  boolPtr(true),
			},
		},
		{
			ID:      "amber-marquee",
			Name:    "Amber Marquee",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:     "oswald",
				TextColor:      "#FEF3C7",
				Align:          "center",
				TextScale:      1.02,
				AutoLineBreak:  boolPtr(true),
				PrimaryColor:   "#1A1109",
				SecondaryColor: "#783B12",
				GradientStyle:  "linear",
				GradientAngle:  130,
				Vignette:       0.50,
				ShowEmblem:     boolPtr(true),
				ShowStatusDot:  boolPtr(true),
			},
		},
		{
			ID:      "editorial-serif",
			Name:    "Editorial Serif",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:     "cormorant",
				TextColor:      "#F5EFE6",
				Align:          "center",
				TextScale:      1.05,
				AutoLineBreak:  boolPtr(true),
				PrimaryColor:   "#161517",
				SecondaryColor: "#312B27",
				GradientStyle:  "radial",
				GradientAngle:  135,
				Vignette:       0.52,
				ShowEmblem:     boolPtr(true),
				ShowStatusDot:  boolPtr(true),
			},
		},
		{
			ID:      "royal-velvet",
			Name:    "Royal Velvet",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:     "poppins",
				TextColor:      "#F5F3FF",
				Align:          "center",
				TextScale:      1.0,
				AutoLineBreak:  boolPtr(true),
				PrimaryColor:   "#120B24",
				SecondaryColor: "#4C1D95",
				GradientStyle:  "linear",
				GradientAngle:  150,
				Vignette:       0.45,
				ShowEmblem:     boolPtr(true),
				ShowStatusDot:  boolPtr(true),
			},
		},
	}
}

func defaultPosterConfig() PosterConfig {
	return BuiltinPosterTemplates()[0].Config
}

func normalizeHexColor(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	if !strings.HasPrefix(s, "#") {
		s = "#" + s
	}
	if len(s) == 4 {
		r, g, b := s[1], s[2], s[3]
		s = fmt.Sprintf("#%c%c%c%c%c%c", r, r, g, g, b, b)
	}
	if len(s) != 7 {
		return fallback
	}
	for i := 1; i < 7; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return fallback
		}
	}
	return strings.ToUpper(s)
}

func parseHexRGBA(hexStr string, fallback color.NRGBA) color.NRGBA {
	norm := normalizeHexColor(hexStr, "")
	if norm == "" {
		return fallback
	}
	var r, g, b uint8
	if _, err := fmt.Sscanf(norm, "#%02X%02X%02X", &r, &g, &b); err != nil {
		return fallback
	}
	return color.NRGBA{R: r, G: g, B: b, A: 255}
}

func isValidPosterFont(id string) bool {
	for _, entry := range posterFontCatalog {
		if entry.Info.ID == id {
			return true
		}
	}
	return false
}

func normalizePosterConfig(cfg PosterConfig) PosterConfig {
	def := defaultPosterConfig()
	cfg.FontFamily = strings.ToLower(strings.TrimSpace(cfg.FontFamily))
	if !isValidPosterFont(cfg.FontFamily) {
		cfg.FontFamily = def.FontFamily
	}
	cfg.TextColor = normalizeHexColor(cfg.TextColor, def.TextColor)
	switch strings.ToLower(strings.TrimSpace(cfg.Align)) {
	case "left", "right", "center":
		cfg.Align = strings.ToLower(strings.TrimSpace(cfg.Align))
	default:
		cfg.Align = def.Align
	}
	if cfg.TextScale <= 0 {
		cfg.TextScale = def.TextScale
	}
	if cfg.TextScale < 0.65 {
		cfg.TextScale = 0.65
	} else if cfg.TextScale > 1.45 {
		cfg.TextScale = 1.45
	}
	if cfg.AutoLineBreak == nil {
		cfg.AutoLineBreak = boolPtr(true)
	} else {
		cfg.AutoLineBreak = boolPtr(*cfg.AutoLineBreak)
	}
	cfg.PrimaryColor = normalizeHexColor(cfg.PrimaryColor, def.PrimaryColor)
	cfg.SecondaryColor = normalizeHexColor(cfg.SecondaryColor, def.SecondaryColor)
	switch strings.ToLower(strings.TrimSpace(cfg.GradientStyle)) {
	case "linear", "radial", "solid":
		cfg.GradientStyle = strings.ToLower(strings.TrimSpace(cfg.GradientStyle))
	default:
		cfg.GradientStyle = def.GradientStyle
	}
	cfg.GradientAngle = ((cfg.GradientAngle % 360) + 360) % 360
	if cfg.Vignette < 0 {
		cfg.Vignette = 0
	} else if cfg.Vignette > 1.0 {
		cfg.Vignette = 1.0
	}
	if cfg.ShowEmblem == nil {
		cfg.ShowEmblem = boolPtr(true)
	} else {
		cfg.ShowEmblem = boolPtr(*cfg.ShowEmblem)
	}
	if cfg.ShowStatusDot == nil {
		cfg.ShowStatusDot = boolPtr(true)
	} else {
		cfg.ShowStatusDot = boolPtr(*cfg.ShowStatusDot)
	}
	return cfg
}

func normalizePosterMasterSettings(s PosterMasterSettings) PosterMasterSettings {
	if s.EnabledByDefault == nil {
		s.EnabledByDefault = boolPtr(true)
	} else {
		s.EnabledByDefault = boolPtr(*s.EnabledByDefault)
	}
	if strings.TrimSpace(s.DefaultTemplateID) == "" {
		s.DefaultTemplateID = "midnight-cinema"
	}
	if s.DefaultConfig.FontFamily == "" {
		if tpl, ok := findPosterTemplate(s, s.DefaultTemplateID); ok {
			s.DefaultConfig = tpl.Config
		}
	}
	s.DefaultConfig = normalizePosterConfig(s.DefaultConfig)

	seen := make(map[string]bool)
	cleaned := make([]PosterTemplate, 0, len(s.Templates))
	for _, tpl := range s.Templates {
		id := strings.TrimSpace(tpl.ID)
		name := strings.TrimSpace(tpl.Name)
		if id == "" || name == "" || tpl.BuiltIn || seen[id] {
			continue
		}
		seen[id] = true
		cleaned = append(cleaned, PosterTemplate{
			ID:      id,
			Name:    name,
			BuiltIn: false,
			Config:  normalizePosterConfig(tpl.Config),
		})
	}
	s.Templates = cleaned
	return s
}

func findPosterTemplate(settings PosterMasterSettings, templateID string) (PosterTemplate, bool) {
	id := strings.TrimSpace(templateID)
	if id == "" {
		return PosterTemplate{}, false
	}
	for _, tpl := range BuiltinPosterTemplates() {
		if tpl.ID == id {
			return tpl, true
		}
	}
	for _, tpl := range settings.Templates {
		if tpl.ID == id {
			return tpl, true
		}
	}
	return PosterTemplate{}, false
}

func isPosterEnabledForRule(rule *ListSyncRule, master PosterMasterSettings) bool {
	if rule != nil && rule.PosterEnabled != nil {
		return *rule.PosterEnabled
	}
	if master.EnabledByDefault != nil {
		return *master.EnabledByDefault
	}
	return true
}

func isPosterAutoTitleForRule(rule *ListSyncRule) bool {
	if rule != nil && rule.PosterAutoTitle != nil {
		return *rule.PosterAutoTitle
	}
	return true
}

func isPosterUseDefaultForRule(rule *ListSyncRule) bool {
	if rule != nil && rule.PosterUseDefault != nil {
		return *rule.PosterUseDefault
	}
	return true
}

func resolveRuleCollectionTitle(rule *ListSyncRule, meta MDBListMeta, hasMeta bool) string {
	if rule != nil {
		if t := strings.TrimSpace(rule.CustomTitle); t != "" {
			return t
		}
	}
	if hasMeta {
		if t := strings.TrimSpace(meta.Name); t != "" {
			return t
		}
	}
	if rule != nil && rule.ListID != 0 {
		return fmt.Sprintf("List #%d", rule.ListID)
	}
	return "Nexus Collection"
}

func resolvePosterSpec(rule *ListSyncRule, meta MDBListMeta, hasMeta bool, master PosterMasterSettings, autoSyncLibrary bool) CollectionPosterSpec {
	master = normalizePosterMasterSettings(master)
	title := resolveRuleCollectionTitle(rule, meta, hasMeta)

	posterText := title
	if rule != nil {
		if custom := strings.TrimSpace(rule.PosterText); custom != "" {
			posterText = custom
		}
	}

	cfg := master.DefaultConfig
	if rule != nil && !isPosterUseDefaultForRule(rule) {
		if rule.PosterCustom != nil {
			cfg = normalizePosterConfig(*rule.PosterCustom)
		} else if tpl, ok := findPosterTemplate(master, rule.PosterTemplateID); ok {
			cfg = normalizePosterConfig(tpl.Config)
		}
	}

	syncEnabled := false
	if rule != nil {
		syncEnabled = rule.Enabled
	}

	return CollectionPosterSpec{
		Text:            truncatePosterTitle(posterText, posterMaxTitleRunes),
		Config:          normalizePosterConfig(cfg),
		SyncEnabled:     syncEnabled,
		AutoSyncLibrary: autoSyncLibrary,
		AutomateState:   "",
	}
}

// ComputePosterSpecHash computes a deterministic SHA256 fingerprint for caching/deduplicating poster uploads.
func ComputePosterSpecHash(spec CollectionPosterSpec) string {
	spec.Config = normalizePosterConfig(spec.Config)
	spec.Text = truncatePosterTitle(spec.Text, posterMaxTitleRunes)
	raw, _ := json.Marshal(spec)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func truncatePosterTitle(raw string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(strings.ReplaceAll(raw, "\r\n", "\n")), " ")
	if strings.Contains(raw, "\n") {
		lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
		for i := range lines {
			lines[i] = strings.Join(strings.Fields(lines[i]), " ")
		}
		cleaned = strings.TrimSpace(strings.Join(lines, "\n"))
	}
	if cleaned == "" {
		return "Nexus"
	}
	runes := []rune(cleaned)
	if maxRunes <= 3 || len(runes) <= maxRunes {
		return cleaned
	}
	cut := maxRunes - 3
	windowStart := cut - 12
	if windowStart < 0 {
		windowStart = 0
	}
	breakAt := -1
	for i := cut; i >= windowStart; i-- {
		if unicode.IsSpace(runes[i]) {
			breakAt = i
			break
		}
	}
	if breakAt > 0 {
		cut = breakAt
	}
	trimmed := strings.TrimRightFunc(string(runes[:cut]), func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == ';' || r == ':' || r == '-'
	})
	if trimmed == "" {
		trimmed = string(runes[:maxRunes-3])
	}
	return trimmed + "..."
}

func measureTextWidthPx(face font.Face, s string) float64 {
	adv := font.MeasureString(face, s)
	return float64(adv) / 64.0
}

func wrapPosterLines(face font.Face, text string, maxWidth float64, autoBreak bool) ([]string, bool) {
	if !autoBreak {
		rawLines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
		out := make([]string, 0, len(rawLines))
		allFit := true
		for _, ln := range rawLines {
			t := strings.TrimSpace(ln)
			if t == "" {
				continue
			}
			if measureTextWidthPx(face, t) > maxWidth {
				allFit = false
			}
			out = append(out, t)
		}
		if len(out) == 0 {
			out = []string{"Nexus"}
		}
		return out, allFit && len(out) <= posterMaxLines
	}

	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{"Nexus"}, true
	}

	// Single line check first.
	joined := strings.Join(words, " ")
	if measureTextWidthPx(face, joined) <= maxWidth {
		return []string{joined}, true
	}

	// Greedy wrap first.
	var lines []string
	cur := ""
	for _, w := range words {
		if measureTextWidthPx(face, w) > maxWidth {
			return nil, false
		}
		if cur == "" {
			cur = w
			continue
		}
		cand := cur + " " + w
		if measureTextWidthPx(face, cand) <= maxWidth {
			cur = cand
		} else {
			lines = append(lines, cur)
			cur = w
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}

	// Rebalance 2-line wraps when greedy leaves an unbalanced short orphan word on line 2.
	if len(lines) == 2 && len(words) >= 3 {
		bestIdx := -1
		bestDiff := math.MaxFloat64
		for split := 1; split < len(words); split++ {
			l1 := strings.Join(words[:split], " ")
			l2 := strings.Join(words[split:], " ")
			w1 := measureTextWidthPx(face, l1)
			w2 := measureTextWidthPx(face, l2)
			if w1 <= maxWidth && w2 <= maxWidth {
				diff := math.Abs(w1 - w2)
				if diff < bestDiff {
					bestDiff = diff
					bestIdx = split
				}
			}
		}
		if bestIdx > 0 {
			lines = []string{
				strings.Join(words[:bestIdx], " "),
				strings.Join(words[bestIdx:], " "),
			}
		}
	}

	return lines, len(lines) <= posterMaxLines
}

func forceBreakTextToFit(face font.Face, text string, maxWidth float64, maxLines int) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{"Nexus"}
	}
	var lines []string
	cur := ""
	for _, w := range words {
		cand := w
		if cur != "" {
			cand = cur + " " + w
		}
		if measureTextWidthPx(face, cand) <= maxWidth {
			cur = cand
			continue
		}
		if cur != "" {
			lines = append(lines, cur)
			cur = w
		} else {
			runes := []rune(w)
			for len(runes) > 1 && measureTextWidthPx(face, string(runes)+"...") > maxWidth {
				runes = runes[:len(runes)-1]
			}
			lines = append(lines, string(runes)+"...")
			cur = ""
		}
		if len(lines) >= maxLines {
			break
		}
	}
	if cur != "" && len(lines) < maxLines {
		lines = append(lines, cur)
	}
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	if len(lines) == maxLines {
		last := lines[maxLines-1]
		if measureTextWidthPx(face, last) > maxWidth {
			runes := []rune(last)
			for len(runes) > 1 && measureTextWidthPx(face, string(runes)+"...") > maxWidth {
				runes = runes[:len(runes)-1]
			}
			lines[maxLines-1] = strings.TrimSpace(string(runes)) + "..."
		}
	}
	return lines
}

func layoutPosterText(parsed *opentype.Font, text string, cfg PosterConfig, maxWidth, maxHeight float64) (font.Face, []string, float64) {
	autoBreak := cfg.AutoLineBreak == nil || *cfg.AutoLineBreak
	startSize := posterBaseFontSize * cfg.TextScale
	if startSize < posterMinFontSize {
		startSize = posterMinFontSize
	}
	if startSize > 168.0 {
		startSize = 168.0
	}

	for sz := startSize; sz >= posterMinFontSize; sz -= 4.0 {
		face, err := opentype.NewFace(parsed, &opentype.FaceOptions{
			Size:    sz,
			DPI:     72,
			Hinting: font.HintingFull,
		})
		if err != nil {
			continue
		}
		lines, ok := wrapPosterLines(face, text, maxWidth, autoBreak)
		lineHeight := sz * 1.18
		totalH := float64(len(lines)) * lineHeight
		if ok && totalH <= maxHeight {
			return face, lines, lineHeight
		}
		_ = face.Close()
	}

	face, _ := opentype.NewFace(parsed, &opentype.FaceOptions{
		Size:    posterMinFontSize,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	lines := forceBreakTextToFit(face, text, maxWidth, posterMaxLines)
	return face, lines, posterMinFontSize * 1.18
}

func lerpU8(a, b uint8, t float64) uint8 {
	v := float64(a) + (float64(b)-float64(a))*t
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func blendPixel(dst *image.RGBA, x, y int, c color.NRGBA, alpha float64) {
	if alpha <= 0 || x < 0 || y < 0 || x >= posterWidth || y >= posterHeight {
		return
	}
	if alpha > 1 {
		alpha = 1
	}
	a := (float64(c.A) / 255.0) * alpha
	if a <= 0 {
		return
	}
	off := dst.PixOffset(x, y)
	inv := 1.0 - a
	dst.Pix[off+0] = uint8(math.Round(float64(dst.Pix[off+0])*inv + float64(c.R)*a))
	dst.Pix[off+1] = uint8(math.Round(float64(dst.Pix[off+1])*inv + float64(c.G)*a))
	dst.Pix[off+2] = uint8(math.Round(float64(dst.Pix[off+2])*inv + float64(c.B)*a))
	dst.Pix[off+3] = 255
}

func drawAADisk(dst *image.RGBA, cx, cy, r float64, c color.NRGBA) {
	minX := int(math.Floor(cx - r - 1.5))
	maxX := int(math.Ceil(cx + r + 1.5))
	minY := int(math.Floor(cy - r - 1.5))
	maxY := int(math.Ceil(cy + r + 1.5))
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			dx := float64(x) + 0.5 - cx
			dy := float64(y) + 0.5 - cy
			d := math.Hypot(dx, dy)
			cov := r + 0.65 - d
			if cov > 0 {
				blendPixel(dst, x, y, c, math.Min(1.0, cov))
			}
		}
	}
}

func drawAARing(dst *image.RGBA, cx, cy, r, stroke float64, c color.NRGBA) {
	half := stroke * 0.5
	minX := int(math.Floor(cx - r - half - 1.5))
	maxX := int(math.Ceil(cx + r + half + 1.5))
	minY := int(math.Floor(cy - r - half - 1.5))
	maxY := int(math.Ceil(cy + r + half + 1.5))
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			dx := float64(x) + 0.5 - cx
			dy := float64(y) + 0.5 - cy
			d := math.Abs(math.Hypot(dx, dy) - r)
			cov := half + 0.65 - d
			if cov > 0 {
				blendPixel(dst, x, y, c, math.Min(1.0, cov))
			}
		}
	}
}

func drawAASegment(dst *image.RGBA, x1, y1, x2, y2, stroke float64, c color.NRGBA) {
	half := stroke * 0.5
	minX := int(math.Floor(math.Min(x1, x2) - half - 1.5))
	maxX := int(math.Ceil(math.Max(x1, x2) + half + 1.5))
	minY := int(math.Floor(math.Min(y1, y2) - half - 1.5))
	maxY := int(math.Ceil(math.Max(y1, y2) + half + 1.5))
	vx := x2 - x1
	vy := y2 - y1
	vLen2 := vx*vx + vy*vy
	if vLen2 == 0 {
		return
	}
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			px := float64(x) + 0.5 - x1
			py := float64(y) + 0.5 - y1
			t := (px*vx + py*vy) / vLen2
			if t < 0 {
				t = 0
			} else if t > 1 {
				t = 1
			}
			dx := px - vx*t
			dy := py - vy*t
			d := math.Hypot(dx, dy)
			cov := half + 0.65 - d
			if cov > 0 {
				blendPixel(dst, x, y, c, math.Min(1.0, cov))
			}
		}
	}
}

func drawNexusEmblem(dst *image.RGBA, centerX, centerY, size float64, col color.NRGBA) {
	scale := size / 24.0
	ox := centerX - 12.0*scale
	oy := centerY - 12.0*scale
	stroke := math.Max(3.5, 1.85*scale)

	emblemColor := color.NRGBA{R: col.R, G: col.G, B: col.B, A: 218}
	segments := [][4]float64{
		{12.342, 9.316, 14.106, 5.789},
		{12.59, 14.545, 14.94, 18.304},
		{13.982, 12.332, 18.012, 12.779},
		{5.414, 17.586, 8.88, 14.12},
		{9.025, 9.742, 5.317, 5.505},
	}
	for _, seg := range segments {
		drawAASegment(dst, ox+seg[0]*scale, oy+seg[1]*scale, ox+seg[2]*scale, oy+seg[3]*scale, stroke, emblemColor)
	}
	nodes := [][3]float64{
		{11, 12, 3},
		{15, 4, 2},
		{16, 20, 2},
		{20, 13, 2},
		{4, 19, 2},
		{4, 4, 2},
	}
	for _, n := range nodes {
		drawAARing(dst, ox+n[0]*scale, oy+n[1]*scale, n[2]*scale, stroke, emblemColor)
	}
}

func resolveStatusDotColor(spec CollectionPosterSpec) color.NRGBA {
	// AutomateState hook reserved for future Automate status states without schema migration.
	_ = spec.AutomateState
	const dotAlpha = 191 // 75% opacity (0.75 * 255 = 191.25)
	if !spec.SyncEnabled {
		return color.NRGBA{R: 156, G: 163, B: 175, A: dotAlpha} // Grey (#9CA3AF)
	}
	if spec.AutoSyncLibrary {
		return color.NRGBA{R: 34, G: 197, B: 94, A: dotAlpha} // Green (#22C55E)
	}
	return color.NRGBA{R: 59, G: 130, B: 246, A: dotAlpha} // Blue (#3B82F6)
}

// RenderPosterJPEG renders a 1000x1500 high-quality JPEG poster from CollectionPosterSpec.
func RenderPosterJPEG(spec CollectionPosterSpec) ([]byte, error) {
	fonts, err := loadParsedFonts()
	if err != nil {
		return nil, err
	}
	spec.Config = normalizePosterConfig(spec.Config)
	spec.Text = truncatePosterTitle(spec.Text, posterMaxTitleRunes)

	parsedFont := fonts[spec.Config.FontFamily]
	if parsedFont == nil {
		parsedFont = fonts["montserrat"]
	}

	c1 := parseHexRGBA(spec.Config.PrimaryColor, color.NRGBA{R: 15, G: 23, B: 42, A: 255})
	c2 := parseHexRGBA(spec.Config.SecondaryColor, color.NRGBA{R: 30, G: 58, B: 95, A: 255})
	txtCol := parseHexRGBA(spec.Config.TextColor, color.NRGBA{R: 248, G: 250, B: 252, A: 255})

	canvas := image.NewRGBA(image.Rect(0, 0, posterWidth, posterHeight))

	rad := float64(spec.Config.GradientAngle) * math.Pi / 180.0
	dx := math.Cos(rad)
	dy := math.Sin(rad)
	minProj := math.Min(0, dx) + math.Min(0, dy)
	maxProj := math.Max(0, dx) + math.Max(0, dy)
	projSpan := maxProj - minProj
	if projSpan < 1e-6 {
		projSpan = 1.0
	}

	vigStrength := spec.Config.Vignette
	for y := 0; y < posterHeight; y++ {
		ny := float64(y) / float64(posterHeight-1)
		// Subtle bottom scrim for status dot & footer legibility.
		bottomScrim := 0.0
		if ny > 0.78 {
			bottomScrim = ((ny - 0.78) / 0.22) * 0.22
		}
		for x := 0; x < posterWidth; x++ {
			nx := float64(x) / float64(posterWidth-1)
			var t float64
			switch spec.Config.GradientStyle {
			case "solid":
				t = 0
			case "radial":
				rx := (nx - 0.5) / 0.65
				ry := (ny - 0.36) / 0.62
				t = math.Sqrt(rx*rx + ry*ry)
				if t > 1 {
					t = 1
				}
			default: // linear
				proj := nx*dx + ny*dy
				t = (proj - minProj) / projSpan
				if t < 0 {
					t = 0
				} else if t > 1 {
					t = 1
				}
			}

			r := lerpU8(c1.R, c2.R, t)
			g := lerpU8(c1.G, c2.G, t)
			b := lerpU8(c1.B, c2.B, t)

			// Vignette + bottom scrim darkening.
			dark := bottomScrim
			if vigStrength > 0 {
				vx := (nx - 0.5) * 2.0
				vy := (ny - 0.45) * 2.0
				dist := math.Sqrt(vx*vx+vy*vy) / 1.414
				if dist > 0.25 {
					v := math.Pow((dist-0.25)/0.75, 1.55) * vigStrength * 0.68
					dark += v
				}
			}
			if dark > 0 {
				if dark > 0.82 {
					dark = 0.82
				}
				scale := 1.0 - dark
				r = uint8(float64(r) * scale)
				g = uint8(float64(g) * scale)
				b = uint8(float64(b) * scale)
			}

			off := canvas.PixOffset(x, y)
			canvas.Pix[off+0] = r
			canvas.Pix[off+1] = g
			canvas.Pix[off+2] = b
			canvas.Pix[off+3] = 255
		}
	}

	const marginX = 90.0
	const contentW = float64(posterWidth) - 2*marginX
	showEmblem := spec.Config.ShowEmblem == nil || *spec.Config.ShowEmblem

	if showEmblem {
		emblemX := float64(posterWidth) / 2.0
		switch spec.Config.Align {
		case "left":
			emblemX = marginX + 56.0
		case "right":
			emblemX = float64(posterWidth) - marginX - 56.0
		}
		drawNexusEmblem(canvas, emblemX, 270, 118, txtCol)
	}

	face, lines, lineHeight := layoutPosterText(parsedFont, spec.Text, spec.Config, contentW, 680.0)
	if face != nil {
		defer face.Close()
		metrics := face.Metrics()
		ascent := float64(metrics.Ascent) / 64.0
		totalBlockH := float64(len(lines)-1)*lineHeight + ascent
		centerTargetY := 760.0
		if showEmblem {
			centerTargetY = 825.0
		}
		startBaselineY := centerTargetY - totalBlockH/2.0 + ascent

		shadowImg := image.NewUniform(color.NRGBA{R: 0, G: 0, B: 0, A: 115})
		textImg := image.NewUniform(txtCol)

		drawLines := func(src image.Image, ox, oy float64) {
			d := &font.Drawer{
				Dst:  canvas,
				Src:  src,
				Face: face,
			}
			for i, line := range lines {
				w := measureTextWidthPx(face, line)
				var xPos float64
				switch spec.Config.Align {
				case "left":
					xPos = marginX
				case "right":
					xPos = float64(posterWidth) - marginX - w
				default:
					xPos = (float64(posterWidth) - w) / 2.0
				}
				yPos := startBaselineY + float64(i)*lineHeight
				d.Dot = fixed.Point26_6{
					X: fixed.Int26_6(math.Round((xPos + ox) * 64)),
					Y: fixed.Int26_6(math.Round((yPos + oy) * 64)),
				}
				d.DrawString(line)
			}
		}

		drawLines(shadowImg, 0, 5)
		drawLines(textImg, 0, 0)
	}

	if spec.Config.ShowStatusDot == nil || *spec.Config.ShowStatusDot {
		dotCol := resolveStatusDotColor(spec)
		// Subtle translucent halo ring so the 75%-opacity status dot stays readable on any palette.
		drawAADisk(canvas, 64, float64(posterHeight)-64, 18.5, color.NRGBA{R: 0, G: 0, B: 0, A: 95})
		drawAADisk(canvas, 64, float64(posterHeight)-64, 15.5, dotCol)
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, canvas, &jpeg.Options{Quality: posterJPEGQuality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ExtractColorsFromImageURL downloads a poster artwork image and extracts a moody dominant + accent hex pair.
func (a *App) ExtractColorsFromImageURL(ctx context.Context, rawURL string) (string, string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", "", fmt.Errorf("invalid artwork image URL")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+pluginVersion)

	resp, err := a.httpCli.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", "", fmt.Errorf("artwork fetch HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, posterMaxExtractSize))
	if err != nil {
		return "", "", err
	}
	return extractPaletteFromImageBytes(data)
}

type colorBucket struct {
	count int
	rSum  int64
	gSum  int64
	bSum  int64
}

func rgbToSaturationAndLum(r, g, b float64) (sat, lum float64) {
	rn, gn, bn := r/255.0, g/255.0, b/255.0
	mx := math.Max(rn, math.Max(gn, bn))
	mn := math.Min(rn, math.Min(gn, bn))
	lum = 0.2126*rn + 0.7152*gn + 0.0722*bn
	if mx > 0 {
		sat = (mx - mn) / mx
	}
	return sat, lum
}

func scaleRGBForBackdrop(r, g, b, maxLum float64) (uint8, uint8, uint8) {
	_, lum := rgbToSaturationAndLum(r, g, b)
	if lum > maxLum && lum > 0 {
		f := maxLum / lum
		r *= f
		g *= f
		b *= f
	}
	// Ensure colors are not pitch-black either so gradient richness remains visible.
	if r+g+b < 42 {
		r += 16
		g += 18
		b += 24
	}
	clamp := func(v float64) uint8 {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v + 0.5)
	}
	return clamp(r), clamp(g), clamp(b)
}

func extractPaletteFromImageBytes(data []byte) (string, string, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", "", fmt.Errorf("decode artwork image: %w", err)
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return "", "", fmt.Errorf("empty artwork image")
	}

	stepX := w / 48
	if stepX < 1 {
		stepX = 1
	}
	stepY := h / 72
	if stepY < 1 {
		stepY = 1
	}

	buckets := make(map[uint16]*colorBucket)
	for y := bounds.Min.Y; y < bounds.Max.Y; y += stepY {
		for x := bounds.Min.X; x < bounds.Max.X; x += stepX {
			rr, gg, bb, aa := img.At(x, y).RGBA()
			if aa < 0x8000 {
				continue
			}
			r := uint8(rr >> 8)
			g := uint8(gg >> 8)
			b := uint8(bb >> 8)
			key := (uint16(r>>4) << 8) | (uint16(g>>4) << 4) | uint16(b>>4)
			bk := buckets[key]
			if bk == nil {
				bk = &colorBucket{}
				buckets[key] = bk
			}
			bk.count++
			bk.rSum += int64(r)
			bk.gSum += int64(g)
			bk.bSum += int64(b)
		}
	}

	if len(buckets) == 0 {
		def := defaultPosterConfig()
		return def.PrimaryColor, def.SecondaryColor, nil
	}

	type candidate struct {
		r, g, b float64
		count   int
		sat     float64
		lum     float64
	}
	var cands []candidate
	for _, bk := range buckets {
		r := float64(bk.rSum) / float64(bk.count)
		g := float64(bk.gSum) / float64(bk.count)
		b := float64(bk.bSum) / float64(bk.count)
		sat, lum := rgbToSaturationAndLum(r, g, b)
		cands = append(cands, candidate{r: r, g: g, b: b, count: bk.count, sat: sat, lum: lum})
	}

	// Pick dominant moody base color (favoring frequent non-blown-out tones).
	sort.Slice(cands, func(i, j int) bool {
		score := func(c candidate) float64 {
			w := float64(c.count) * (1.0 + c.sat*0.8)
			if c.lum > 0.85 || c.lum < 0.04 {
				w *= 0.25
			}
			return w
		}
		return score(cands[i]) > score(cands[j])
	})

	dom := cands[0]
	pr, pg, pb := scaleRGBForBackdrop(dom.r, dom.g, dom.b, 0.22)

	// Pick an accent secondary color with strong hue/luminance separation and saturation.
	bestAccent := dom
	bestScore := -1.0
	for _, c := range cands {
		dist := math.Sqrt((c.r-dom.r)*(c.r-dom.r) + (c.g-dom.g)*(c.g-dom.g) + (c.b-dom.b)*(c.b-dom.b))
		score := float64(c.count) * (0.4 + c.sat*2.2) * (0.3 + dist/255.0)
		if c.lum < 0.10 || c.lum > 0.90 {
			score *= 0.35
		}
		if score > bestScore {
			bestScore = score
			bestAccent = c
		}
	}
	sr, sg, sb := scaleRGBForBackdrop(bestAccent.r, bestAccent.g, bestAccent.b, 0.44)
	if math.Abs(float64(pr)-float64(sr))+math.Abs(float64(pg)-float64(sg))+math.Abs(float64(pb)-float64(sb)) < 45 {
		sr, sg, sb = scaleRGBForBackdrop(bestAccent.r*1.35+22, bestAccent.g*1.35+22, bestAccent.b*1.35+26, 0.48)
	}

	return fmt.Sprintf("#%02X%02X%02X", pr, pg, pb), fmt.Sprintf("#%02X%02X%02X", sr, sg, sb), nil
}

// Unused draw.Image compile check ensures draw package remains wired cleanly if needed.
var _ draw.Image = (*image.RGBA)(nil)
