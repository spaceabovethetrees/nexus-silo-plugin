package main

import (
	"strings"
	"unicode"
)

// foldRune strips common Latin diacritics and folds to lowercase ASCII equivalents.
func foldRune(r rune) (rune, bool) {
	if r <= unicode.MaxASCII {
		return unicode.ToLower(r), true
	}
	switch unicode.ToLower(r) {
	case 'á', 'à', 'â', 'ä', 'ã', 'å':
		return 'a', true
	case 'é', 'è', 'ê', 'ë':
		return 'e', true
	case 'í', 'ì', 'î', 'ï':
		return 'i', true
	case 'ó', 'ò', 'ô', 'ö', 'õ', 'ø':
		return 'o', true
	case 'ú', 'ù', 'û', 'ü':
		return 'u', true
	case 'ñ':
		return 'n', true
	case 'ç', 'ć', 'č':
		return 'c', true
	case 'ý', 'ÿ':
		return 'y', true
	case 'ž', 'ź', 'ż':
		return 'z', true
	case 'š', 'ś':
		return 's', true
	case 'đ':
		return 'd', true
	case 'ł':
		return 'l', true
	case 'ř':
		return 'r', true
	default:
		return 0, false
	}
}

func foldString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch unicode.ToLower(r) {
		case 'æ':
			b.WriteString("ae")
			continue
		case 'ß':
			b.WriteString("ss")
			continue
		case 'œ':
			b.WriteString("oe")
			continue
		}
		if fr, ok := foldRune(r); ok {
			b.WriteRune(fr)
		} else {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// normalizeSearchText folds accents and removes separators for whole-string comparison.
func normalizeSearchText(s string) string {
	folded := foldString(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(folded))
	for _, r := range folded {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// tokenizeSearchText splits on separators (_, -, ., spaces) and CamelCase boundaries.
func tokenizeSearchText(s string) []string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}

	var prevRaw rune
	for _, raw := range strings.TrimSpace(s) {
		isAlphaNum := unicode.IsLetter(raw) || unicode.IsDigit(raw)
		if !isAlphaNum {
			flush()
			prevRaw = 0
			continue
		}
		if cur.Len() > 0 {
			// Split on lowercase/digit -> uppercase transition (e.g. MoviesByPeter -> movies, by, peter).
			if unicode.IsUpper(raw) && (unicode.IsLower(prevRaw) || unicode.IsDigit(prevRaw)) {
				flush()
			} else if unicode.IsDigit(raw) && unicode.IsLetter(prevRaw) {
				flush()
			} else if unicode.IsLetter(raw) && unicode.IsDigit(prevRaw) {
				flush()
			}
		}
		switch unicode.ToLower(raw) {
		case 'æ':
			cur.WriteString("ae")
		case 'ß':
			cur.WriteString("ss")
		case 'œ':
			cur.WriteString("oe")
		default:
			if fr, ok := foldRune(raw); ok && ((fr >= 'a' && fr <= 'z') || (fr >= '0' && fr <= '9')) {
				cur.WriteRune(fr)
			}
		}
		prevRaw = raw
	}
	flush()
	return tokens
}

// phoneticKey generates an American Soundex code (with lightweight phonetic prefix folding)
// so similar-sounding creator names like Peter/Pieter/Peder/Petar match reliably.
func phoneticKey(s string) string {
	var letters []byte
	for _, r := range foldString(s) {
		if r >= 'a' && r <= 'z' {
			letters = append(letters, byte(r))
		}
	}
	if len(letters) == 0 {
		return ""
	}
	norm := string(letters)
	switch {
	case strings.HasPrefix(norm, "ph"):
		norm = "f" + norm[2:]
	case strings.HasPrefix(norm, "kn"):
		norm = "n" + norm[2:]
	case strings.HasPrefix(norm, "wr"):
		norm = "r" + norm[2:]
	case strings.HasPrefix(norm, "c") && (len(norm) == 1 || (norm[1] != 'e' && norm[1] != 'i' && norm[1] != 'y')):
		norm = "k" + norm[1:]
	}

	soundexDigit := func(b byte) byte {
		switch b {
		case 'b', 'f', 'p', 'v':
			return '1'
		case 'c', 'g', 'j', 'k', 'q', 's', 'x', 'z':
			return '2'
		case 'd', 't':
			return '3'
		case 'l':
			return '4'
		case 'm', 'n':
			return '5'
		case 'r':
			return '6'
		default:
			return 0
		}
	}

	var out [4]byte
	out[0] = norm[0] - ('a' - 'A')
	pos := 1
	prevCode := soundexDigit(norm[0])

	for i := 1; i < len(norm) && pos < 4; i++ {
		c := norm[i]
		if c == 'h' || c == 'w' {
			continue
		}
		code := soundexDigit(c)
		if code != 0 && code != prevCode {
			out[pos] = code
			pos++
		}
		prevCode = code
	}
	for pos < 4 {
		out[pos] = '0'
		pos++
	}
	return string(out[:])
}

func boundedLevenshtein(a, b string, maxDist int) int {
	la, lb := len(a), len(b)
	diff := la - lb
	if diff < 0 {
		diff = -diff
	}
	if diff > maxDist {
		return maxDist + 1
	}
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}

	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		rowMin := curr[0]
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			v := del
			if ins < v {
				v = ins
			}
			if sub < v {
				v = sub
			}
			curr[j] = v
			if v < rowMin {
				rowMin = v
			}
		}
		if rowMin > maxDist {
			return maxDist + 1
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

// scoreQueryMatch scores candidate against query using exact, prefix, substring, phonetic, and fuzzy matching.
func scoreQueryMatch(query, candidate string) int {
	qNorm := normalizeSearchText(query)
	cNorm := normalizeSearchText(candidate)
	if qNorm == "" || cNorm == "" {
		return 0
	}
	if cNorm == qNorm {
		return 100
	}

	best := 0
	cTokens := tokenizeSearchText(candidate)
	qTokens := tokenizeSearchText(query)

	if strings.HasPrefix(cNorm, qNorm) {
		best = 90
	} else {
		for _, ct := range cTokens {
			if ct == qNorm || strings.HasPrefix(ct, qNorm) {
				best = 90
				break
			}
		}
	}

	if best < 80 && strings.Contains(cNorm, qNorm) {
		best = 80
	}

	if best < 65 && len(qNorm) >= 3 {
		qPhon := phoneticKey(qNorm)
		if qPhon != "" {
			if phoneticKey(cNorm) == qPhon {
				best = 65
			} else {
				for _, ct := range cTokens {
					if len(ct) >= 3 && phoneticKey(ct) == qPhon {
						best = 65
						break
					}
				}
			}
		}
	}

	if best < 50 && len(qNorm) >= 3 {
		maxDist := 2
		if len(qNorm) <= 4 {
			maxDist = 1
		}
		if boundedLevenshtein(qNorm, cNorm, maxDist) <= maxDist {
			best = 50
		} else {
			for _, ct := range cTokens {
				if len(ct) >= 3 && boundedLevenshtein(qNorm, ct, maxDist) <= maxDist {
					best = 50
					break
				}
			}
		}
	}

	// Multi-word query fallback: all query tokens appear/match across candidate tokens.
	if best == 0 && len(qTokens) > 1 {
		matched := 0
		for _, qt := range qTokens {
			if len(qt) < 2 {
				continue
			}
			for _, ct := range cTokens {
				if strings.Contains(ct, qt) || (len(qt) >= 3 && phoneticKey(ct) == phoneticKey(qt)) {
					matched++
					break
				}
			}
		}
		if matched > 0 {
			best = 40 + (matched*30)/len(qTokens)
		}
	}

	return best
}
