package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const defaultTelegramAPIBase = "https://api.telegram.org"

// TelegramUser represents a Telegram user or bot returned by getMe or message.from.
type TelegramUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

// TelegramChat represents a Telegram chat in incoming updates.
type TelegramChat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type"` // "private", "group", "supergroup", "channel"
	Title     string `json:"title,omitempty"`
	Username  string `json:"username,omitempty"`
	FirstName string `json:"first_name,omitempty"`
}

// TelegramMessageEntity represents an entity (URL, text_link, bot_command) in a message.
type TelegramMessageEntity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	URL    string `json:"url,omitempty"`
}

// TelegramMessage represents an incoming or sent Telegram message.
type TelegramMessage struct {
	MessageID      int64                   `json:"message_id"`
	From           *TelegramUser           `json:"from,omitempty"`
	Chat           TelegramChat            `json:"chat"`
	Date           int64                   `json:"date"`
	Text           string                  `json:"text,omitempty"`
	Caption        string                  `json:"caption,omitempty"`
	Entities       []TelegramMessageEntity `json:"entities,omitempty"`
	CaptionEntities []TelegramMessageEntity `json:"caption_entities,omitempty"`
	ReplyToMessage *TelegramMessage        `json:"reply_to_message,omitempty"`
}

// TelegramCallbackQuery represents an inline keyboard button press.
type TelegramCallbackQuery struct {
	ID      string           `json:"id"`
	From    TelegramUser     `json:"from"`
	Message *TelegramMessage `json:"message,omitempty"`
	Data    string           `json:"data,omitempty"`
}

// TelegramChatMemberUpdated represents bot membership changes (e.g., added as Group Admin).
type TelegramChatMemberUpdated struct {
	Chat          TelegramChat `json:"chat"`
	From          TelegramUser `json:"from"`
	Date          int64        `json:"date"`
	NewChatMember struct {
		Status string        `json:"status"` // "administrator", "member", "left", "kicked"
		User   *TelegramUser `json:"user,omitempty"`
	} `json:"new_chat_member"`
}

// TelegramUpdate represents a single update returned by getUpdates.
type TelegramUpdate struct {
	UpdateID      int64                      `json:"update_id"`
	Message       *TelegramMessage           `json:"message,omitempty"`
	CallbackQuery *TelegramCallbackQuery     `json:"callback_query,omitempty"`
	MyChatMember  *TelegramChatMemberUpdated `json:"my_chat_member,omitempty"`
}

// TelegramWebhookInfo models the response from getWebhookInfo.
type TelegramWebhookInfo struct {
	URL                string `json:"url"`
	PendingUpdateCount int    `json:"pending_update_count"`
}

// TelegramInlineButton represents a Telegram inline keyboard button.
type TelegramInlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

// TelegramInlineKeyboardMarkup wraps rows of inline buttons.
type TelegramInlineKeyboardMarkup struct {
	InlineKeyboard [][]TelegramInlineButton `json:"inline_keyboard"`
}

// TelegramBotCommand defines a command entry for setMyCommands.
type TelegramBotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

type telegramAPIEnvelope struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result,omitempty"`
	ErrorCode   int             `json:"error_code,omitempty"`
	Description string          `json:"description,omitempty"`
}

func (a *App) telegramBaseURL() string {
	if strings.TrimSpace(a.telegramAPIBase) != "" {
		return strings.TrimRight(a.telegramAPIBase, "/")
	}
	return defaultTelegramAPIBase
}

func (a *App) telegramHTTPClient(timeout time.Duration) *http.Client {
	if a.httpCli != nil && a.httpCli.Transport != nil {
		if _, isStd := a.httpCli.Transport.(*http.Transport); !isStd {
			return a.httpCli
		}
	}
	a.telegramCliOnce.Do(func() {
		tr := &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          16,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 45 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
		a.telegramCli = &http.Client{
			Timeout:   55 * time.Second,
			Transport: tr,
		}
	})
	if a.telegramCli != nil {
		return a.telegramCli
	}
	return buildPooledHTTPClient(timeout)
}

