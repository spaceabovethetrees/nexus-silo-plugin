package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/binary"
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
	"strconv"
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

//go:embed assets/graph-star.svg assets/graph-star.png
var embeddedBrandAssets embed.FS

const (
	posterWidth               = 1000
	posterHeight              = 1500
	posterJPEGQuality         = 92
	posterMaxTitleRunes       = 140
	posterMaxLines            = 5
	posterDefaultMinFontSize  = 48
	posterMinFontScale        = 0.50
	posterMaxFontScale        = 2.50
	posterMaxUserTemplates    = 10
	posterMasterSchemaVersion = 2
	posterMaxExtractSize      = 4 << 20 // 4 MiB cap for artwork download/blur/extraction
)

type fontRegistryEntry struct {
	Info     PosterFontInfo
	Filename string
}

var posterFontCatalog = []fontRegistryEntry{
	{Info: PosterFontInfo{ID: "bebas", Label: "Bebas Neue", Style: "Cinema Display", Category: "Cinema & Display"}, Filename: "assets/fonts/BebasNeue-Regular.ttf"},
	{Info: PosterFontInfo{ID: "anton", Label: "Anton", Style: "Impact Poster", Category: "Cinema & Display"}, Filename: "assets/fonts/Anton-Regular.ttf"},
	{Info: PosterFontInfo{ID: "oswald", Label: "Oswald", Style: "Condensed Display", Category: "Cinema & Display"}, Filename: "assets/fonts/Oswald-Bold.ttf"},
	{Info: PosterFontInfo{ID: "fjallaone", Label: "Fjalla One", Style: "Punchy Condensed", Category: "Cinema & Display"}, Filename: "assets/fonts/FjallaOne-Regular.ttf"},
	{Info: PosterFontInfo{ID: "barlow", Label: "Barlow Condensed", Style: "Editorial Condensed", Category: "Cinema & Display"}, Filename: "assets/fonts/BarlowCondensed-Bold.ttf"},
	{Info: PosterFontInfo{ID: "staatliches", Label: "Staatliches", Style: "Sharp Marquee", Category: "Cinema & Display"}, Filename: "assets/fonts/Staatliches-Regular.ttf"},
	{Info: PosterFontInfo{ID: "francoisone", Label: "Francois One", Style: "Bold Grotesque", Category: "Cinema & Display"}, Filename: "assets/fonts/FrancoisOne-Regular.ttf"},
	{Info: PosterFontInfo{ID: "squadaone", Label: "Squada One", Style: "Industrial Display", Category: "Cinema & Display"}, Filename: "assets/fonts/SquadaOne-Regular.ttf"},
	{Info: PosterFontInfo{ID: "passionone", Label: "Passion One", Style: "Heavy Headline", Category: "Cinema & Display"}, Filename: "assets/fonts/PassionOne-Bold.ttf"},
	{Info: PosterFontInfo{ID: "titanone", Label: "Titan One", Style: "Heavy Poster", Category: "Cinema & Display"}, Filename: "assets/fonts/TitanOne-Regular.ttf"},
	{Info: PosterFontInfo{ID: "lilitaone", Label: "Lilita One", Style: "Playful Heavy Display", Category: "Cinema & Display"}, Filename: "assets/fonts/LilitaOne-Regular.ttf"},
	{Info: PosterFontInfo{ID: "bungee", Label: "Bungee", Style: "Urban Blocky", Category: "Cinema & Display"}, Filename: "assets/fonts/Bungee-Regular.ttf"},
	{Info: PosterFontInfo{ID: "blackopsone", Label: "Black Ops One", Style: "Tactical Stencil", Category: "Cinema & Display"}, Filename: "assets/fonts/BlackOpsOne-Regular.ttf"},
	{Info: PosterFontInfo{ID: "russoone", Label: "Russo One", Style: "Action Technical", Category: "Cinema & Display"}, Filename: "assets/fonts/RussoOne-Regular.ttf"},
	{Info: PosterFontInfo{ID: "audiowide", Label: "Audiowide", Style: "Futuristic Sci-Fi", Category: "Cinema & Display"}, Filename: "assets/fonts/Audiowide-Regular.ttf"},
	{Info: PosterFontInfo{ID: "chakrapetch", Label: "Chakra Petch", Style: "Cyber Geometric", Category: "Cinema & Display"}, Filename: "assets/fonts/ChakraPetch-Bold.ttf"},
	{Info: PosterFontInfo{ID: "rajdhani", Label: "Rajdhani", Style: "Crisp Sci-Fi Sans", Category: "Cinema & Display"}, Filename: "assets/fonts/Rajdhani-Bold.ttf"},
	{Info: PosterFontInfo{ID: "righteous", Label: "Righteous", Style: "Retro Deco Display", Category: "Cinema & Display"}, Filename: "assets/fonts/Righteous-Regular.ttf"},
	{Info: PosterFontInfo{ID: "archivoblack", Label: "Archivo Black", Style: "Ultra Bold Grotesk", Category: "Sans-Serif"}, Filename: "assets/fonts/ArchivoBlack-Regular.ttf"},
	{Info: PosterFontInfo{ID: "montserrat", Label: "Montserrat", Style: "Geometric Sans", Category: "Sans-Serif"}, Filename: "assets/fonts/Montserrat-Bold.ttf"},
	{Info: PosterFontInfo{ID: "poppins", Label: "Poppins", Style: "Modern Sans", Category: "Sans-Serif"}, Filename: "assets/fonts/Poppins-Bold.ttf"},
	{Info: PosterFontInfo{ID: "kanit", Label: "Kanit", Style: "Modern Wide Sans", Category: "Sans-Serif"}, Filename: "assets/fonts/Kanit-Bold.ttf"},
	{Info: PosterFontInfo{ID: "lato", Label: "Lato", Style: "Humanist Sans", Category: "Sans-Serif"}, Filename: "assets/fonts/Lato-Bold.ttf"},
	{Info: PosterFontInfo{ID: "opensans", Label: "Open Sans", Style: "Clean Sans", Category: "Sans-Serif"}, Filename: "assets/fonts/OpenSans-Bold.ttf"},
	{Info: PosterFontInfo{ID: "ptsans", Label: "PT Sans", Style: "Neutral Sans", Category: "Sans-Serif"}, Filename: "assets/fonts/PT_Sans-Web-Bold.ttf"},
	{Info: PosterFontInfo{ID: "alfaslabone", Label: "Alfa Slab One", Style: "Vintage Slab Serif", Category: "Serif & Slab"}, Filename: "assets/fonts/AlfaSlabOne-Regular.ttf"},
	{Info: PosterFontInfo{ID: "abrilfatface", Label: "Abril Fatface", Style: "Dramatic Serif", Category: "Serif & Slab"}, Filename: "assets/fonts/AbrilFatface-Regular.ttf"},
	{Info: PosterFontInfo{ID: "cormorant", Label: "Cormorant", Style: "Editorial Serif", Category: "Serif & Slab"}, Filename: "assets/fonts/Cormorant-Bold.ttf"},
	{Info: PosterFontInfo{ID: "crimson", Label: "Crimson Text", Style: "Classic Serif", Category: "Serif & Slab"}, Filename: "assets/fonts/CrimsonText-Bold.ttf"},
	{Info: PosterFontInfo{ID: "ptserif", Label: "PT Serif", Style: "Prestige Book Serif", Category: "Serif & Slab"}, Filename: "assets/fonts/PT_Serif-Web-Bold.ttf"},
}

var (
	parsedFontsOnce sync.Once
	parsedFonts     map[string]*opentype.Font
	parsedFontsErr  error
)

