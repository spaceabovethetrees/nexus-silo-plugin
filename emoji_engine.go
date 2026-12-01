package main

import (
	"bytes"
	"embed"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	_ "image/png"
	"math"
	"strings"
	"sync"
)

//go:embed assets/emojis/*.png
var embeddedEmojis embed.FS

const posterMaxEmojiLayers = 10

var posterEmojiCatalog = []PosterEmojiInfo{
	// Cinema & Media
	{Code: "1f3ac", Emoji: "🎬", Label: "Clapper Board", Category: "Cinema"},
	{Code: "1f37f", Emoji: "🍿", Label: "Popcorn", Category: "Cinema"},
	{Code: "1f3a5", Emoji: "🎥", Label: "Movie Camera", Category: "Cinema"},
	{Code: "1f4fd", Emoji: "📽️", Label: "Film Projector", Category: "Cinema"},
	{Code: "1f39e", Emoji: "🎞️", Label: "Film Frames", Category: "Cinema"},
	{Code: "1f4fa", Emoji: "📺", Label: "Television", Category: "Cinema"},
	{Code: "1f4bf", Emoji: "💿", Label: "Disc", Category: "Cinema"},
	{Code: "1f4fc", Emoji: "📼", Label: "VHS Tape", Category: "Cinema"},
	{Code: "1f3ab", Emoji: "🎫", Label: "Ticket", Category: "Cinema"},
	{Code: "1f39f", Emoji: "🎟️", Label: "Admission", Category: "Cinema"},
	{Code: "1f3ad", Emoji: "🎭", Label: "Drama Masks", Category: "Cinema"},
	{Code: "1f4f8", Emoji: "📸", Label: "Camera Flash", Category: "Cinema"},
	{Code: "1f4f9", Emoji: "📹", Label: "Camcorder", Category: "Cinema"},
	{Code: "1f3a4", Emoji: "🎤", Label: "Microphone", Category: "Cinema"},
	{Code: "1f3b5", Emoji: "🎵", Label: "Music Note", Category: "Cinema"},
	{Code: "1f3b8", Emoji: "🎸", Label: "Guitar", Category: "Cinema"},

	// Genres & Action
	{Code: "1f52a", Emoji: "🔪", Label: "Knife", Category: "Genre"},
	{Code: "1f50d", Emoji: "🔍", Label: "Detective", Category: "Genre"},
	{Code: "1f575", Emoji: "🕵️", Label: "Sleuth", Category: "Genre"},
	{Code: "1f920", Emoji: "🤠", Label: "Cowboy", Category: "Genre"},
	{Code: "1f977", Emoji: "🥷", Label: "Ninja", Category: "Genre"},
	{Code: "1f9dd", Emoji: "🧝", Label: "Elf", Category: "Genre"},
	{Code: "1f47b", Emoji: "👻", Label: "Ghost", Category: "Genre"},
	{Code: "1f480", Emoji: "💀", Label: "Skull", Category: "Genre"},
	{Code: "2620", Emoji: "☠️", Label: "Skull & Crossbones", Category: "Genre"},
	{Code: "1f9df", Emoji: "🧟", Label: "Zombie", Category: "Genre"},
	{Code: "1f9db", Emoji: "🧛", Label: "Vampire", Category: "Genre"},
	{Code: "1f9d9", Emoji: "🧙", Label: "Mage", Category: "Genre"},
	{Code: "1f9b8", Emoji: "🦸", Label: "Superhero", Category: "Genre"},
	{Code: "1f916", Emoji: "🤖", Label: "Robot", Category: "Genre"},
	{Code: "1f680", Emoji: "🚀", Label: "Rocket", Category: "Genre"},
	{Code: "1f47d", Emoji: "👽", Label: "Alien", Category: "Genre"},
	{Code: "1f6f8", Emoji: "🛸", Label: "Flying Saucer", Category: "Genre"},
	{Code: "1fa90", Emoji: "🪐", Label: "Ringed Planet", Category: "Genre"},
	{Code: "1f30c", Emoji: "🌌", Label: "Milky Way", Category: "Genre"},
	{Code: "1f409", Emoji: "🐉", Label: "Dragon", Category: "Genre"},
	{Code: "1f996", Emoji: "🦖", Label: "T-Rex", Category: "Genre"},
	{Code: "1f988", Emoji: "🦈", Label: "Shark", Category: "Genre"},
	{Code: "1f987", Emoji: "🦇", Label: "Bat", Category: "Genre"},
	{Code: "1f43a", Emoji: "🐺", Label: "Wolf", Category: "Genre"},
	{Code: "1f981", Emoji: "🦁", Label: "Lion", Category: "Genre"},
	{Code: "2694", Emoji: "⚔️", Label: "Crossed Swords", Category: "Genre"},
	{Code: "1f5e1", Emoji: "🗡️", Label: "Dagger", Category: "Genre"},
	{Code: "1f6e1", Emoji: "🛡️", Label: "Shield", Category: "Genre"},
	{Code: "1f52b", Emoji: "🔫", Label: "Pistol", Category: "Genre"},
	{Code: "1f4a3", Emoji: "💣", Label: "Bomb", Category: "Genre"},
	{Code: "1f9e8", Emoji: "🧨", Label: "Dynamite", Category: "Genre"},
	{Code: "1fa78", Emoji: "🩸", Label: "Drop of Blood", Category: "Genre"},
	{Code: "1f578", Emoji: "🕸️", Label: "Spider Web", Category: "Genre"},
	{Code: "1f9ea", Emoji: "🧪", Label: "Test Tube", Category: "Genre"},
	{Code: "1f9ec", Emoji: "🧬", Label: "DNA", Category: "Genre"},
	{Code: "1f52e", Emoji: "🔮", Label: "Crystal Ball", Category: "Genre"},
	{Code: "1fa84", Emoji: "🪄", Label: "Magic Wand", Category: "Genre"},
	{Code: "1f3f0", Emoji: "🏰", Label: "Castle", Category: "Genre"},
	{Code: "1f3ce", Emoji: "🏎️", Label: "Racing Car", Category: "Genre"},
	{Code: "1f694", Emoji: "🚓", Label: "Police Car", Category: "Genre"},
	{Code: "2708", Emoji: "✈️", Label: "Airplane", Category: "Genre"},
	{Code: "1f6a2", Emoji: "🚢", Label: "Ship", Category: "Genre"},
	{Code: "1f4b0", Emoji: "💰", Label: "Heist Money", Category: "Genre"},
	{Code: "1f94a", Emoji: "🥊", Label: "Boxing Glove", Category: "Genre"},
	{Code: "1f3af", Emoji: "🎯", Label: "Bullseye", Category: "Genre"},

	// Awards, Nature, Holidays & Moods
	{Code: "2b50", Emoji: "⭐️", Label: "Star", Category: "Mood"},
	{Code: "1f31f", Emoji: "🌟", Label: "Glowing Star", Category: "Mood"},
	{Code: "2728", Emoji: "✨", Label: "Sparkles", Category: "Mood"},
	{Code: "1f3c6", Emoji: "🏆", Label: "Trophy", Category: "Mood"},
	{Code: "1f947", Emoji: "🥇", Label: "Gold Medal", Category: "Mood"},
	{Code: "1f396", Emoji: "🎖️", Label: "Military Medal", Category: "Mood"},
	{Code: "1f451", Emoji: "👑", Label: "Crown", Category: "Mood"},
	{Code: "1f48e", Emoji: "💎", Label: "Gem", Category: "Mood"},
	{Code: "1f525", Emoji: "🔥", Label: "Fire", Category: "Mood"},
	{Code: "26a1", Emoji: "⚡", Label: "High Voltage", Category: "Mood"},
	{Code: "1f4a5", Emoji: "💥", Label: "Explosion", Category: "Mood"},
	{Code: "2764", Emoji: "❤️", Label: "Red Heart", Category: "Mood"},
	{Code: "1f494", Emoji: "💔", Label: "Broken Heart", Category: "Mood"},
	{Code: "1f498", Emoji: "💘", Label: "Heart Arrow", Category: "Mood"},
	{Code: "1f602", Emoji: "😂", Label: "Comedy", Category: "Mood"},
	{Code: "1f631", Emoji: "😱", Label: "Scream", Category: "Mood"},
	{Code: "1f92f", Emoji: "🤯", Label: "Mind Blown", Category: "Mood"},
	{Code: "1f60e", Emoji: "😎", Label: "Cool", Category: "Mood"},
	{Code: "1f973", Emoji: "🥳", Label: "Party", Category: "Mood"},
	{Code: "1f622", Emoji: "😢", Label: "Drama", Category: "Mood"},
	{Code: "1f608", Emoji: "😈", Label: "Devil", Category: "Mood"},
	{Code: "1f9e0", Emoji: "🧠", Label: "Brain", Category: "Mood"},
	{Code: "1f441", Emoji: "👁️", Label: "Eye", Category: "Mood"},
	{Code: "1f4a1", Emoji: "💡", Label: "Idea", Category: "Mood"},
	{Code: "1f30a", Emoji: "🌊", Label: "Wave", Category: "Nature"},
	{Code: "1f32a", Emoji: "🌪️", Label: "Tornado", Category: "Nature"},
	{Code: "1f30b", Emoji: "🌋", Label: "Volcano", Category: "Nature"},
	{Code: "1f319", Emoji: "🌙", Label: "Crescent Moon", Category: "Nature"},
	{Code: "1f311", Emoji: "🌑", Label: "Dark Moon", Category: "Nature"},
	{Code: "2600", Emoji: "☀️", Label: "Sun", Category: "Nature"},
	{Code: "1f308", Emoji: "🌈", Label: "Rainbow", Category: "Nature"},
	{Code: "2744", Emoji: "❄️", Label: "Snowflake", Category: "Nature"},
	{Code: "2603", Emoji: "☃️", Label: "Snowman", Category: "Nature"},
	{Code: "1f342", Emoji: "🍂", Label: "Autumn Leaf", Category: "Nature"},
	{Code: "1f338", Emoji: "🌸", Label: "Cherry Blossom", Category: "Nature"},
	{Code: "1f335", Emoji: "🌵", Label: "Cactus", Category: "Nature"},
	{Code: "1f384", Emoji: "🎄", Label: "Christmas", Category: "Holidays"},
	{Code: "1f383", Emoji: "🎃", Label: "Halloween", Category: "Holidays"},
	{Code: "1f386", Emoji: "🎆", Label: "Fireworks", Category: "Holidays"},
	{Code: "1f389", Emoji: "🎉", Label: "Celebration", Category: "Holidays"},
	{Code: "1f4af", Emoji: "💯", Label: "100 Points", Category: "Badges"},
	{Code: "1f51d", Emoji: "🔝", Label: "Top", Category: "Badges"},
	{Code: "1f195", Emoji: "🆕", Label: "New", Category: "Badges"},
	{Code: "1f51e", Emoji: "🔞", Label: "18+", Category: "Badges"},
	{Code: "26a0", Emoji: "⚠️", Label: "Warning", Category: "Badges"},
	{Code: "1f30d", Emoji: "🌍", Label: "World", Category: "Badges"},

	// Flags
	{Code: "1f1e9-1f1f0", Emoji: "🇩🇰", Label: "Denmark", Category: "Flags"},
	{Code: "1f1fa-1f1f8", Emoji: "🇺🇸", Label: "United States", Category: "Flags"},
	{Code: "1f1ec-1f1e7", Emoji: "🇬🇧", Label: "United Kingdom", Category: "Flags"},
	{Code: "1f1f8-1f1ea", Emoji: "🇸🇪", Label: "Sweden", Category: "Flags"},
	{Code: "1f1f3-1f1f4", Emoji: "🇳🇴", Label: "Norway", Category: "Flags"},
	{Code: "1f1eb-1f1f7", Emoji: "🇫🇷", Label: "France", Category: "Flags"},
	{Code: "1f1e9-1f1ea", Emoji: "🇩🇪", Label: "Germany", Category: "Flags"},
	{Code: "1f1ef-1f1f5", Emoji: "🇯🇵", Label: "Japan", Category: "Flags"},
	{Code: "1f1f0-1f1f7", Emoji: "🇰🇷", Label: "South Korea", Category: "Flags"},
	{Code: "1f1ee-1f1f9", Emoji: "🇮🇹", Label: "Italy", Category: "Flags"},
	{Code: "1f1ea-1f1f8", Emoji: "🇪🇸", Label: "Spain", Category: "Flags"},
	{Code: "1f1e8-1f1e6", Emoji: "🇨🇦", Label: "Canada", Category: "Flags"},
	{Code: "1f1e6-1f1fa", Emoji: "🇦🇺", Label: "Australia", Category: "Flags"},
	{Code: "1f1ee-1f1f3", Emoji: "🇮🇳", Label: "India", Category: "Flags"},
	{Code: "1f1e7-1f1f7", Emoji: "🇧🇷", Label: "Brazil", Category: "Flags"},
	{Code: "1f1ea-1f1fa", Emoji: "🇪🇺", Label: "Europe", Category: "Flags"},
	{Code: "1f1e8-1f1f3", Emoji: "🇨🇳", Label: "China", Category: "Flags"},
	{Code: "1f1f9-1f1fc", Emoji: "🇹🇼", Label: "Taiwan", Category: "Flags"},
	{Code: "1f1ed-1f1f0", Emoji: "🇭🇰", Label: "Hong Kong", Category: "Flags"},
	{Code: "1f1f2-1f1fd", Emoji: "🇲🇽", Label: "Mexico", Category: "Flags"},
	{Code: "1f1f3-1f1f1", Emoji: "🇳🇱", Label: "Netherlands", Category: "Flags"},
	{Code: "1f1e7-1f1ea", Emoji: "🇧🇪", Label: "Belgium", Category: "Flags"},
	{Code: "1f1f5-1f1f1", Emoji: "🇵🇱", Label: "Poland", Category: "Flags"},
	{Code: "1f1ee-1f1ea", Emoji: "🇮🇪", Label: "Ireland", Category: "Flags"},
	{Code: "1f1f3-1f1ff", Emoji: "🇳🇿", Label: "New Zealand", Category: "Flags"},
}