func (a *App) telegramCall(ctx context.Context, token, method, httpMethod string, payload any, out any) (int, error) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return 0, fmt.Errorf("Telegram bot token is missing")
	}
	endpoint := fmt.Sprintf("%s/bot%s/%s", a.telegramBaseURL(), tok, method)

	var rdr io.Reader
	if payload != nil && httpMethod != http.MethodGet {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, httpMethod, endpoint, rdr)
	if err != nil {
		return 0, fmt.Errorf("%s", sanitizeCredentialError(err.Error(), tok))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nexus-silo-plugin/"+a.effectivePluginVersion())
	if rdr != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	cli := a.telegramHTTPClient(40 * time.Second)
	resp, err := cli.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && ue != nil && ue.Err != nil {
			return 0, fmt.Errorf("Telegram %s: %w", method, ue.Err)
		}
		return 0, fmt.Errorf("%s", sanitizeCredentialError(err.Error(), tok))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("%s", sanitizeCredentialError(err.Error(), tok))
	}

	var env telegramAPIEnvelope
	if uErr := json.Unmarshal(body, &env); uErr != nil {
		if resp.StatusCode >= 400 {
			return resp.StatusCode, fmt.Errorf("Telegram HTTP %d on %s", resp.StatusCode, method)
		}
		return resp.StatusCode, fmt.Errorf("invalid Telegram JSON on %s: %v", method, uErr)
	}
	if !env.OK || resp.StatusCode >= 400 {
		code := env.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		desc := strings.TrimSpace(env.Description)
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return code, fmt.Errorf("Telegram API error (%d): %s", code, sanitizeCredentialError(desc, tok))
	}
	if out != nil && len(env.Result) > 0 {
		if uErr := json.Unmarshal(env.Result, out); uErr != nil {
			return resp.StatusCode, fmt.Errorf("decode Telegram %s result: %v", method, uErr)
		}
	}
	return resp.StatusCode, nil
}

func (a *App) telegramGetMe(ctx context.Context, token string) (*TelegramUser, error) {
	var me TelegramUser
	if _, err := a.telegramCall(ctx, token, "getMe", http.MethodGet, nil, &me); err != nil {
		return nil, err
	}
	return &me, nil
}