func floatPtr(v float64) *float64 { return &v }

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
			ID:      "nexus-standard",
			Name:    "Nexus Standard",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:           "bebas",
				TextColor:            "#FFFFFF",
				Uppercase:            boolPtr(true),
				Align:                "fit",
				AutoFitLines:         boolPtr(true),
				TextScale:            1.20,
				MinFontSize:          posterDefaultMinFontSize,
				LetterSpacing:        2.0,
				AutoLineBreak:        boolPtr(true),
				BackgroundType:       "artwork",
				BlurAmount:           0.45,
				OverlayTopColor:      "#111318",
				OverlayTopOpacity:    floatPtr(1.0),
				OverlayBottomOpacity: floatPtr(0.20),
				PrimaryColor:         "#0F172A",
				SecondaryColor:       "#1E3A5F",
				GradientStyle:        "linear",
				GradientAngle:        180,
				Vignette:             0.28,
				ShowEmblem:           boolPtr(true),
				EmblemOpacity:        floatPtr(1.0),
				ShowStatusDot:        boolPtr(true),
			},
		},
		{
			ID:      "midnight-cinema",
			Name:    "Midnight Cinema",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:           "montserrat",
				TextColor:            "#F8FAFC",
				Uppercase:            boolPtr(true),
				Align:                "fit",
				AutoFitLines:         boolPtr(true),
				TextScale:            1.15,
				MinFontSize:          48,
				LetterSpacing:        1.0,
				AutoLineBreak:        boolPtr(true),
				BackgroundType:       "gradient",
				BlurAmount:           0.45,
				OverlayTopColor:      "#0F172A",
				OverlayTopOpacity:    floatPtr(1.0),
				OverlayBottomOpacity: floatPtr(0.20),
				PrimaryColor:         "#0F172A",
				SecondaryColor:       "#1E3A5F",
				GradientStyle:        "linear",
				GradientAngle:        135,
				Vignette:             0.45,
				ShowEmblem:           boolPtr(true),
				EmblemOpacity:        floatPtr(1.0),
				ShowStatusDot:        boolPtr(true),
			},
		},
		{
			ID:      "crimson-noir",
			Name:    "Crimson Noir",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:           "oswald",
				TextColor:            "#FAF5F5",
				Uppercase:            boolPtr(true),
				Align:                "fit",
				AutoFitLines:         boolPtr(true),
				TextScale:            1.20,
				MinFontSize:          48,
				LetterSpacing:        1.5,
				AutoLineBreak:        boolPtr(true),
				BackgroundType:       "artwork",
				BlurAmount:           0.50,
				OverlayTopColor:      "#18090E",
				OverlayTopOpacity:    floatPtr(1.0),
				OverlayBottomOpacity: floatPtr(0.25),
				PrimaryColor:         "#14090E",
				SecondaryColor:       "#6B1226",
				GradientStyle:        "radial",
				GradientAngle:        145,
				Vignette:             0.50,
				ShowEmblem:           boolPtr(true),
				EmblemOpacity:        floatPtr(1.0),
				ShowStatusDot:        boolPtr(true),
			},
		},
		{
			ID:      "emerald-vault",
			Name:    "Emerald Vault",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:           "barlow",
				TextColor:            "#ECFDF5",
				Uppercase:            boolPtr(true),
				Align:                "left",
				AutoFitLines:         boolPtr(false),
				TextScale:            1.20,
				MinFontSize:          48,
				LetterSpacing:        2.0,
				AutoLineBreak:        boolPtr(true),
				BackgroundType:       "gradient",
				BlurAmount:           0.45,
				OverlayTopColor:      "#071A16",
				OverlayTopOpacity:    floatPtr(1.0),
				OverlayBottomOpacity: floatPtr(0.20),
				PrimaryColor:         "#071A16",
				SecondaryColor:       "#0F4C3A",
				GradientStyle:        "linear",
				GradientAngle:        145,
				Vignette:             0.42,
				ShowEmblem:           boolPtr(true),
				EmblemOpacity:        floatPtr(1.0),
				ShowStatusDot:        boolPtr(true),
			},
		},
		{
			ID:      "amber-marquee",
			Name:    "Amber Marquee",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:           "anton",
				TextColor:            "#FEF3C7",
				Uppercase:            boolPtr(true),
				Align:                "fit",
				AutoFitLines:         boolPtr(true),
				TextScale:            1.15,
				MinFontSize:          48,
				LetterSpacing:        1.0,
				AutoLineBreak:        boolPtr(true),
				BackgroundType:       "artwork",
				BlurAmount:           0.42,
				OverlayTopColor:      "#1A1109",
				OverlayTopOpacity:    floatPtr(0.95),
				OverlayBottomOpacity: floatPtr(0.22),
				PrimaryColor:         "#1A1109",
				SecondaryColor:       "#783B12",
				GradientStyle:        "linear",
				GradientAngle:        130,
				Vignette:             0.45,
				ShowEmblem:           boolPtr(true),
				EmblemOpacity:        floatPtr(1.0),
				ShowStatusDot:        boolPtr(true),
			},
		},
		{
			ID:      "editorial-serif",
			Name:    "Editorial Serif",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:           "cormorant",
				TextColor:            "#F5EFE6",
				Uppercase:            boolPtr(false),
				Align:                "left",
				AutoFitLines:         boolPtr(false),
				TextScale:            1.15,
				MinFontSize:          46,
				LetterSpacing:        0.0,
				AutoLineBreak:        boolPtr(true),
				BackgroundType:       "artwork",
				BlurAmount:           0.52,
				OverlayTopColor:      "#161517",
				OverlayTopOpacity:    floatPtr(1.0),
				OverlayBottomOpacity: floatPtr(0.20),
				PrimaryColor:         "#161517",
				SecondaryColor:       "#312B27",
				GradientStyle:        "radial",
				GradientAngle:        135,
				Vignette:             0.48,
				ShowEmblem:           boolPtr(true),
				EmblemOpacity:        floatPtr(1.0),
				ShowStatusDot:        boolPtr(true),
			},
		},
		{
			ID:      "royal-velvet",
			Name:    "Royal Velvet",
			BuiltIn: true,
			Config: PosterConfig{
				FontFamily:           "poppins",
				TextColor:            "#F5F3FF",
				Uppercase:            boolPtr(true),
				Align:                "center",
				AutoFitLines:         boolPtr(false),
				TextScale:            1.15,
				MinFontSize:          46,
				LetterSpacing:        2.0,
				AutoLineBreak:        boolPtr(true),
				BackgroundType:       "gradient",
				BlurAmount:           0.45,
				OverlayTopColor:      "#120B24",
				OverlayTopOpacity:    floatPtr(1.0),
				OverlayBottomOpacity: floatPtr(0.20),
				PrimaryColor:         "#120B24",
				SecondaryColor:       "#4C1D95",
				GradientStyle:        "linear",
				GradientAngle:        150,
				Vignette:             0.45,
				ShowEmblem:           boolPtr(true),
				EmblemOpacity:        floatPtr(1.0),
				ShowStatusDot:        boolPtr(true),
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

func clampFloat(v, minV, maxV float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return minV
	}
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func normalizePosterConfig(cfg PosterConfig) PosterConfig {
	def := defaultPosterConfig()
	cfg.FontFamily = strings.ToLower(strings.TrimSpace(cfg.FontFamily))
	if !isValidPosterFont(cfg.FontFamily) {
		cfg.FontFamily = def.FontFamily
	}
	cfg.TextColor = normalizeHexColor(cfg.TextColor, def.TextColor)
	if cfg.Uppercase == nil {
		cfg.Uppercase = boolPtr(true)
	} else {
		cfg.Uppercase = boolPtr(*cfg.Uppercase)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Align)) {
	case "fit", "left", "center", "right":
		cfg.Align = strings.ToLower(strings.TrimSpace(cfg.Align))
	default:
		cfg.Align = def.Align
	}
	if cfg.AutoFitLines == nil {
		cfg.AutoFitLines = boolPtr(cfg.Align == "fit")
	} else {
		cfg.AutoFitLines = boolPtr(*cfg.AutoFitLines)
	}
	if cfg.TextScale <= 0 {
		cfg.TextScale = def.TextScale
	}
	cfg.TextScale = clampFloat(cfg.TextScale, posterMinFontScale, posterMaxFontScale)
	if cfg.MinFontSize <= 0 {
		cfg.MinFontSize = posterDefaultMinFontSize
	}
	if cfg.MinFontSize < 24 {
		cfg.MinFontSize = 24
	} else if cfg.MinFontSize > 110 {
		cfg.MinFontSize = 110
	}
	cfg.LetterSpacing = clampFloat(cfg.LetterSpacing, -6.0, 32.0)

	if cfg.AutoLineBreak == nil {
		cfg.AutoLineBreak = boolPtr(true)
	} else {
		cfg.AutoLineBreak = boolPtr(*cfg.AutoLineBreak)
	}

	switch strings.ToLower(strings.TrimSpace(cfg.BackgroundType)) {
	case "artwork", "gradient":
		cfg.BackgroundType = strings.ToLower(strings.TrimSpace(cfg.BackgroundType))
	default:
		cfg.BackgroundType = def.BackgroundType
	}
	cfg.ArtworkURL = normalizePosterURL(cfg.ArtworkURL)
	cfg.BlurAmount = clampFloat(cfg.BlurAmount, 0.0, 0.90)

	cfg.OverlayTopColor = normalizeHexColor(cfg.OverlayTopColor, def.OverlayTopColor)
	if cfg.OverlayTopOpacity == nil {
		cfg.OverlayTopOpacity = floatPtr(*def.OverlayTopOpacity)
	} else {
		cfg.OverlayTopOpacity = floatPtr(clampFloat(*cfg.OverlayTopOpacity, 0.0, 1.0))
	}
	if cfg.OverlayBottomOpacity == nil {
		cfg.OverlayBottomOpacity = floatPtr(*def.OverlayBottomOpacity)
	} else {
		cfg.OverlayBottomOpacity = floatPtr(clampFloat(*cfg.OverlayBottomOpacity, 0.0, 1.0))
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
	cfg.Vignette = clampFloat(cfg.Vignette, 0.0, 1.0)
	if cfg.ShowEmblem == nil {
		cfg.ShowEmblem = boolPtr(true)
	} else {
		cfg.ShowEmblem = boolPtr(*cfg.ShowEmblem)
	}
	if cfg.EmblemOpacity == nil {
		cfg.EmblemOpacity = floatPtr(1.0)
	} else {
		cfg.EmblemOpacity = floatPtr(clampFloat(*cfg.EmblemOpacity, 0.10, 1.0))
	}
	if cfg.ShowStatusDot == nil {
		cfg.ShowStatusDot = boolPtr(true)
	} else {
		cfg.ShowStatusDot = boolPtr(*cfg.ShowStatusDot)
	}
	cfg.EmojiLayers = normalizeEmojiLayers(cfg.EmojiLayers)
	return cfg
}

func normalizePosterMasterSettings(s PosterMasterSettings) PosterMasterSettings {
	if s.EnabledByDefault == nil {
		s.EnabledByDefault = boolPtr(true)
	} else {
		s.EnabledByDefault = boolPtr(*s.EnabledByDefault)
	}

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
		if len(cleaned) >= posterMaxUserTemplates {
			break
		}
	}
	s.Templates = cleaned

	// Upgrade untouched v1.3.0-beta.2 defaults seamlessly to Nexus Standard.
	if s.SchemaVersion < posterMasterSchemaVersion {
		if strings.TrimSpace(s.DefaultTemplateID) == "" || (s.DefaultTemplateID == "midnight-cinema" && len(s.Templates) == 0 && s.DefaultConfig.BackgroundType == "") {
			s.DefaultTemplateID = "nexus-standard"
			s.DefaultConfig = defaultPosterConfig()
		}
	}
	s.SchemaVersion = posterMasterSchemaVersion

	if strings.TrimSpace(s.DefaultTemplateID) == "" {
		s.DefaultTemplateID = "nexus-standard"
	}
	if _, ok := findPosterTemplate(s, s.DefaultTemplateID); !ok && s.DefaultConfig.FontFamily == "" {
		s.DefaultTemplateID = "nexus-standard"
	}
	if s.DefaultConfig.FontFamily == "" {
		if tpl, ok := findPosterTemplate(s, s.DefaultTemplateID); ok {
			s.DefaultConfig = tpl.Config
		}
	}
	s.DefaultConfig = normalizePosterConfig(s.DefaultConfig)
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
		if rule.ListID == NexusTalkListID {
			return "Nexus Talk"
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
	if rule != nil && !isPosterAutoTitleForRule(rule) {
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
	resolvedArt := cfg.ArtworkURL
	if rule != nil {
		syncEnabled = rule.Enabled
		if resolvedArt == "" && cfg.BackgroundType == "artwork" {
			resolvedArt = rule.PosterAutoArtworkURL
		}
	}

	return CollectionPosterSpec{
		Text:               truncatePosterTitle(posterText, posterMaxTitleRunes),
		Config:             normalizePosterConfig(cfg),
		ResolvedArtworkURL: normalizePosterURL(resolvedArt),
		SyncEnabled:        syncEnabled,
		AutoSyncLibrary:    autoSyncLibrary,
		AutomateState:      "",
	}
}

// ComputePosterSpecHash computes a deterministic SHA256 fingerprint for caching/deduplicating poster uploads.
func ComputePosterSpecHash(spec CollectionPosterSpec) string {
	spec.Config = normalizePosterConfig(spec.Config)
	spec.Text = truncatePosterTitle(spec.Text, posterMaxTitleRunes)
	spec.BackgroundBytes = nil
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
	windowStart := cut - 16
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

func inlineEmojiDrawSize(face font.Face) float64 {
	ascent := float64(face.Metrics().Ascent) / 64.0
	return math.Max(ascent*0.96, 16.0)
}

func measureTrackedWidth(face font.Face, text string, trackingPx float64) float64 {
	if text == "" {
		return 0
	}
	tokens := tokenizeTrackedString(text)
	if len(tokens) == 0 {
		return 0
	}
	emojiSizeFixed := fixed.Int26_6(math.Round(inlineEmojiDrawSize(face) * 64.0))
	trackFixed := fixed.Int26_6(math.Round(trackingPx * 64.0))
	var total fixed.Int26_6
	var prevToken *textToken
	for idx := range tokens {
		tok := tokens[idx]
		if idx > 0 {
			if prevToken != nil && !prevToken.IsEmoji && !tok.IsEmoji {
				total += face.Kern(prevToken.RuneVal, tok.RuneVal)
			}
			total += trackFixed
		}
		if tok.IsEmoji {
			total += emojiSizeFixed
		} else if adv, ok := face.GlyphAdvance(tok.RuneVal); ok {
			total += adv
		}
		prevToken = &tokens[idx]
	}
	return float64(total) / 64.0
}

func drawTrackedLine(dst *image.RGBA, src image.Image, face font.Face, text string, x, y, trackingPx float64, isShadow bool) {
	if text == "" {
		return
	}
	tokens := tokenizeTrackedString(text)
	if len(tokens) == 0 {
		return
	}
	atlas, _, _ := loadEmojiAtlas()
	ascent := float64(face.Metrics().Ascent) / 64.0
	emojiSize := inlineEmojiDrawSize(face)
	emojiSizeFixed := fixed.Int26_6(math.Round(emojiSize * 64.0))
	trackFixed := fixed.Int26_6(math.Round(trackingPx * 64.0))

	d := &font.Drawer{
		Dst:  dst,
		Src:  src,
		Face: face,
	}
	dotX := fixed.Int26_6(math.Round(x * 64.0))
	dotY := fixed.Int26_6(math.Round(y * 64.0))
	var prevToken *textToken
	for idx := range tokens {
		tok := tokens[idx]
		if idx > 0 {
			if prevToken != nil && !prevToken.IsEmoji && !tok.IsEmoji {
				dotX += face.Kern(prevToken.RuneVal, tok.RuneVal)
			}
			dotX += trackFixed
		}
		if tok.IsEmoji {
			cx := float64(dotX)/64.0 + emojiSize*0.5
			cy := y - ascent*0.44
			if emImg := atlas[tok.EmojiSlug]; emImg != nil {
				if isShadow {
					compositePremulEmoji(dst, emImg, cx, cy, emojiSize, emojiSize, 0.0, 0.42)
				} else {
					compositePremulEmoji(dst, emImg, cx, cy, emojiSize, emojiSize, 0.0, 0.0)
				}
			}
			dotX += emojiSizeFixed
		} else {
			d.Dot = fixed.Point26_6{X: dotX, Y: dotY}
			d.DrawString(string(tok.RuneVal))
			if adv, ok := face.GlyphAdvance(tok.RuneVal); ok {
				dotX += adv
			}
		}
		prevToken = &tokens[idx]
	}
}

// wrapPosterWords wraps strictly on whitespace boundaries and never splits or hyphenates words.
func wrapPosterWords(face font.Face, text string, maxWidth, trackingPx float64, maxLines int, autoBreak, balanceTwoLine bool) ([]string, bool) {
	if !autoBreak {
		rawLines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
		out := make([]string, 0, len(rawLines))
		allFit := true
		for _, ln := range rawLines {
			t := strings.Join(strings.Fields(ln), " ")
			if t == "" {
				continue
			}
			if measureTrackedWidth(face, t, trackingPx) > maxWidth {
				allFit = false
			}
			out = append(out, t)
		}
		if len(out) == 0 {
			out = []string{"NEXUS"}
		}
		return out, allFit && len(out) <= maxLines
	}

	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{"NEXUS"}, true
	}

	joined := strings.Join(words, " ")
	if measureTrackedWidth(face, joined, trackingPx) <= maxWidth {
		return []string{joined}, true
	}

	var lines []string
	cur := ""
	for _, w := range words {
		if measureTrackedWidth(face, w, trackingPx) > maxWidth {
			return nil, false
		}
		if cur == "" {
			cur = w
			continue
		}
		cand := cur + " " + w
		if measureTrackedWidth(face, cand, trackingPx) <= maxWidth {
			cur = cand
		} else {
			lines = append(lines, cur)
			cur = w
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}

	if balanceTwoLine && len(lines) == 2 && len(words) >= 3 {
		bestIdx := -1
		bestDiff := math.MaxFloat64
		for split := 1; split < len(words); split++ {
			l1 := strings.Join(words[:split], " ")
			l2 := strings.Join(words[split:], " ")
			w1 := measureTrackedWidth(face, l1, trackingPx)
			w2 := measureTrackedWidth(face, l2, trackingPx)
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

	return lines, len(lines) <= maxLines
}

// truncateOverflowLinesAtMinSize truncates strictly on word boundaries at minFontSize when maxLines is hit.
// Only if a single unbroken word alone exceeds maxWidth at minFontSize does it trim characters before "...".
func truncateOverflowLinesAtMinSize(face font.Face, text string, maxWidth, trackingPx float64, maxLines int) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{"NEXUS"}
	}

	trimWordWithEllipsis := func(w string) string {
		runes := []rune(w)
		for len(runes) > 1 && measureTrackedWidth(face, string(runes)+"...", trackingPx) > maxWidth {
			runes = runes[:len(runes)-1]
		}
		return strings.TrimSpace(string(runes)) + "..."
	}

	var lines []string
	cur := ""
	overflowed := false
	for idx, w := range words {
		if measureTrackedWidth(face, w, trackingPx) > maxWidth {
			if cur != "" {
				lines = append(lines, cur)
				cur = ""
				if len(lines) >= maxLines {
					overflowed = true
					break
				}
			}
			lines = append(lines, trimWordWithEllipsis(w))
			if len(lines) >= maxLines {
				if idx < len(words)-1 {
					overflowed = true
				}
				break
			}
			continue
		}
		cand := w
		if cur != "" {
			cand = cur + " " + w
		}
		if measureTrackedWidth(face, cand, trackingPx) <= maxWidth {
			cur = cand
			continue
		}
		lines = append(lines, cur)
		cur = w
		if len(lines) >= maxLines {
			overflowed = true
			break
		}
	}
	if !overflowed && cur != "" && len(lines) < maxLines {
		lines = append(lines, cur)
	} else if !overflowed && cur != "" && len(lines) >= maxLines {
		overflowed = true
	}

	if len(lines) > maxLines {
		lines = lines[:maxLines]
		overflowed = true
	}
	if len(lines) == 0 {
		return []string{"NEXUS"}
	}
	if overflowed {
		lastIdx := len(lines) - 1
		lastWords := strings.Fields(lines[lastIdx])
		for len(lastWords) > 1 && measureTrackedWidth(face, strings.Join(lastWords, " ")+"...", trackingPx) > maxWidth {
			lastWords = lastWords[:len(lastWords)-1]
		}
		if len(lastWords) > 0 && measureTrackedWidth(face, strings.Join(lastWords, " ")+"...", trackingPx) <= maxWidth {
			lines[lastIdx] = strings.Join(lastWords, " ") + "..."
		} else {
			lines[lastIdx] = trimWordWithEllipsis(lines[lastIdx])
		}
	}
	return lines
}

type renderedPosterLine struct {
	Text       string
	Face       font.Face
	FontSize   float64
	Width      float64
	Ascent     float64
	LineHeight float64
}

func closeRenderedLines(lines []renderedPosterLine) {
	for i := range lines {
		if lines[i].Face != nil {
			_ = lines[i].Face.Close()
			lines[i].Face = nil
		}
	}
}

func newPosterFace(parsed *opentype.Font, sz float64) (font.Face, error) {
	return opentype.NewFace(parsed, &opentype.FaceOptions{
		Size:    sz,
		DPI:     72,
		Hinting: font.HintingFull,
	})
}

func layoutPosterLines(parsed *opentype.Font, rawText string, cfg PosterConfig, maxWidth, maxHeight float64) []renderedPosterLine {
	text := strings.TrimSpace(rawText)
	if cfg.Uppercase == nil || *cfg.Uppercase {
		text = strings.ToUpper(text)
	}
	autoBreak := cfg.AutoLineBreak == nil || *cfg.AutoLineBreak
	minSz := float64(cfg.MinFontSize)
	if minSz < 24 {
		minSz = 24
	}
	tracking := cfg.LetterSpacing
	dynamicFit := cfg.Align == "fit" || (cfg.AutoFitLines != nil && *cfg.AutoFitLines)

	if dynamicFit {
		// Step 1: pick a natural editorial word grouping without splitting words.
		wrapRefSize := clampFloat(158.0*cfg.TextScale, minSz, 235.0)
		var lines []string
		found := false
		for sz := wrapRefSize; sz >= minSz; sz -= 6.0 {
			f, err := newPosterFace(parsed, sz)
			if err != nil {
				continue
			}
			candLines, ok := wrapPosterWords(f, text, maxWidth, tracking, posterMaxLines, autoBreak, false)
			_ = f.Close()
			if ok {
				lines = candLines
				found = true
				break
			}
		}
		if !found {
			minFace, err := newPosterFace(parsed, minSz)
			if err == nil {
				lines = truncateOverflowLinesAtMinSize(minFace, text, maxWidth, tracking, posterMaxLines)
				_ = minFace.Close()
			}
		}
		if len(lines) == 0 {
			lines = []string{"NEXUS"}
		}

		// Step 2: independently size each line so it spans cleanly across contentW.
		maxLineCeiling := clampFloat(240.0*cfg.TextScale, minSz, 340.0)
		sizes := make([]float64, len(lines))
		for i, ln := range lines {
			lo, hi := minSz, maxLineCeiling
			best := minSz
			for iter := 0; iter < 16; iter++ {
				mid := 0.5 * (lo + hi)
				f, err := newPosterFace(parsed, mid)
				if err != nil {
					hi = mid
					continue
				}
				w := measureTrackedWidth(f, ln, tracking)
				_ = f.Close()
				if w <= maxWidth {
					best = mid
					lo = mid
				} else {
					hi = mid
				}
			}
			sizes[i] = best
		}

		// Step 3: ensure vertical stack stays comfortably inside upper poster safe region.
		calcHeight := func(szList []float64) float64 {
			h := 0.0
			for i, sz := range szList {
				factor := 1.06
				if i == len(szList)-1 {
					factor = 0.92
				}
				h += sz * factor
			}
			return h
		}
		if totalH := calcHeight(sizes); totalH > maxHeight && totalH > 0 {
			ratio := maxHeight / totalH
			for i := range sizes {
				sizes[i] = math.Max(minSz, sizes[i]*ratio)
			}
		}

		out := make([]renderedPosterLine, 0, len(lines))
		for i, ln := range lines {
			f, err := newPosterFace(parsed, sizes[i])
			if err != nil {
				continue
			}
			m := f.Metrics()
			ascent := float64(m.Ascent) / 64.0
			out = append(out, renderedPosterLine{
				Text:       ln,
				Face:       f,
				FontSize:   sizes[i],
				Width:      measureTrackedWidth(f, ln, tracking),
				Ascent:     ascent,
				LineHeight: sizes[i] * 1.08,
			})
		}
		return out
	}

	// Uniform font-size layout ("left", "center", "right").
	startSize := clampFloat(152.0*cfg.TextScale, minSz, 280.0)
	balance := cfg.Align == "center"
	for sz := startSize; sz >= minSz; sz -= 4.0 {
		face, err := newPosterFace(parsed, sz)
		if err != nil {
			continue
		}
		lines, ok := wrapPosterWords(face, text, maxWidth, tracking, posterMaxLines, autoBreak, balance)
		lineHeight := sz * 1.15
		if ok && float64(len(lines))*lineHeight <= maxHeight {
			m := face.Metrics()
			ascent := float64(m.Ascent) / 64.0
			out := make([]renderedPosterLine, len(lines))
			for i, ln := range lines {
				fLine := face
				if i > 0 {
					fLine, _ = newPosterFace(parsed, sz)
				}
				out[i] = renderedPosterLine{
					Text:       ln,
					Face:       fLine,
					FontSize:   sz,
					Width:      measureTrackedWidth(face, ln, tracking),
					Ascent:     ascent,
					LineHeight: lineHeight,
				}
			}
			return out
		}
		_ = face.Close()
	}

	face, err := newPosterFace(parsed, minSz)
	if err != nil {
		return nil
	}
	lines := truncateOverflowLinesAtMinSize(face, text, maxWidth, tracking, posterMaxLines)
	m := face.Metrics()
	ascent := float64(m.Ascent) / 64.0
	lineHeight := minSz * 1.15
	out := make([]renderedPosterLine, len(lines))
	for i, ln := range lines {
		fLine := face
		if i > 0 {
			fLine, _ = newPosterFace(parsed, minSz)
		}
		out[i] = renderedPosterLine{
			Text:       ln,
			Face:       fLine,
			FontSize:   minSz,
			Width:      measureTrackedWidth(face, ln, tracking),
			Ascent:     ascent,
			LineHeight: lineHeight,
		}
	}
	return out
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
	if dst == nil || alpha <= 0 {
		return
	}
	b := dst.Bounds()
	if x < b.Min.X || y < b.Min.Y || x >= b.Max.X || y >= b.Max.Y {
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

func drawNexusEmblem(dst *image.RGBA, centerX, centerY, size, opacity float64) {
	opacity = clampFloat(opacity, 0.10, 1.0)
	scale := size / 24.0
	ox := centerX - 12.0*scale
	oy := centerY - 12.0*scale
	stroke := math.Max(3.6, 1.85*scale)

	segments := [][4]float64{
		{12.342, 9.316, 14.106, 5.789},
		{12.59, 14.545, 14.94, 18.304},
		{13.982, 12.332, 18.012, 12.779},
		{5.414, 17.586, 8.88, 14.12},
		{9.025, 9.742, 5.317, 5.505},
	}
	nodes := [][3]float64{
		{11, 12, 3},
		{15, 4, 2},
		{16, 20, 2},
		{20, 13, 2},
		{4, 19, 2},
		{4, 4, 2},
	}

	shadowCol := color.NRGBA{R: 0, G: 0, B: 0, A: uint8(math.Round(105.0 * opacity))}
	for _, seg := range segments {
		drawAASegment(dst, ox+seg[0]*scale, oy+seg[1]*scale+3.5, ox+seg[2]*scale, oy+seg[3]*scale+3.5, stroke+1.5, shadowCol)
	}
	for _, n := range nodes {
		drawAARing(dst, ox+n[0]*scale, oy+n[1]*scale+3.5, n[2]*scale, stroke+1.5, shadowCol)
	}

	emblemColor := color.NRGBA{R: 255, G: 255, B: 255, A: uint8(math.Round(255.0 * opacity))}
	for _, seg := range segments {
		drawAASegment(dst, ox+seg[0]*scale, oy+seg[1]*scale, ox+seg[2]*scale, oy+seg[3]*scale, stroke, emblemColor)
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

// renderBlurredArtworkBase decodes an artwork image, center-crops it to 2:3,
// renders crisp 1000x1500 artwork when blurAmount <= 0, or runs a 3-pass separable box blur at 250x375 and bilinearly scales to 1000x1500.
func renderBlurredArtworkBase(data []byte, blurAmount float64) (*image.RGBA, bool) {
	srcImg, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	sb := srcImg.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw < 8 || sh < 8 {
		return nil, false
	}

	const workW, workH = 250, 375
	targetRatio := float64(posterWidth) / float64(posterHeight)
	srcRatio := float64(sw) / float64(sh)

	var cropX, cropY, cropW, cropH float64
	if srcRatio > targetRatio {
		cropH = float64(sh)
		cropW = cropH * targetRatio
		cropX = float64(sb.Min.X) + (float64(sw)-cropW)*0.5
		cropY = float64(sb.Min.Y)
	} else {
		cropW = float64(sw)
		cropH = cropW / targetRatio
		cropX = float64(sb.Min.X)
		cropY = float64(sb.Min.Y) + (float64(sh)-cropH)*0.5
	}

	blurAmount = clampFloat(blurAmount, 0.0, 0.90)
	if blurAmount <= 0 {
		canvas := image.NewRGBA(image.Rect(0, 0, posterWidth, posterHeight))
		for y := 0; y < posterHeight; y++ {
			syf := cropY + (float64(y)+0.5)*cropH/float64(posterHeight) - 0.5
			y0 := int(math.Floor(syf))
			wy := syf - float64(y0)
			if y0 < sb.Min.Y {
				y0 = sb.Min.Y
				wy = 0
			} else if y0 >= sb.Max.Y-1 {
				y0 = sb.Max.Y - 1
				wy = 0
			}
			y1 := y0 + 1
			if y1 >= sb.Max.Y {
				y1 = sb.Max.Y - 1
			}
			for x := 0; x < posterWidth; x++ {
				sxf := cropX + (float64(x)+0.5)*cropW/float64(posterWidth) - 0.5
				x0 := int(math.Floor(sxf))
				wx := sxf - float64(x0)
				if x0 < sb.Min.X {
					x0 = sb.Min.X
					wx = 0
				} else if x0 >= sb.Max.X-1 {
					x0 = sb.Max.X - 1
					wx = 0
				}
				x1 := x0 + 1
				if x1 >= sb.Max.X {
					x1 = sb.Max.X - 1
				}

				r00, g00, b00, _ := srcImg.At(x0, y0).RGBA()
				r10, g10, b10, _ := srcImg.At(x1, y0).RGBA()
				r01, g01, b01, _ := srcImg.At(x0, y1).RGBA()
				r11, g11, b11, _ := srcImg.At(x1, y1).RGBA()

				w00 := (1 - wx) * (1 - wy)
				w10 := wx * (1 - wy)
				w01 := (1 - wx) * wy
				w11 := wx * wy

				r := float64(r00>>8)*w00 + float64(r10>>8)*w10 + float64(r01>>8)*w01 + float64(r11>>8)*w11
				g := float64(g00>>8)*w00 + float64(g10>>8)*w10 + float64(g01>>8)*w01 + float64(g11>>8)*w11
				b := float64(b00>>8)*w00 + float64(b10>>8)*w10 + float64(b01>>8)*w01 + float64(b11>>8)*w11

				off := canvas.PixOffset(x, y)
				canvas.Pix[off+0] = uint8(clampFloat(r, 0, 255) + 0.5)
				canvas.Pix[off+1] = uint8(clampFloat(g, 0, 255) + 0.5)
				canvas.Pix[off+2] = uint8(clampFloat(b, 0, 255) + 0.5)
				canvas.Pix[off+3] = 255
			}
		}
		return canvas, true
	}

	buf := make([]float64, workW*workH*3)
	for wy := 0; wy < workH; wy++ {
		sy := int(math.Floor(cropY + (float64(wy)+0.5)*cropH/float64(workH)))
		if sy < sb.Min.Y {
			sy = sb.Min.Y
		} else if sy >= sb.Max.Y {
			sy = sb.Max.Y - 1
		}
		for wx := 0; wx < workW; wx++ {
			sx := int(math.Floor(cropX + (float64(wx)+0.5)*cropW/float64(workW)))
			if sx < sb.Min.X {
				sx = sb.Min.X
			} else if sx >= sb.Max.X {
				sx = sb.Max.X - 1
			}
			r, g, b, _ := srcImg.At(sx, sy).RGBA()
			idx := (wy*workW + wx) * 3
			buf[idx+0] = float64(r >> 8)
			buf[idx+1] = float64(g >> 8)
			buf[idx+2] = float64(b >> 8)
		}
	}

	var radius int
	if blurAmount >= 0.10 {
		radius = int(math.Round(3.0 + ((blurAmount-0.10)/0.80)*34.0))
	} else {
		radius = 1 + int(math.Round(blurAmount*20.0))
	}
	if radius < 1 {
		radius = 1
	}
	tmp := make([]float64, len(buf))
	boxBlurPass := func() {
		win := float64(2*radius + 1)
		// Horizontal pass
		for y := 0; y < workH; y++ {
			rowOff := y * workW * 3
			var sr, sg, sbSum float64
			for dx := -radius; dx <= radius; dx++ {
				cx := dx
				if cx < 0 {
					cx = 0
				} else if cx >= workW {
					cx = workW - 1
				}
				p := rowOff + cx*3
				sr += buf[p+0]
				sg += buf[p+1]
				sbSum += buf[p+2]
			}
			for x := 0; x < workW; x++ {
				outP := rowOff + x*3
				tmp[outP+0] = sr / win
				tmp[outP+1] = sg / win
				tmp[outP+2] = sbSum / win

				lx := x - radius
				if lx < 0 {
					lx = 0
				}
				rx := x + radius + 1
				if rx >= workW {
					rx = workW - 1
				}
				lp := rowOff + lx*3
				rp := rowOff + rx*3
				sr += buf[rp+0] - buf[lp+0]
				sg += buf[rp+1] - buf[lp+1]
				sbSum += buf[rp+2] - buf[lp+2]
			}
		}
		// Vertical pass
		for x := 0; x < workW; x++ {
			var sr, sg, sbSum float64
			for dy := -radius; dy <= radius; dy++ {
				cy := dy
				if cy < 0 {
					cy = 0
				} else if cy >= workH {
					cy = workH - 1
				}
				p := (cy*workW + x) * 3
				sr += tmp[p+0]
				sg += tmp[p+1]
				sbSum += tmp[p+2]
			}
			for y := 0; y < workH; y++ {
				outP := (y*workW + x) * 3
				buf[outP+0] = sr / win
				buf[outP+1] = sg / win
				buf[outP+2] = sbSum / win

				ty := y - radius
				if ty < 0 {
					ty = 0
				}
				by := y + radius + 1
				if by >= workH {
					by = workH - 1
				}
				tp := (ty*workW + x) * 3
				bp := (by*workW + x) * 3
				sr += tmp[bp+0] - tmp[tp+0]
				sg += tmp[bp+1] - tmp[tp+1]
				sbSum += tmp[bp+2] - tmp[tp+2]
			}
		}
	}
	for pass := 0; pass < 3; pass++ {
		boxBlurPass()
	}

	canvas := image.NewRGBA(image.Rect(0, 0, posterWidth, posterHeight))
	scaleX := float64(workW-1) / float64(posterWidth-1)
	scaleY := float64(workH-1) / float64(posterHeight-1)
	for y := 0; y < posterHeight; y++ {
		fy := float64(y) * scaleY
		y0 := int(fy)
		y1 := y0 + 1
		if y1 >= workH {
			y1 = workH - 1
		}
		wy := fy - float64(y0)
		for x := 0; x < posterWidth; x++ {
			fx := float64(x) * scaleX
			x0 := int(fx)
			x1 := x0 + 1
			if x1 >= workW {
				x1 = workW - 1
			}
			wx := fx - float64(x0)

			p00 := (y0*workW + x0) * 3
			p10 := (y0*workW + x1) * 3
			p01 := (y1*workW + x0) * 3
			p11 := (y1*workW + x1) * 3

			w00 := (1 - wx) * (1 - wy)
			w10 := wx * (1 - wy)
			w01 := (1 - wx) * wy
			w11 := wx * wy

			r := buf[p00+0]*w00 + buf[p10+0]*w10 + buf[p01+0]*w01 + buf[p11+0]*w11
			g := buf[p00+1]*w00 + buf[p10+1]*w10 + buf[p01+1]*w01 + buf[p11+1]*w11
			b := buf[p00+2]*w00 + buf[p10+2]*w10 + buf[p01+2]*w01 + buf[p11+2]*w11

			off := canvas.PixOffset(x, y)
			canvas.Pix[off+0] = uint8(clampFloat(r, 0, 255) + 0.5)
			canvas.Pix[off+1] = uint8(clampFloat(g, 0, 255) + 0.5)
			canvas.Pix[off+2] = uint8(clampFloat(b, 0, 255) + 0.5)
			canvas.Pix[off+3] = 255
		}
	}
	return canvas, true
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
		parsedFont = fonts["bebas"]
	}

	c1 := parseHexRGBA(spec.Config.PrimaryColor, color.NRGBA{R: 15, G: 23, B: 42, A: 255})
	c2 := parseHexRGBA(spec.Config.SecondaryColor, color.NRGBA{R: 30, G: 58, B: 95, A: 255})
	overlayCol := parseHexRGBA(spec.Config.OverlayTopColor, color.NRGBA{R: 17, G: 19, B: 24, A: 255})
	txtCol := parseHexRGBA(spec.Config.TextColor, color.NRGBA{R: 255, G: 255, B: 255, A: 255})

	var canvas *image.RGBA
	hasBlurredArt := false
	if spec.Config.BackgroundType == "artwork" && len(spec.BackgroundBytes) > 0 {
		if artCanvas, ok := renderBlurredArtworkBase(spec.BackgroundBytes, spec.Config.BlurAmount); ok {
			canvas = artCanvas
			hasBlurredArt = true
		}
	}
	if canvas == nil {
		canvas = image.NewRGBA(image.Rect(0, 0, posterWidth, posterHeight))
		rad := float64(spec.Config.GradientAngle) * math.Pi / 180.0
		dx := math.Cos(rad)
		dy := math.Sin(rad)
		minProj := math.Min(0, dx) + math.Min(0, dy)
		maxProj := math.Max(0, dx) + math.Max(0, dy)
		projSpan := maxProj - minProj
		if projSpan < 1e-6 {
			projSpan = 1.0
		}
		for y := 0; y < posterHeight; y++ {
			ny := float64(y) / float64(posterHeight-1)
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
				default:
					proj := nx*dx + ny*dy
					t = clampFloat((proj-minProj)/projSpan, 0, 1)
				}
				off := canvas.PixOffset(x, y)
				canvas.Pix[off+0] = lerpU8(c1.R, c2.R, t)
				canvas.Pix[off+1] = lerpU8(c1.G, c2.G, t)
				canvas.Pix[off+2] = lerpU8(c1.B, c2.B, t)
				canvas.Pix[off+3] = 255
			}
		}
	}

	topOp := 1.0
	if spec.Config.OverlayTopOpacity != nil {
		topOp = *spec.Config.OverlayTopOpacity
	}
	botOp := 0.20
	if spec.Config.OverlayBottomOpacity != nil {
		botOp = *spec.Config.OverlayBottomOpacity
	}
	vigStrength := spec.Config.Vignette

	// Apply vertical dark grey gradient overlay (strongest on blurred artwork or when enabled) + radial vignette.
	for y := 0; y < posterHeight; y++ {
		ny := float64(y) / float64(posterHeight-1)
		gradAlpha := 0.0
		if hasBlurredArt {
			// Smooth vertical easing so top typography sits cleanly on 100% dark scrim while poster art emerges below.
			eased := math.Pow(ny, 0.85)
			gradAlpha = topOp + (botOp-topOp)*eased
		} else if ny > 0.78 {
			gradAlpha = ((ny - 0.78) / 0.22) * 0.20
		}

		for x := 0; x < posterWidth; x++ {
			off := canvas.PixOffset(x, y)
			r := float64(canvas.Pix[off+0])
			g := float64(canvas.Pix[off+1])
			b := float64(canvas.Pix[off+2])

			if gradAlpha > 0 {
				inv := 1.0 - gradAlpha
				r = r*inv + float64(overlayCol.R)*gradAlpha
				g = g*inv + float64(overlayCol.G)*gradAlpha
				b = b*inv + float64(overlayCol.B)*gradAlpha
			}

			if vigStrength > 0 {
				nx := float64(x) / float64(posterWidth-1)
				vx := (nx - 0.5) * 2.0
				vy := (ny - 0.45) * 2.0
				dist := math.Sqrt(vx*vx+vy*vy) / 1.414
				if dist > 0.25 {
					v := math.Pow((dist-0.25)/0.75, 1.55) * vigStrength * 0.62
					if v > 0.82 {
						v = 0.82
					}
					scale := 1.0 - v
					r *= scale
					g *= scale
					b *= scale
				}
			}

			canvas.Pix[off+0] = uint8(clampFloat(r, 0, 255) + 0.5)
			canvas.Pix[off+1] = uint8(clampFloat(g, 0, 255) + 0.5)
			canvas.Pix[off+2] = uint8(clampFloat(b, 0, 255) + 0.5)
			canvas.Pix[off+3] = 255
		}
	}

	// Strict Layer 3: Emojis rendered BELOW title typography.
	for _, layer := range spec.Config.EmojiLayers {
		if layer.AboveText != nil && !*layer.AboveText {
			renderEmojiLayerToCanvas(canvas, layer)
		}
	}

	const marginX = 68.0
	const contentW = float64(posterWidth) - 2*marginX
	const topPad = 76.0
	const maxTextH = 1080.0

	lines := layoutPosterLines(parsedFont, spec.Text, spec.Config, contentW, maxTextH)
	defer closeRenderedLines(lines)

	// Strict Layer 4: Title typography & full-color inline Twemoji rendering.
	if len(lines) > 0 {
		shadowImg := image.NewUniform(color.NRGBA{R: 0, G: 0, B: 0, A: 135})
		textImg := image.NewUniform(txtCol)

		// Center vertically ONLY when explicit center alignment without dynamic fit, otherwise anchor top-left!
		isCenteredBlock := spec.Config.Align == "center" && !(spec.Config.AutoFitLines != nil && *spec.Config.AutoFitLines)
		startY := topPad
		if isCenteredBlock {
			totalBlockH := 0.0
			for i, ln := range lines {
				if i == len(lines)-1 {
					totalBlockH += ln.Ascent
				} else {
					totalBlockH += ln.LineHeight
				}
			}
			startY = math.Max(topPad, (float64(posterHeight)-totalBlockH)*0.44)
		}

		curTop := startY
		for _, ln := range lines {
			var xPos float64
			switch spec.Config.Align {
			case "center":
				xPos = (float64(posterWidth) - ln.Width) / 2.0
			case "right":
				xPos = float64(posterWidth) - marginX - ln.Width
			default: // "fit" and "left" anchor at top-left
				xPos = marginX
			}
			yBaseline := curTop + ln.Ascent
			drawTrackedLine(canvas, shadowImg, ln.Face, ln.Text, xPos, yBaseline+5, spec.Config.LetterSpacing, true)
			drawTrackedLine(canvas, textImg, ln.Face, ln.Text, xPos, yBaseline, spec.Config.LetterSpacing, false)
			curTop += ln.LineHeight
		}
	}

	// Strict Layer 5: Emojis rendered ABOVE title typography.
	for _, layer := range spec.Config.EmojiLayers {
		if layer.AboveText == nil || *layer.AboveText {
			renderEmojiLayerToCanvas(canvas, layer)
		}
	}

	// Strict Layer 6 (Absolute Top-Most): Bottom-left Status Dot (75% opacity, 5x size) & Bottom-right Nexus Emblem (20% smaller, increased padding, 10%-100% white opacity).
	if spec.Config.ShowStatusDot == nil || *spec.Config.ShowStatusDot {
		dotCol := resolveStatusDotColor(spec)
		drawAADisk(canvas, 86, float64(posterHeight)-86, 35.0, color.NRGBA{R: 0, G: 0, B: 0, A: 95})
		drawAADisk(canvas, 86, float64(posterHeight)-86, 30.0, dotCol)
	}

	if spec.Config.ShowEmblem == nil || *spec.Config.ShowEmblem {
		emOp := 1.0
		if spec.Config.EmblemOpacity != nil {
			emOp = *spec.Config.EmblemOpacity
		}
		drawNexusEmblem(canvas, float64(posterWidth)-124, float64(posterHeight)-124, 172, emOp)
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, canvas, &jpeg.Options{Quality: posterJPEGQuality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (a *App) fetchCachedArtworkBytes(ctx context.Context, rawURL string) ([]byte, error) {
	u := normalizePosterURL(rawURL)
	if u == "" {
		return nil, fmt.Errorf("empty artwork url")
	}

	a.artworkImgMu.Lock()
	if b, ok := a.artworkImgCache[u]; ok && len(b) > 0 {
		a.artworkImgMu.Unlock()
		return b, nil
	}
	a.artworkImgMu.Unlock()

	parsed, err := url.Parse(u)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("invalid artwork image URL")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+pluginVersion)

	resp, err := a.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("artwork fetch HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, posterMaxExtractSize))
	if err != nil {
		return nil, err
	}

	const artworkImgMaxCache = 200
	a.artworkImgMu.Lock()
	if a.artworkImgCache == nil {
		a.artworkImgCache = make(map[string][]byte)
	}
	if _, exists := a.artworkImgCache[u]; !exists {
		for len(a.artworkImgCache) >= artworkImgMaxCache && len(a.artworkImgOrder) > 0 {
			oldest := a.artworkImgOrder[0]
			a.artworkImgOrder = a.artworkImgOrder[1:]
			delete(a.artworkImgCache, oldest)
		}
		for len(a.artworkImgCache) >= artworkImgMaxCache {
			for k := range a.artworkImgCache {
				delete(a.artworkImgCache, k)
				break
			}
		}
		a.artworkImgOrder = append(a.artworkImgOrder, u)
	}
	a.artworkImgCache[u] = data
	a.artworkImgMu.Unlock()

	return data, nil
}

func cryptoRandIntn(n int) int {
	if n <= 1 {
		return 0
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return int(binary.LittleEndian.Uint64(b[:]) % uint64(n))
	}
	return 0
}

// collectListArtworkURLs collects poster URLs for a list (prioritizing matched Silo items and TMDB textless posters strictly ahead of text-bearing fallbacks when configured).
func (a *App) collectListArtworkURLs(ctx context.Context, listID int, meta MDBListMeta, hasMeta bool, colID string, shuffle bool) []string {
	if !hasMeta {
		meta = MDBListMeta{ID: listID}
	}
	var urls []string
	seenURL := make(map[string]bool)
	addURL := func(raw string) {
		u := normalizePosterURL(raw)
		if u == "" || seenURL[u] {
			return
		}
		seenURL[u] = true
		urls = append(urls, u)
	}

	if listID == NexusTalkListID {
		a.mu.RLock()
		items := append([]NexusTalkItem(nil), a.state.NexusTalk.Items...)
		cachedLists := append([]MDBListMeta(nil), a.state.CachedLists...)
		a.mu.RUnlock()
		for _, it := range items {
			addURL(it.PosterURL)
		}
		if a.tmdbAPIKey() != "" && len(items) > 0 {
			var entries []mdblistEntry
			for i := 0; i < len(items) && i < 16; i++ {
				if items[i].TMDBID > 0 {
					entries = append(entries, mdblistEntry{TMDBID: items[i].TMDBID, MediaType: "movie"})
				}
			}
			if len(entries) > 0 {
				tMap := a.resolveBatchTMDBTextlessPosters(ctx, entries, 16)
				for _, entry := range entries {
					if tu := tMap["movie:"+strconv.Itoa(entry.TMDBID)]; tu != "" {
						addURL(tu)
					}
				}
			}
		}
		if len(urls) == 0 {
			for _, cl := range cachedLists {
				for _, p := range cl.PreviewPosters {
					addURL(p)
				}
			}
		}
		if shuffle && len(urls) > 1 {
			shuffleStringSlice(urls)
		}
		return urls
	}

	if listID == 0 {
		a.mu.RLock()
		cachedLists := append([]MDBListMeta(nil), a.state.CachedLists...)
		hasMDBKey := strings.TrimSpace(a.state.MDBListAPIKey) != ""
		a.mu.RUnlock()

		var fallbackPosters []string
		for _, cl := range cachedLists {
			fallbackPosters = append(fallbackPosters, cl.PreviewPosters...)
		}

		if a.tmdbAPIKey() != "" {
			var masterEntries []mdblistEntry
			if hasMDBKey && len(cachedLists) > 0 {
				sampled := 0
				listsToTry := append([]MDBListMeta(nil), cachedLists...)
				if shuffle && len(listsToTry) > 1 {
					for i := len(listsToTry) - 1; i > 0; i-- {
						j := cryptoRandIntn(i + 1)
						listsToTry[i], listsToTry[j] = listsToTry[j], listsToTry[i]
					}
				}
				for _, cl := range listsToTry {
					if sampled >= 2 {
						break
					}
					if items, _, err := a.fetchMDBListItemsForMeta(ctx, cl, 20); err == nil && len(items) > 0 {
						masterEntries = append(masterEntries, items...)
						sampled++
					}
				}
			}
			curated := a.fetchTMDBCuratedEntriesForMaster(ctx, shuffle)
			masterEntries = append(masterEntries, curated...)

			if shuffle && len(masterEntries) > 1 {
				for i := len(masterEntries) - 1; i > 0; i-- {
					j := cryptoRandIntn(i + 1)
					masterEntries[i], masterEntries[j] = masterEntries[j], masterEntries[i]
				}
			}

			if len(masterEntries) > 0 {
				textlessMap := a.resolveBatchTMDBTextlessPosters(ctx, masterEntries, 36)
				for _, entry := range masterEntries {
					mt, tid := entryTMDBKey(entry)
					if tid > 0 {
						if tu := textlessMap[mt+":"+strconv.Itoa(tid)]; tu != "" {
							addURL(tu)
						}
					}
				}
			}
		}

		if shuffle && len(fallbackPosters) > 1 {
			shuffleStringSlice(fallbackPosters)
		}
		for _, p := range fallbackPosters {
			addURL(p)
		}
		if shuffle && a.tmdbAPIKey() == "" && len(urls) > 1 {
			shuffleStringSlice(urls)
		}
		return urls
	}

	entries, cachedPosters, _ := a.fetchMDBListItemsForMeta(ctx, meta, 200)
	var orderedEntries []mdblistEntry
	matchedIdx := make(map[int]bool)

	if colID != "" && len(entries) > 0 {
		membersRaw, _, mErr := a.siloRequest(ctx, http.MethodGet, "/api/v2/admin/collections/"+colID+"/items?limit=100", nil, nil)
		if mErr == nil {
			var members struct {
				Items []struct {
					MediaItemID string `json:"media_item_id"`
				} `json:"items"`
			}
			if json.Unmarshal(membersRaw, &members) == nil && len(members.Items) > 0 {
				memberSet := make(map[string]bool, len(members.Items))
				for _, m := range members.Items {
					memberSet[m.MediaItemID] = true
				}
				if catalog, cErr := a.buildSiloCatalogIndex(ctx); cErr == nil {
					tmdbMatched := make(map[string]bool)
					tvdbMatched := make(map[string]bool)
					imdbMatched := make(map[string]bool)
					for _, ci := range catalog {
						if !memberSet[ci.ContentID] {
							continue
						}
						if ci.TMDBID != "" {
							tmdbMatched[ci.TMDBID] = true
						}
						if ci.TVDBID != "" {
							tvdbMatched[ci.TVDBID] = true
						}
						if ci.IMDBID != "" {
							imdbMatched[ci.IMDBID] = true
						}
					}
					for i, entry := range entries {
						tmdbVal := entry.IDs.TMDB
						if tmdbVal == 0 {
							tmdbVal = entry.TMDBID
						}
						if tmdbVal == 0 {
							tmdbVal = entry.ID
						}
						tvdbVal := entry.IDs.TVDB
						if tvdbVal == 0 {
							tvdbVal = entry.TVDBID
						}
						imdbVal := entry.IDs.IMDB
						if imdbVal == "" {
							imdbVal = entry.IMDBID
						}
						if (tmdbVal > 0 && tmdbMatched[strconv.Itoa(tmdbVal)]) ||
							(tvdbVal > 0 && tvdbMatched[strconv.Itoa(tvdbVal)]) ||
							(imdbVal != "" && imdbMatched[imdbVal]) {
							matchedIdx[i] = true
							orderedEntries = append(orderedEntries, entry)
						}
					}
				}
			}
		}
	}

	for i, entry := range entries {
		if !matchedIdx[i] {
			orderedEntries = append(orderedEntries, entry)
		}
	}

	if shuffle && len(orderedEntries) > 1 {
		for i := len(orderedEntries) - 1; i > 0; i-- {
			j := cryptoRandIntn(i + 1)
			orderedEntries[i], orderedEntries[j] = orderedEntries[j], orderedEntries[i]
		}
	}

	// Pass 1 (Strict TMDB Textless Priority): add all resolved official TMDB textless posters first.
	if a.tmdbAPIKey() != "" && len(orderedEntries) > 0 {
		firstBatch := orderedEntries
		if len(firstBatch) > 24 {
			firstBatch = orderedEntries[:24]
		}
		textlessMap := a.resolveBatchTMDBTextlessPosters(ctx, firstBatch, 24)
		for _, entry := range firstBatch {
			mt, tid := entryTMDBKey(entry)
			if tid > 0 {
				if tu := textlessMap[mt+":"+strconv.Itoa(tid)]; tu != "" {
					addURL(tu)
				}
			}
		}
		if len(urls) < 18 && len(orderedEntries) > 24 {
			secondEnd := len(orderedEntries)
			if secondEnd > 48 {
				secondEnd = 48
			}
			moreEntries := orderedEntries[24:secondEnd]
			moreMap := a.resolveBatchTMDBTextlessPosters(ctx, moreEntries, 24)
			for _, entry := range moreEntries {
				mt, tid := entryTMDBKey(entry)
				if tid > 0 {
					if tu := moreMap[mt+":"+strconv.Itoa(tid)]; tu != "" {
						addURL(tu)
					}
				}
			}
		}
	}

	// Pass 2 (Fallback): add text-bearing MDBList/Silo posters only after textless covers.
	for _, entry := range orderedEntries {
		addURL(entry.Poster)
	}
	for _, p := range cachedPosters {
		addURL(p)
	}
	for _, p := range meta.PreviewPosters {
		addURL(p)
	}
	if shuffle && len(orderedEntries) == 0 && len(urls) > 1 {
		shuffleStringSlice(urls)
	}
	return urls
}

func (a *App) pickRandomListArtworkURL(ctx context.Context, listID int, meta MDBListMeta, hasMeta bool, colID string) string {
	if listID == NexusTalkListID {
		if urls := a.collectListArtworkURLs(ctx, NexusTalkListID, meta, hasMeta, colID, true); len(urls) > 0 {
			return urls[0]
		}
		return ""
	}
	if !hasMeta {
		meta = MDBListMeta{ID: listID}
	}
	entries, cachedPosters, _ := a.fetchMDBListItemsForMeta(ctx, meta, 200)
	if len(entries) > 0 {
		cands := make([]mdblistEntry, len(entries))
		copy(cands, entries)
		for i := len(cands) - 1; i > 0; i-- {
			j := cryptoRandIntn(i + 1)
			cands[i], cands[j] = cands[j], cands[i]
		}
		if a.tmdbAPIKey() != "" {
			limit := len(cands)
			if limit > 8 {
				limit = 8
			}
			for i := 0; i < limit; i++ {
				mt, tid := entryTMDBKey(cands[i])
				if tu := a.resolveTMDBTextlessPosterURL(ctx, mt, tid); tu != "" {
					return tu
				}
			}
		}
		for _, c := range cands {
			if nu := normalizePosterURL(c.Poster); nu != "" {
				return nu
			}
		}
	}
	for _, p := range cachedPosters {
		if nu := normalizePosterURL(p); nu != "" {
			return nu
		}
	}
	for _, p := range meta.PreviewPosters {
		if nu := normalizePosterURL(p); nu != "" {
			return nu
		}
	}
	return ""
}

// preparePosterSpec resolves dynamic artwork URLs (auto-picking one if needed) and loads cached image bytes.
func (a *App) preparePosterSpec(ctx context.Context, listID int, rule *ListSyncRule, meta MDBListMeta, hasMeta bool, master PosterMasterSettings, autoSyncLibrary, persistPickedArt bool) CollectionPosterSpec {
	spec := resolvePosterSpec(rule, meta, hasMeta, master, autoSyncLibrary)
	if spec.Config.BackgroundType != "artwork" {
		return spec
	}

	artURL := spec.ResolvedArtworkURL
	if artURL == "" {
		if listID == 0 {
			if a.tmdbAPIKey() != "" {
				if urls := a.collectListArtworkURLs(ctx, 0, meta, hasMeta, "", true); len(urls) > 0 {
					artURL = urls[0]
				}
			}
			if artURL == "" {
				for _, p := range meta.PreviewPosters {
					if nu := normalizePosterURL(p); nu != "" {
						artURL = nu
						break
					}
				}
			}
			if artURL == "" {
				a.mu.RLock()
				for _, cl := range a.state.CachedLists {
					for _, p := range cl.PreviewPosters {
						if nu := normalizePosterURL(p); nu != "" {
							artURL = nu
							break
						}
					}
					if artURL != "" {
						break
					}
				}
				a.mu.RUnlock()
			}
		} else {
			colID := ""
			if rule != nil {
				colID = rule.SiloCollectionID
			}
			artURL = a.pickRandomListArtworkURL(ctx, listID, meta, hasMeta, colID)
			if artURL != "" && persistPickedArt {
				a.mu.Lock()
				if r := a.state.Rules[listID]; r != nil && r.PosterAutoArtworkURL == "" {
					r.PosterAutoArtworkURL = artURL
					_ = a.saveStateLocked()
				}
				a.mu.Unlock()
			}
		}
	}

	if artURL != "" {
		spec.ResolvedArtworkURL = artURL
		if imgBytes, err := a.fetchCachedArtworkBytes(ctx, artURL); err == nil && len(imgBytes) > 0 {
			spec.BackgroundBytes = imgBytes
		}
	}
	return spec
}

// ExtractColorsFromImageURL downloads a poster artwork image and extracts a moody dominant + accent hex pair.
func (a *App) ExtractColorsFromImageURL(ctx context.Context, rawURL string) (string, string, error) {
	data, err := a.fetchCachedArtworkBytes(ctx, rawURL)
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