type premulEmojiImg struct {
	W, H int
	Pix  []float64 // W*H*4 premultiplied [0..1] RGBA
}

var (
	emojiAtlasOnce  sync.Once
	emojiPremulMap  map[string]*premulEmojiImg
	emojiRawPNGMap  map[string][]byte
	emojiDataURLMap map[string]string
	emojiAtlasErr   error
)

func loadEmojiAtlas() (map[string]*premulEmojiImg, map[string][]byte, error) {
	emojiAtlasOnce.Do(func() {
		entries, err := embeddedEmojis.ReadDir("assets/emojis")
		if err != nil {
			emojiAtlasErr = err
			return
		}
		emojiPremulMap = make(map[string]*premulEmojiImg, len(entries))
		emojiRawPNGMap = make(map[string][]byte, len(entries))
		emojiDataURLMap = make(map[string]string, len(entries))
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".png") {
				continue
			}
			slug := strings.TrimSuffix(ent.Name(), ".png")
			raw, rErr := embeddedEmojis.ReadFile("assets/emojis/" + ent.Name())
			if rErr != nil {
				emojiAtlasErr = rErr
				return
			}
			img, _, dErr := image.Decode(bytes.NewReader(raw))
			if dErr != nil {
				emojiAtlasErr = fmt.Errorf("decode emoji %s: %w", ent.Name(), dErr)
				return
			}
			b := img.Bounds()
			w, h := b.Dx(), b.Dy()
			pix := make([]float64, w*h*4)
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
					idx := (y*w + x) * 4
					pix[idx+0] = float64(r) / 65535.0
					pix[idx+1] = float64(g) / 65535.0
					pix[idx+2] = float64(bl) / 65535.0
					pix[idx+3] = float64(a) / 65535.0
				}
			}
			emojiPremulMap[slug] = &premulEmojiImg{W: w, H: h, Pix: pix}
			emojiRawPNGMap[slug] = raw
			emojiDataURLMap[slug] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)
		}
	})
	return emojiPremulMap, emojiRawPNGMap, emojiAtlasErr
}