func (a *App) telegramGetWebhookInfo(ctx context.Context, token string) (*TelegramWebhookInfo, error) {
	var info TelegramWebhookInfo
	if _, err := a.telegramCall(ctx, token, "getWebhookInfo", http.MethodGet, nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func (a *App) telegramGetUpdates(ctx context.Context, token string, offset int64, limit int, timeoutSec int) ([]TelegramUpdate, int, error) {
	q := url.Values{}
	if offset > 0 {
		q.Set("offset", strconv.FormatInt(offset, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if timeoutSec >= 0 {
		q.Set("timeout", strconv.Itoa(timeoutSec))
	}
	q.Set("allowed_updates", `["message","callback_query","my_chat_member"]`)
	var updates []TelegramUpdate
	code, err := a.telegramCall(ctx, token, "getUpdates?"+q.Encode(), http.MethodGet, nil, &updates)
	return updates, code, err
}

func (a *App) telegramSetupBotIdentity(ctx context.Context, token string, mdblistUsername string) {
	_, _ = a.telegramCall(ctx, token, "setMyName", http.MethodPost, map[string]any{
		"name": "Nexus",
	}, nil)

	desc := "Nexus Talk — Sync, Automate & Sofa Control"
	cleanUser := strings.TrimPrefix(strings.TrimSpace(mdblistUsername), "@")
	if cleanUser != "" {
		desc = fmt.Sprintf("Nexus Talk for MDBList user @%s", cleanUser)
	}
	_, _ = a.telegramCall(ctx, token, "setMyDescription", http.MethodPost, map[string]any{
		"description": desc,
	}, nil)
	_, _ = a.telegramCall(ctx, token, "setMyShortDescription", http.MethodPost, map[string]any{
		"short_description": desc,
	}, nil)

	cmds := []TelegramBotCommand{
		{Command: "status", Description: "System health, active orders & quotas"},
		{Command: "lists", Description: "Active synced MDBList collections"},
		{Command: "jobs", Description: "Running orders & upcoming schedule"},
		{Command: "recent", Description: "Recent Nexus Talk & Automate deliveries"},
		{Command: "queue", Description: "Live Radarr queue for Nexus requests"},
		{Command: "search", Description: "Search for a movie to download or watchlist"},
		{Command: "run", Description: "Run an active Automate list pass"},
		{Command: "justdownload", Description: "Quick download using default preset"},
		{Command: "presets", Description: "Show configured download presets"},
		{Command: "help", Description: "Show commands & supported share sites"},
	}
	_, _ = a.telegramCall(ctx, token, "setMyCommands", http.MethodPost, map[string]any{
		"commands": cmds,
	}, nil)
}

func (a *App) telegramSendMessage(ctx context.Context, token string, chatID int64, text string, silent bool, replyToMsgID int64, markup *TelegramInlineKeyboardMarkup) (*TelegramMessage, error) {
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": false,
		"disable_notification":     silent,
	}
	if replyToMsgID > 0 {
		payload["reply_parameters"] = map[string]any{
			"message_id":                 replyToMsgID,
			"allow_sending_without_reply": true,
		}
	}
	if markup != nil {
		payload["reply_markup"] = markup
	}
	var msg TelegramMessage
	if _, err := a.telegramCall(ctx, token, "sendMessage", http.MethodPost, payload, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

func (a *App) telegramSendPhoto(ctx context.Context, token string, chatID int64, photoURL, caption string, silent bool, replyToMsgID int64, markup *TelegramInlineKeyboardMarkup) (*TelegramMessage, error) {
	payload := map[string]any{
		"chat_id":              chatID,
		"photo":                photoURL,
		"caption":              caption,
		"parse_mode":           "HTML",
		"disable_notification": silent,
	}
	if replyToMsgID > 0 {
		payload["reply_parameters"] = map[string]any{
			"message_id":                 replyToMsgID,
			"allow_sending_without_reply": true,
		}
	}
	if markup != nil {
		payload["reply_markup"] = markup
	}
	var msg TelegramMessage
	if _, err := a.telegramCall(ctx, token, "sendPhoto", http.MethodPost, payload, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

func (a *App) telegramEditMessageReplyMarkup(ctx context.Context, token string, chatID, messageID int64, markup *TelegramInlineKeyboardMarkup) error {
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
	}
	if markup != nil {
		payload["reply_markup"] = markup
	} else {
		payload["reply_markup"] = TelegramInlineKeyboardMarkup{InlineKeyboard: [][]TelegramInlineButton{}}
	}
	_, err := a.telegramCall(ctx, token, "editMessageReplyMarkup", http.MethodPost, payload, nil)
	return err
}

func (a *App) telegramAnswerCallbackQuery(ctx context.Context, token, callbackID, text string, showAlert bool) error {
	if strings.TrimSpace(callbackID) == "" {
		return nil
	}
	payload := map[string]any{
		"callback_query_id": callbackID,
		"show_alert":        showAlert,
	}
	if strings.TrimSpace(text) != "" {
		payload["text"] = text
	}
	_, err := a.telegramCall(ctx, token, "answerCallbackQuery", http.MethodPost, payload, nil)
	return err
}

var (
	svgPathDRe  = regexp.MustCompile(`<path[^>]*\bd="([^"]+)"`)
	svgCircleRe = regexp.MustCompile(`<circle[^>]*\bcx="([^"]+)"[^>]*\bcy="([^"]+)"[^>]*\br="([^"]+)"`)
	svgNumberRe = regexp.MustCompile(`[-+]?(?:\d*\.\d+|\d+)`)
)

func parseBrandSVGPrimitives(svgText string) ([][4]float64, [][3]float64) {
	var segments [][4]float64
	for _, m := range svgPathDRe.FindAllStringSubmatch(svgText, -1) {
		d := strings.TrimSpace(m[1])
		if d == "" {
			continue
		}
		isRel := d[0] == 'm'
		nums := svgNumberRe.FindAllString(d, -1)
		if len(nums) >= 4 {
			x1, _ := strconv.ParseFloat(nums[0], 64)
			y1, _ := strconv.ParseFloat(nums[1], 64)
			x2, _ := strconv.ParseFloat(nums[2], 64)
			y2, _ := strconv.ParseFloat(nums[3], 64)
			if isRel {
				x2 += x1
				y2 += y1
			}
			segments = append(segments, [4]float64{x1, y1, x2, y2})
		}
	}
	var circles [][3]float64
	for _, cm := range svgCircleRe.FindAllStringSubmatch(svgText, -1) {
		cx, _ := strconv.ParseFloat(cm[1], 64)
		cy, _ := strconv.ParseFloat(cm[2], 64)
		r, _ := strconv.ParseFloat(cm[3], 64)
		if r > 0 {
			circles = append(circles, [3]float64{cx, cy, r})
		}
	}
	return segments, circles
}

// RenderNexusLogoPNG loads the white Nexus emblem from /assets and renders a crisp 512x512
// centered PNG on a solid dark-gray (#1c1d21) background suitable for @BotFather /setuserpic.
func RenderNexusLogoPNG() ([]byte, error) {
	const size = 512
	canvas := image.NewRGBA(image.Rect(0, 0, size, size))
	bg := color.RGBA{R: 0x1c, G: 0x1d, B: 0x21, A: 255}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			canvas.SetRGBA(x, y, bg)
		}
	}

	var segments [][4]float64
	var circles [][3]float64
	if rawSVG, err := embeddedBrandAssets.ReadFile("assets/graph-star.svg"); err == nil && len(rawSVG) > 0 {
		segments, circles = parseBrandSVGPrimitives(string(rawSVG))
	}

	emblemColor := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	if len(segments) > 0 && len(circles) > 0 {
		const emblemBox = 310.0
		scale := emblemBox / 24.0
		ox := (float64(size) - emblemBox) / 2.0
		oy := (float64(size) - emblemBox) / 2.0
		stroke := 2.0 * scale
		for _, seg := range segments {
			drawAASegment(canvas, ox+seg[0]*scale, oy+seg[1]*scale, ox+seg[2]*scale, oy+seg[3]*scale, stroke, emblemColor)
		}
		for _, n := range circles {
			drawAARing(canvas, ox+n[0]*scale, oy+n[1]*scale, n[2]*scale, stroke, emblemColor)
		}
	} else if rawPNG, err := embeddedBrandAssets.ReadFile("assets/graph-star.png"); err == nil {
		if srcImg, _, decErr := image.Decode(bytes.NewReader(rawPNG)); decErr == nil {
			sb := srcImg.Bounds()
			sw, sh := sb.Dx(), sb.Dy()
			const emblemBox = 310
			ox, oy := (size-emblemBox)/2, (size-emblemBox)/2
			if sw > 0 && sh > 0 {
				for dy := 0; dy < emblemBox; dy++ {
					sy := sb.Min.Y + (dy*sh)/emblemBox
					for dx := 0; dx < emblemBox; dx++ {
						sx := sb.Min.X + (dx*sw)/emblemBox
						_, _, _, a := srcImg.At(sx, sy).RGBA()
						if a > 0 {
							blendPixel(canvas, ox+dx, oy+dy, emblemColor, float64(a)/65535.0)
						}
					}
				}
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// --- Pure-Go Minimal QR Code SVG Generator (Versions 1..7, Byte Mode, ECC-M) ---

type qrVersionSpec struct {
	version      int
	size         int
	totalBytes   int
	dataBytes    int
	ecPerBlock   int
	numBlocks    int
	alignCenters []int
}

var qrVersionSpecsM = []qrVersionSpec{
	{version: 1, size: 21, totalBytes: 26, dataBytes: 16, ecPerBlock: 10, numBlocks: 1, alignCenters: nil},
	{version: 2, size: 25, totalBytes: 44, dataBytes: 28, ecPerBlock: 16, numBlocks: 1, alignCenters: []int{6, 18}},
	{version: 3, size: 29, totalBytes: 70, dataBytes: 44, ecPerBlock: 26, numBlocks: 1, alignCenters: []int{6, 22}},
	{version: 4, size: 33, totalBytes: 100, dataBytes: 64, ecPerBlock: 18, numBlocks: 2, alignCenters: []int{6, 26}},
	{version: 5, size: 37, totalBytes: 134, dataBytes: 86, ecPerBlock: 24, numBlocks: 2, alignCenters: []int{6, 30}},
	{version: 6, size: 41, totalBytes: 172, dataBytes: 108, ecPerBlock: 16, numBlocks: 4, alignCenters: []int{6, 34}},
	{version: 7, size: 45, totalBytes: 196, dataBytes: 124, ecPerBlock: 18, numBlocks: 4, alignCenters: []int{6, 22, 38}},
}

var qrGFExp [512]byte
var qrGFLog [256]byte

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		qrGFExp[i] = byte(x)
		qrGFLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
	for i := 255; i < 512; i++ {
		qrGFExp[i] = qrGFExp[i-255]
	}
}

func qrGFMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return qrGFExp[int(qrGFLog[a])+int(qrGFLog[b])]
}

func qrRSComputeECC(data []byte, ecLen int) []byte {
	gen := []byte{1}
	for i := 0; i < ecLen; i++ {
		next := make([]byte, len(gen)+1)
		root := qrGFExp[i]
		for j, c := range gen {
			next[j] ^= c
			next[j+1] ^= qrGFMul(c, root)
		}
		gen = next
	}
	msg := make([]byte, len(data)+ecLen)
	copy(msg, data)
	for i := 0; i < len(data); i++ {
		coef := msg[i]
		if coef == 0 {
			continue
		}
		for j := 0; j < len(gen); j++ {
			msg[i+j] ^= qrGFMul(gen[j], coef)
		}
	}
	return msg[len(data):]
}

func qrEncodeByteData(payload []byte) ([]byte, qrVersionSpec, error) {
	var spec qrVersionSpec
	found := false
	for _, s := range qrVersionSpecsM {
		if len(payload)+2 <= s.dataBytes {
			spec = s
			found = true
			break
		}
	}
	if !found {
		return nil, qrVersionSpec{}, fmt.Errorf("QR payload too long (%d bytes)", len(payload))
	}

	bits := make([]byte, 0, spec.dataBytes*8)
	appendBits := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, byte((val>>i)&1))
		}
	}
	appendBits(0b0100, 4) // Byte mode
	appendBits(len(payload), 8)
	for _, b := range payload {
		appendBits(int(b), 8)
	}
	maxBits := spec.dataBytes * 8
	term := 4
	if maxBits-len(bits) < term {
		term = maxBits - len(bits)
	}
	for i := 0; i < term; i++ {
		bits = append(bits, 0)
	}
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}
	dataCW := make([]byte, 0, spec.dataBytes)
	for i := 0; i < len(bits); i += 8 {
		var v byte
		for j := 0; j < 8; j++ {
			v = (v << 1) | bits[i+j]
		}
		dataCW = append(dataCW, v)
	}
	padToggle := true
	for len(dataCW) < spec.dataBytes {
		if padToggle {
			dataCW = append(dataCW, 0xEC)
		} else {
			dataCW = append(dataCW, 0x11)
		}
		padToggle = !padToggle
	}

	blockLen := spec.dataBytes / spec.numBlocks
	blocks := make([][]byte, spec.numBlocks)
	ecBlocks := make([][]byte, spec.numBlocks)
	for b := 0; b < spec.numBlocks; b++ {
		start := b * blockLen
		blocks[b] = dataCW[start : start+blockLen]
		ecBlocks[b] = qrRSComputeECC(blocks[b], spec.ecPerBlock)
	}

	interleaved := make([]byte, 0, spec.totalBytes)
	for i := 0; i < blockLen; i++ {
		for b := 0; b < spec.numBlocks; b++ {
			interleaved = append(interleaved, blocks[b][i])
		}
	}
	for i := 0; i < spec.ecPerBlock; i++ {
		for b := 0; b < spec.numBlocks; b++ {
			interleaved = append(interleaved, ecBlocks[b][i])
		}
	}
	return interleaved, spec, nil
}

func qrFormatBitsM(mask int) int {
	// ECC Level M = 00
	data := (0b00 << 3) | (mask & 7)
	rem := data << 10
	for i := 4; i >= 0; i-- {
		if (rem & (1 << (i + 10))) != 0 {
			rem ^= 0x537 << i
		}
	}
	return ((data << 10) | rem) ^ 0x5412
}

func qrVersionBits(ver int) int {
	rem := ver << 12
	for i := 5; i >= 0; i-- {
		if (rem & (1 << (i + 12))) != 0 {
			rem ^= 0x1f25 << i
		}
	}
	return (ver << 12) | rem
}

func buildQRMatrix(text string) ([][]bool, error) {
	codewords, spec, err := qrEncodeByteData([]byte(text))
	if err != nil {
		return nil, err
	}
	n := spec.size
	modules := make([][]bool, n)
	isFunc := make([][]bool, n)
	for i := 0; i < n; i++ {
		modules[i] = make([]bool, n)
		isFunc[i] = make([]bool, n)
	}
	setFunc := func(r, c int, dark bool) {
		if r >= 0 && r < n && c >= 0 && c < n {
			modules[r][c] = dark
			isFunc[r][c] = true
		}
	}
	drawFinder := func(top, left int) {
		for dr := -1; dr <= 7; dr++ {
			for dc := -1; dc <= 7; dc++ {
				r, c := top+dr, left+dc
				if r < 0 || r >= n || c < 0 || c >= n {
					continue
				}
				dark := false
				if dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6 {
					if dr == 0 || dr == 6 || dc == 0 || dc == 6 || (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4) {
						dark = true
					}
				}
				setFunc(r, c, dark)
			}
		}
	}
	drawFinder(0, 0)
	drawFinder(0, n-7)
	drawFinder(n-7, 0)

	for i := 8; i < n-8; i++ {
		setFunc(6, i, i%2 == 0)
		setFunc(i, 6, i%2 == 0)
	}
	setFunc(n-8, 8, true)

	for _, rCenter := range spec.alignCenters {
		for _, cCenter := range spec.alignCenters {
			if isFunc[rCenter][cCenter] {
				continue
			}
			for dr := -2; dr <= 2; dr++ {
				for dc := -2; dc <= 2; dc++ {
					dark := dr == -2 || dr == 2 || dc == -2 || dc == 2 || (dr == 0 && dc == 0)
					setFunc(rCenter+dr, cCenter+dc, dark)
				}
			}
		}
	}

	// Reserve format info cells
	for i := 0; i <= 8; i++ {
		if i != 6 {
			isFunc[8][i] = true
			isFunc[i][8] = true
		}
	}
	for i := 0; i < 8; i++ {
		isFunc[8][n-1-i] = true
	}
	for i := 0; i < 7; i++ {
		isFunc[n-1-i][8] = true
	}
	if spec.version >= 7 {
		vBits := qrVersionBits(spec.version)
		for i := 0; i < 18; i++ {
			bit := ((vBits >> i) & 1) == 1
			r := i / 3
			c := n - 11 + (i % 3)
			setFunc(r, c, bit)
			setFunc(c, r, bit)
		}
	}

	// Place data bits
	bitIdx := 0
	totalBits := len(codewords) * 8
	upward := true
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < n; vert++ {
			r := n - 1 - vert
			if !upward {
				r = vert
			}
			for dx := 0; dx < 2; dx++ {
				c := right - dx
				if isFunc[r][c] {
					continue
				}
				var dark bool
				if bitIdx < totalBits {
					cw := codewords[bitIdx/8]
					dark = ((cw >> (7 - (bitIdx % 8))) & 1) == 1
					bitIdx++
				}
				modules[r][c] = dark
			}
		}
		upward = !upward
	}

	maskFn := func(mask, r, c int) bool {
		switch mask {
		case 0:
			return (r+c)%2 == 0
		case 1:
			return r%2 == 0
		case 2:
			return c%3 == 0
		case 3:
			return (r+c)%3 == 0
		case 4:
			return (r/2+c/3)%2 == 0
		case 5:
			return (r*c)%2+(r*c)%3 == 0
		case 6:
			return ((r*c)%2+(r*c)%3)%2 == 0
		default:
			return ((r+c)%2+(r*c)%3)%2 == 0
		}
	}

	applyFormat := func(mat [][]bool, mask int) {
		fmtBits := qrFormatBitsM(mask)
		for i := 0; i <= 5; i++ {
			mat[8][i] = ((fmtBits >> i) & 1) == 1
		}
		mat[8][7] = ((fmtBits >> 6) & 1) == 1
		mat[8][8] = ((fmtBits >> 7) & 1) == 1
		mat[7][8] = ((fmtBits >> 8) & 1) == 1
		for i := 9; i < 15; i++ {
			mat[14-i][8] = ((fmtBits >> i) & 1) == 1
		}
		for i := 0; i < 8; i++ {
			mat[8][n-1-i] = ((fmtBits >> i) & 1) == 1
		}
		for i := 8; i < 15; i++ {
			mat[n-15+i][8] = ((fmtBits >> i) & 1) == 1
		}
	}

	bestMask := 0
	bestPenalty := 1 << 30
	var bestMatrix [][]bool
	for mask := 0; mask < 8; mask++ {
		cand := make([][]bool, n)
		for r := 0; r < n; r++ {
			cand[r] = make([]bool, n)
			for c := 0; c < n; c++ {
				if isFunc[r][c] {
					cand[r][c] = modules[r][c]
				} else if maskFn(mask, r, c) {
					cand[r][c] = !modules[r][c]
				} else {
					cand[r][c] = modules[r][c]
				}
			}
		}
		applyFormat(cand, mask)
		pen := scoreQRPenalty(cand)
		if pen < bestPenalty {
			bestPenalty = pen
			bestMask = mask
			bestMatrix = cand
		}
	}
	_ = bestMask
	return bestMatrix, nil
}

func scoreQRPenalty(m [][]bool) int {
	n := len(m)
	pen := 0
	for r := 0; r < n; r++ {
		run := 1
		for c := 1; c < n; c++ {
			if m[r][c] == m[r][c-1] {
				run++
				if run == 5 {
					pen += 3
				} else if run > 5 {
					pen++
				}
			} else {
				run = 1
			}
		}
	}
	for c := 0; c < n; c++ {
		run := 1
		for r := 1; r < n; r++ {
			if m[r][c] == m[r-1][c] {
				run++
				if run == 5 {
					pen += 3
				} else if run > 5 {
					pen++
				}
			} else {
				run = 1
			}
		}
	}
	for r := 0; r < n-1; r++ {
		for c := 0; c < n-1; c++ {
			v := m[r][c]
			if m[r][c+1] == v && m[r+1][c] == v && m[r+1][c+1] == v {
				pen += 3
			}
		}
	}
	return pen
}

// GenerateQRCodeSVG renders a clean, high-contrast scannable QR code SVG for pairing links.
func GenerateQRCodeSVG(text string) (string, error) {
	matrix, err := buildQRMatrix(text)
	if err != nil {
		return "", err
	}
	n := len(matrix)
	quiet := 4
	vb := n + quiet*2
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="192" height="192" shape-rendering="crispEdges" role="img" aria-label="Telegram pairing QR code">`, vb, vb)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" rx="3" fill="#ffffff"/>`, vb, vb)
	b.WriteString(`<path fill="#0f1116" d="`)
	for r := 0; r < n; r++ {
		for c := 0; c < n; c++ {
			if matrix[r][c] {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", c+quiet, r+quiet)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}

// GenerateQRCodePNG renders a crisp local PNG QR code for pairing links (zero external dependencies/CSP issues).
func GenerateQRCodePNG(text string) ([]byte, error) {
	matrix, err := buildQRMatrix(text)
	if err != nil {
		return nil, err
	}
	n := len(matrix)
	quiet := 4
	totalModules := n + quiet*2
	modulePx := 8
	imgSize := totalModules * modulePx
	img := image.NewRGBA(image.Rect(0, 0, imgSize, imgSize))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	dark := color.RGBA{R: 15, G: 17, B: 22, A: 255}

	for y := 0; y < imgSize; y++ {
		mr := y/modulePx - quiet
		for x := 0; x < imgSize; x++ {
			mc := x/modulePx - quiet
			if mr >= 0 && mr < n && mc >= 0 && mc < n && matrix[mr][mc] {
				img.SetRGBA(x, y, dark)
			} else {
				img.SetRGBA(x, y, white)
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