// GetPosterEmojiCatalog returns metadata and embedded PNG data-URLs for all bundled color Twemoji assets.
func GetPosterEmojiCatalog() []PosterEmojiInfo {
	_, _, _ = loadEmojiAtlas()
	out := make([]PosterEmojiInfo, len(posterEmojiCatalog))
	for i, item := range posterEmojiCatalog {
		item.DataURL = emojiDataURLMap[strings.ToLower(item.Code)]
		out[i] = item
	}
	return out
}

func runesToTwemojiSlug(runes []rune) string {
	var parts []string
	for _, r := range runes {
		if r == 0xFE0F || r == 0xFE0E {
			continue
		}
		parts = append(parts, fmt.Sprintf("%x", r))
	}
	return strings.Join(parts, "-")
}

func getEmojiPNGBytes(query string) ([]byte, bool) {
	_, rawMap, err := loadEmojiAtlas()
	if err != nil {
		return nil, false
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, false
	}
	if b, ok := rawMap[q]; ok {
		return b, true
	}
	slug := runesToTwemojiSlug([]rune(q))
	if b, ok := rawMap[slug]; ok {
		return b, true
	}
	return nil, false
}

func isVariationOrJoiner(r rune) bool {
	return r == 0xFE0F || r == 0xFE0E || r == 0x200D
}

func isRegionalIndicator(r rune) bool {
	return r >= 0x1F1E6 && r <= 0x1F1FF
}

type textToken struct {
	IsEmoji   bool
	EmojiSlug string
	RuneVal   rune
}

// tokenizeTrackedString splits text into renderable runes and matched color Twemoji tokens,
// stripping variation selectors cleanly so TTF fonts never paint tofu/missing-glyph boxes.
func tokenizeTrackedString(text string) []textToken {
	atlas, _, _ := loadEmojiAtlas()
	runes := []rune(text)
	tokens := make([]textToken, 0, len(runes))

	for i := 0; i < len(runes); {
		r := runes[i]
		if isVariationOrJoiner(r) {
			i++
			continue
		}

		// 1. Flag pair (2 regional indicators).
		if i+1 < len(runes) && isRegionalIndicator(r) && isRegionalIndicator(runes[i+1]) {
			slug := runesToTwemojiSlug(runes[i : i+2])
			if atlas[slug] != nil {
				tokens = append(tokens, textToken{IsEmoji: true, EmojiSlug: slug})
				i += 2
				continue
			}
		}

		// 2. Keycap sequence ([0-9#*] + optional FE0F + 20E3).
		if i+1 < len(runes) {
			end := i + 1
			if runes[end] == 0xFE0F && end+1 < len(runes) {
				end++
			}
			if end < len(runes) && runes[end] == 0x20E3 {
				slug := runesToTwemojiSlug(runes[i : end+1])
				if atlas[slug] != nil {
					tokens = append(tokens, textToken{IsEmoji: true, EmojiSlug: slug})
					i = end + 1
					continue
				}
			}
		}

		// 3. Single codepoint emoji (+ optional trailing FE0F/FE0E).
		slug := fmt.Sprintf("%x", r)
		if atlas[slug] != nil {
			tokens = append(tokens, textToken{IsEmoji: true, EmojiSlug: slug})
			i++
			for i < len(runes) && isVariationOrJoiner(runes[i]) {
				i++
			}
			continue
		}

		// 4. Plain text rune.
		tokens = append(tokens, textToken{RuneVal: r})
		i++
	}
	return tokens
}

func compositePremulEmoji(dst *image.RGBA, src *premulEmojiImg, centerX, centerY, drawW, drawH, rotDeg, shadowAlpha float64) {
	if src == nil || drawW <= 1 || drawH <= 1 {
		return
	}
	rad := -rotDeg * math.Pi / 180.0
	cosA := math.Cos(rad)
	sinA := math.Sin(rad)

	halfW := drawW * 0.5
	halfH := drawH * 0.5
	boundR := math.Hypot(halfW, halfH) + 2.0

	minX := int(math.Floor(centerX - boundR))
	maxX := int(math.Ceil(centerX + boundR))
	minY := int(math.Floor(centerY - boundR))
	maxY := int(math.Ceil(centerY + boundR))

	if minX < 0 {
		minX = 0
	}
	if maxX >= posterWidth {
		maxX = posterWidth - 1
	}
	if minY < 0 {
		minY = 0
	}
	if maxY >= posterHeight {
		maxY = posterHeight - 1
	}
	if minX > maxX || minY > maxY {
		return
	}

	sw := float64(src.W)
	sh := float64(src.H)

	for y := minY; y <= maxY; y++ {
		dy := float64(y) + 0.5 - centerY
		for x := minX; x <= maxX; x++ {
			dx := float64(x) + 0.5 - centerX
			lx := dx*cosA - dy*sinA
			ly := dx*sinA + dy*cosA

			u := (lx/drawW + 0.5)*sw - 0.5
			v := (ly/drawH + 0.5)*sh - 0.5
			if u < -1.0 || u > sw || v < -1.0 || v > sh {
				continue
			}

			x0 := int(math.Floor(u))
			y0 := int(math.Floor(v))
			fx := u - float64(x0)
			fy := v - float64(y0)

			sample := func(sx, sy int) (float64, float64, float64, float64) {
				if sx < 0 || sx >= src.W || sy < 0 || sy >= src.H {
					return 0, 0, 0, 0
				}
				idx := (sy*src.W + sx) * 4
				return src.Pix[idx+0], src.Pix[idx+1], src.Pix[idx+2], src.Pix[idx+3]
			}

			r00, g00, b00, a00 := sample(x0, y0)
			r10, g10, b10, a10 := sample(x0+1, y0)
			r01, g01, b01, a01 := sample(x0, y0+1)
			r11, g11, b11, a11 := sample(x0+1, y0+1)

			w00 := (1 - fx) * (1 - fy)
			w10 := fx * (1 - fy)
			w01 := (1 - fx) * fy
			w11 := fx * fy

			ir := r00*w00 + r10*w10 + r01*w01 + r11*w11
			ig := g00*w00 + g10*w10 + g01*w01 + g11*w11
			ib := b00*w00 + b10*w10 + b01*w01 + b11*w11
			ia := a00*w00 + a10*w10 + a01*w01 + a11*w11
			if ia <= 0.002 {
				continue
			}
			if ia > 1.0 {
				ia = 1.0
			}

			off := dst.PixOffset(x, y)
			if shadowAlpha > 0 {
				sa := ia * shadowAlpha
				inv := 1.0 - sa
				dst.Pix[off+0] = uint8(math.Round(float64(dst.Pix[off+0]) * inv))
				dst.Pix[off+1] = uint8(math.Round(float64(dst.Pix[off+1]) * inv))
				dst.Pix[off+2] = uint8(math.Round(float64(dst.Pix[off+2]) * inv))
				dst.Pix[off+3] = 255
			} else {
				inv := 1.0 - ia
				nr := clampFloat(ir*255.0+float64(dst.Pix[off+0])*inv, 0, 255)
				ng := clampFloat(ig*255.0+float64(dst.Pix[off+1])*inv, 0, 255)
				nb := clampFloat(ib*255.0+float64(dst.Pix[off+2])*inv, 0, 255)
				dst.Pix[off+0] = uint8(math.Round(nr))
				dst.Pix[off+1] = uint8(math.Round(ng))
				dst.Pix[off+2] = uint8(math.Round(nb))
				dst.Pix[off+3] = 255
			}
		}
	}
}

func renderEmojiLayerToCanvas(dst *image.RGBA, layer PosterEmojiLayer) {
	atlas, _, err := loadEmojiAtlas()
	if err != nil {
		return
	}
	slug := runesToTwemojiSlug([]rune(layer.Emoji))
	src := atlas[slug]
	if src == nil {
		return
	}
	size := 140.0 * clampFloat(layer.Scale, 0.25, 3.0)
	cx := clampFloat(layer.X, -0.45, 1.45) * float64(posterWidth)
	cy := clampFloat(layer.Y, -0.45, 1.45) * float64(posterHeight)
	rot := clampFloat(layer.Rotation, -180.0, 180.0)
	compositePremulEmoji(dst, src, cx, cy, size, size, rot, 0.0)
}

func normalizeEmojiLayers(layers []PosterEmojiLayer) []PosterEmojiLayer {
	if len(layers) == 0 {
		return nil
	}
	atlas, _, _ := loadEmojiAtlas()
	out := make([]PosterEmojiLayer, 0, len(layers))
	seen := make(map[string]bool)
	for i, l := range layers {
		emojiStr := strings.TrimSpace(l.Emoji)
		slug := runesToTwemojiSlug([]rune(emojiStr))
		if slug == "" || atlas[slug] == nil {
			continue
		}
		id := strings.TrimSpace(l.ID)
		if id == "" || seen[id] {
			id = fmt.Sprintf("emj-%d-%s", i+1, slug)
		}
		seen[id] = true
		scale := l.Scale
		if scale <= 0 {
			scale = 1.0
		}
		above := true
		if l.AboveText != nil {
			above = *l.AboveText
		}
		out = append(out, PosterEmojiLayer{
			ID:        id,
			Emoji:     emojiStr,
			X:         math.Round(clampFloat(l.X, -0.45, 1.45)*10000) / 10000,
			Y:         math.Round(clampFloat(l.Y, -0.45, 1.45)*10000) / 10000,
			Scale:     math.Round(clampFloat(scale, 0.25, 3.0)*1000) / 1000,
			Rotation:  math.Round(clampFloat(l.Rotation, -180.0, 180.0)*10) / 10,
			AboveText: boolPtr(above),
		})
		if len(out) >= posterMaxEmojiLayers {
			break
		}
	}
	return out
}

// unused color import guard if tweaked
var _ = color.NRGBA{}
