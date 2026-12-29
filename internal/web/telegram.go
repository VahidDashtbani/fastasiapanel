package web

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"fastasiapanel/internal/store"
	"log"
)

type tgBotWorker struct {
	app    *App
	client *http.Client
	mu     sync.Mutex
	offset int64
}

type tgUpdate struct {
	UpdateID      int64            `json:"update_id"`
	Message       *tgMessage       `json:"message"`
	CallbackQuery *tgCallbackQuery `json:"callback_query"`
}

type tgUser struct {
	ID int64 `json:"id"`
}

type tgMessage struct {
	MessageID int64   `json:"message_id"`
	From      *tgUser `json:"from"`
	Chat      tgChat  `json:"chat"`
	Text      string  `json:"text"`
}

type tgChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type tgCallbackQuery struct {
	ID      string     `json:"id"`
	From    *tgUser    `json:"from"`
	Message *tgMessage `json:"message"`
	Data    string     `json:"data"`
}

func (a *App) startTelegramBot() {
	w := &tgBotWorker{
		app:    a,
		client: &http.Client{Timeout: 35 * time.Second},
	}
	go w.loop()
	go w.notifierLoop()
}

func (a *App) telegramConfig() (enabled bool, token string, allowedChats map[int64]bool) {
	allowedChats = make(map[int64]bool)
	s := a.st.Snapshot()
	enabled = strings.EqualFold(strings.TrimSpace(s.Settings["telegram_bot_enabled"]), "true")
	token = strings.TrimSpace(s.Settings["telegram_bot_token"])
	rawIDs := strings.TrimSpace(s.Settings["telegram_chat_id"])
	for _, part := range strings.FieldsFunc(rawIDs, func(r rune) bool {
		return r == ',' || r == ' ' || r == ';' || r == '\n'
	}) {
		if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id != 0 {
			allowedChats[id] = true
		}
	}
	return enabled, token, allowedChats
}

func (w *tgBotWorker) deleteWebhook(token string) {
	resp, err := w.client.Get("https://api.telegram.org/bot" + token + "/deleteWebhook?drop_pending_updates=false")
	if err == nil && resp != nil {
		resp.Body.Close()
	}
}

func (w *tgBotWorker) loop() {
	var lastToken string
	for {
		enabled, token, allowed := w.app.telegramConfig()
		if !enabled || token == "" || len(allowed) == 0 {
			lastToken = ""
			time.Sleep(2 * time.Second)
			continue
		}
		if token != lastToken {
			w.deleteWebhook(token)
			w.mu.Lock()
			w.offset = 0
			w.mu.Unlock()
			lastToken = token
		}

		updates, err := w.getUpdates(token)
		if err != nil {
			time.Sleep(4 * time.Second)
			continue
		}
		for _, upd := range updates {
			w.mu.Lock()
			if upd.UpdateID >= w.offset {
				w.offset = upd.UpdateID + 1
			}
			w.mu.Unlock()

			if upd.Message != nil {
				chatID := upd.Message.Chat.ID
				if upd.Message.Chat.Type != "private" || upd.Message.From == nil || !allowed[chatID] || !allowed[upd.Message.From.ID] {
					continue
				}
				w.handleMessage(token, chatID, strings.TrimSpace(upd.Message.Text))
			} else if upd.CallbackQuery != nil && upd.CallbackQuery.Message != nil {
				chatID := upd.CallbackQuery.Message.Chat.ID
				if upd.CallbackQuery.Message.Chat.Type != "private" || upd.CallbackQuery.From == nil || !allowed[chatID] || !allowed[upd.CallbackQuery.From.ID] {
					continue
				}
				w.answerCallback(token, upd.CallbackQuery.ID, "")
				w.handleCallback(token, chatID, upd.CallbackQuery.Message.MessageID, upd.CallbackQuery.Data)
			}
		}
	}
}

func (w *tgBotWorker) getUpdates(token string) ([]tgUpdate, error) {
	w.mu.Lock()
	off := w.offset
	w.mu.Unlock()

	u := fmt.Sprintf("https://api.telegram.org/bot%s/getUpdates?timeout=25&offset=%d", token, off)
	resp, err := w.client.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var res struct {
		OK     bool       `json:"ok"`
		Result []tgUpdate `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil || !res.OK {
		return nil, fmt.Errorf("telegram getUpdates failed")
	}
	return res.Result, nil
}

func (w *tgBotWorker) sendMessage(token string, chatID int64, text string, markup any) error {
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if markup != nil {
		payload["reply_markup"] = markup
	}
	b, _ := json.Marshal(payload)
	resp, err := w.client.Post("https://api.telegram.org/bot"+token+"/sendMessage", "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if !out.OK {
		if out.Description == "" {
			out.Description = "telegram API rejected message"
		}
		return fmt.Errorf("%s", out.Description)
	}
	return nil
}

func (w *tgBotWorker) answerCallback(token, cbID, text string) {
	payload := map[string]any{"callback_query_id": cbID}
	if text != "" {
		payload["text"] = text
	}
	b, _ := json.Marshal(payload)
	resp, err := w.client.Post("https://api.telegram.org/bot"+token+"/answerCallbackQuery", "application/json", bytes.NewReader(b))
	if err == nil && resp != nil {
		resp.Body.Close()
	}
}

func (w *tgBotWorker) sendBackupDoc(token string, chatID int64) error {
	snap := w.app.scrubbedSnapshot()
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	_ = mw.WriteField("caption", fmt.Sprintf("📦 FastAsiaPanel Backup (%s)", time.Now().Format("2006-01-02 15:04")))
	fw, err := mw.CreateFormFile("document", fmt.Sprintf("fastasiapanel-backup-%s.json", time.Now().Format("20060102-150405")))
	if err != nil {
		return err
	}
	_, _ = fw.Write(raw)
	_ = mw.Close()

	req, _ := http.NewRequest("POST", "https://api.telegram.org/bot"+token+"/sendDocument", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return nil
}

func mainMenuMarkup() map[string]any {
	return map[string]any{
		"inline_keyboard": [][]map[string]string{
			{
				{"text": "📊 Server Status", "callback_data": "menu:status"},
				{"text": "👥 Clients List", "callback_data": "menu:clients:0"},
			},
			{
				{"text": "📦 Download Backup", "callback_data": "menu:backup"},
				{"text": "🔄 Restart Xray", "callback_data": "menu:restart"},
			},
		},
	}
}

func (w *tgBotWorker) handleMessage(token string, chatID int64, text string) {
	if text == "" {
		return
	}
	parts := strings.Fields(text)
	cmd := strings.ToLower(parts[0])
	if at := strings.Index(cmd, "@"); at != -1 {
		cmd = cmd[:at]
	}

	switch cmd {
	case "/start", "/menu", "/help":
		msg := "🛡 <b>FastAsiaPanel Management Bot</b>\n\n" +
			"Available commands:\n" +
			"• /status — System &amp; Xray summary\n" +
			"• /clients — Manage clients\n" +
			"• /search <code>email</code> — Find client &amp; get link\n" +
			"• /new <code>email [gb] [days]</code> — Quick create client\n" +
			"• /backup — Download JSON database backup\n" +
			"• /restart — Restart Xray core"
		_ = w.sendMessage(token, chatID, msg, mainMenuMarkup())

	case "/status":
		_ = w.sendMessage(token, chatID, w.buildStatusText(), mainMenuMarkup())

	case "/clients":
		w.sendClientsPage(token, chatID, 0)

	case "/search":
		if len(parts) < 2 {
			_ = w.sendMessage(token, chatID, "Usage: <code>/search user@example</code>", nil)
			return
		}
		q := strings.ToLower(strings.Join(parts[1:], " "))
		w.searchAndSendClient(token, chatID, q)

	case "/new":
		if len(parts) < 2 {
			_ = w.sendMessage(token, chatID, "Usage: <code>/new client_name [GB] [Days]</code>\nExample: <code>/new ali01 50 30</code>", nil)
			return
		}
		email := strings.TrimSpace(parts[1])
		var gb int64
		var days int64
		if len(parts) >= 3 {
			gb, _ = strconv.ParseInt(parts[2], 10, 64)
		}
		if len(parts) >= 4 {
			days, _ = strconv.ParseInt(parts[3], 10, 64)
		}
		w.quickCreateClient(token, chatID, email, gb, days)

	case "/backup":
		_ = w.sendBackupDoc(token, chatID)

	case "/restart":
		w.app.xr.Schedule()
		_ = w.sendMessage(token, chatID, "✅ Xray core reload/restart scheduled.", mainMenuMarkup())

	default:
		_ = w.sendMessage(token, chatID, "Unknown command. Use /menu to see available actions.", mainMenuMarkup())
	}
}

func (w *tgBotWorker) handleCallback(token string, chatID, msgID int64, data string) {
	switch {
	case data == "menu:home":
		_ = w.sendMessage(token, chatID, "🛡 <b>FastAsiaPanel Menu</b>", mainMenuMarkup())

	case data == "menu:status":
		_ = w.sendMessage(token, chatID, w.buildStatusText(), mainMenuMarkup())

	case strings.HasPrefix(data, "menu:clients:"):
		page, _ := strconv.Atoi(strings.TrimPrefix(data, "menu:clients:"))
		w.sendClientsPage(token, chatID, page)

	case data == "menu:backup":
		_ = w.sendBackupDoc(token, chatID)

	case data == "menu:restart":
		w.app.xr.Schedule()
		_ = w.sendMessage(token, chatID, "✅ Xray core reload/restart scheduled.", mainMenuMarkup())

	case strings.HasPrefix(data, "cl:view:"):
		cid := strings.TrimPrefix(data, "cl:view:")
		w.sendClientDetail(token, chatID, cid)

	case strings.HasPrefix(data, "cl:toggle:"):
		cid := strings.TrimPrefix(data, "cl:toggle:")
		if err := w.app.st.Update(func(s *store.State) error {
			for i := range s.Clients {
				if s.Clients[i].ID == cid {
					s.Clients[i].Enable = !s.Clients[i].Enable
					return nil
				}
			}
			return errNotFound
		}); err != nil {
			log.Printf("store update failed in telegram.go:332: %v", err)
		}
		w.app.xr.Schedule()
		w.sendClientDetail(token, chatID, cid)

	case strings.HasPrefix(data, "cl:reset:"):
		cid := strings.TrimPrefix(data, "cl:reset:")
		if err := w.app.st.Update(func(s *store.State) error {
			for i := range s.Clients {
				if s.Clients[i].ID == cid {
					s.Clients[i].Up = 0
					s.Clients[i].Down = 0
					s.Clients[i].LastResetAt = time.Now().UnixMilli()
					return nil
				}
			}
			return errNotFound
		}); err != nil {
			log.Printf("store update failed in telegram.go:348: %v", err)
		}
		w.app.xr.Schedule()
		_ = w.sendMessage(token, chatID, "✅ Client traffic reset to 0.", nil)
		w.sendClientDetail(token, chatID, cid)

	case strings.HasPrefix(data, "cl:ext30:"):
		cid := strings.TrimPrefix(data, "cl:ext30:")
		addMs := int64(30) * 86400 * 1000
		if err := w.app.st.Update(func(s *store.State) error {
			for i := range s.Clients {
				if s.Clients[i].ID == cid {
					cur := s.Clients[i].ExpiryAt
					if cur < 0 {
						s.Clients[i].ExpiryAt = cur - addMs
					} else if cur > time.Now().UnixMilli() {
						s.Clients[i].ExpiryAt = cur + addMs
					} else {
						s.Clients[i].ExpiryAt = time.Now().UnixMilli() + addMs
					}
					return nil
				}
			}
			return errNotFound
		}); err != nil {
			log.Printf("store update failed in telegram.go:371: %v", err)
		}
		w.app.xr.Schedule()
		_ = w.sendMessage(token, chatID, "✅ Extended client expiry by +30 days.", nil)
		w.sendClientDetail(token, chatID, cid)

	case strings.HasPrefix(data, "cl:del:"):
		cid := strings.TrimPrefix(data, "cl:del:")
		if err := w.app.st.Update(func(s *store.State) error {
			out := s.Clients[:0]
			for _, c := range s.Clients {
				if c.ID != cid {
					out = append(out, c)
				}
			}
			s.Clients = out
			return nil
		}); err != nil {
			log.Printf("store update failed in telegram.go:387: %v", err)
		}
		w.app.xr.Schedule()
		_ = w.sendMessage(token, chatID, "🗑 Client deleted.", mainMenuMarkup())
	}
}

func (w *tgBotWorker) buildStatusText() string {
	s := w.app.st.Snapshot()
	var totalUp, totalDown int64
	activeCl := 0
	for _, c := range s.Clients {
		totalUp += c.Up
		totalDown += c.Down
		if c.Enable {
			activeCl++
		}
	}
	xrayState := "Stopped"
	if w.app.xr != nil && w.app.xr.Running() {
		xrayState = "Running ✅"
	}
	return fmt.Sprintf(
		"📊 <b>FastAsiaPanel Status</b>\n\n"+
			"• <b>Version:</b> <code>%s</code>\n"+
			"• <b>Xray Core:</b> %s\n"+
			"• <b>Uptime:</b> %s\n"+
			"• <b>Inbounds:</b> %d\n"+
			"• <b>Clients:</b> %d total (%d enabled)\n"+
			"• <b>Traffic:</b> ↑ %s | ↓ %s (Total: %s)",
		w.app.version,
		xrayState,
		time.Since(w.app.started).Round(time.Second),
		len(s.Inbounds),
		len(s.Clients),
		activeCl,
		tgFmtBytes(totalUp),
		tgFmtBytes(totalDown),
		tgFmtBytes(totalUp+totalDown),
	)
}

func (w *tgBotWorker) sendClientsPage(token string, chatID int64, page int) {
	s := w.app.st.Snapshot()
	if len(s.Clients) == 0 {
		_ = w.sendMessage(token, chatID, "No clients found.", mainMenuMarkup())
		return
	}
	if page < 0 {
		page = 0
	}
	perPage := 8
	start := page * perPage
	if start >= len(s.Clients) {
		page = 0
		start = 0
	}
	end := start + perPage
	if end > len(s.Clients) {
		end = len(s.Clients)
	}

	var kb [][]map[string]string
	for _, c := range s.Clients[start:end] {
		icon := "🟢"
		if !c.Enable {
			icon = "🔴"
		}
		used := tgFmtBytes(c.Up + c.Down)
		tot := "∞"
		if c.TotalBytes > 0 {
			tot = tgFmtBytes(c.TotalBytes)
		}
		label := fmt.Sprintf("%s %s (%s / %s)", icon, c.Email, used, tot)
		kb = append(kb, []map[string]string{
			{"text": label, "callback_data": "cl:view:" + c.ID},
		})
	}
	var nav []map[string]string
	if page > 0 {
		nav = append(nav, map[string]string{"text": "‹ Prev", "callback_data": fmt.Sprintf("menu:clients:%d", page-1)})
	}
	if end < len(s.Clients) {
		nav = append(nav, map[string]string{"text": "Next ›", "callback_data": fmt.Sprintf("menu:clients:%d", page+1)})
	}
	nav = append(nav, map[string]string{"text": "🏠 Menu", "callback_data": "menu:home"})
	kb = append(kb, nav)

	msg := fmt.Sprintf("👥 <b>Clients (%d–%d of %d)</b>\nTap a client to manage:", start+1, end, len(s.Clients))
	_ = w.sendMessage(token, chatID, msg, map[string]any{"inline_keyboard": kb})
}

func (w *tgBotWorker) searchAndSendClient(token string, chatID int64, query string) {
	s := w.app.st.Snapshot()
	for _, c := range s.Clients {
		if strings.Contains(strings.ToLower(c.Email), query) || strings.Contains(strings.ToLower(c.Comment), query) {
			w.sendClientDetail(token, chatID, c.ID)
			return
		}
	}
	_ = w.sendMessage(token, chatID, "❌ No client matched: <code>"+query+"</code>", nil)
}

func (w *tgBotWorker) sendClientDetail(token string, chatID int64, cid string) {
	s := w.app.st.Snapshot()
	var cl *store.Client
	var ib *store.Inbound
	for i := range s.Clients {
		if s.Clients[i].ID == cid {
			cl = &s.Clients[i]
			break
		}
	}
	if cl == nil {
		_ = w.sendMessage(token, chatID, "❌ Client not found.", mainMenuMarkup())
		return
	}
	for i := range s.Inbounds {
		if s.Inbounds[i].ID == cl.InboundID {
			ib = &s.Inbounds[i]
			break
		}
	}

	status := "Enabled ✅"
	toggleLabel := "⏸ Disable"
	if !cl.Enable {
		status = "Disabled ⛔"
		toggleLabel = "▶️ Enable"
	}
	quota := "Unlimited"
	if cl.TotalBytes > 0 {
		quota = tgFmtBytes(cl.TotalBytes)
	}
	expStr := "Never"
	if cl.ExpiryAt > 0 {
		expStr = time.UnixMilli(cl.ExpiryAt).Format("2006-01-02 15:04")
	} else if cl.ExpiryAt < 0 {
		expStr = fmt.Sprintf("%d days after first use", (-cl.ExpiryAt)/(86400*1000))
	}

	ibName := cl.InboundID
	if ib != nil {
		if ib.Remark != "" {
			ibName = ib.Remark
		} else {
			ibName = ib.Tag
		}
	}

	subURL := ""
	host := strings.TrimSpace(s.Settings["sub_base_url"])
	if host == "" {
		ph := strings.TrimSpace(s.Settings["public_host"])
		if ph != "" {
			host = "http://" + ph + w.app.cfg.BasePath + "/sub"
		}
	}
	if host != "" && cl.SubID != "" {
		subURL = strings.TrimRight(host, "/") + "/" + cl.SubID
	}

	msg := fmt.Sprintf(
		"👤 <b>Client:</b> <code>%s</code>\n"+
			"• <b>Inbound:</b> %s\n"+
			"• <b>Status:</b> %s\n"+
			"• <b>Used:</b> %s / %s\n"+
			"• <b>Expiry:</b> %s\n"+
			"• <b>UUID:</b> <code>%s</code>",
		cl.Email, ibName, status, tgFmtBytes(cl.Up+cl.Down), quota, expStr, cl.UUID,
	)
	if subURL != "" {
		msg += "\n• <b>Sub URL:</b>\n<code>" + subURL + "</code>"
	}

	kb := map[string]any{
		"inline_keyboard": [][]map[string]string{
			{
				{"text": toggleLabel, "callback_data": "cl:toggle:" + cl.ID},
				{"text": "🔄 Reset Traffic", "callback_data": "cl:reset:" + cl.ID},
			},
			{
				{"text": "📅 +30 Days", "callback_data": "cl:ext30:" + cl.ID},
				{"text": "🗑 Delete", "callback_data": "cl:del:" + cl.ID},
			},
			{
				{"text": "« Back to Clients", "callback_data": "menu:clients:0"},
			},
		},
	}
	_ = w.sendMessage(token, chatID, msg, kb)
}

func (w *tgBotWorker) quickCreateClient(token string, chatID int64, email string, gb int64, days int64) {
	s := w.app.st.Snapshot()
	if len(s.Inbounds) == 0 {
		_ = w.sendMessage(token, chatID, "❌ No inbound exists. Create an inbound first.", nil)
		return
	}
	targetIB := s.Inbounds[0]
	for _, ib := range s.Inbounds {
		if ib.Enable {
			targetIB = ib
			break
		}
	}
	var createdID string
	err := w.app.st.Update(func(st *store.State) error {
		for _, c := range st.Clients {
			if strings.EqualFold(c.Email, email) {
				return errEmailUsed
			}
		}
		var exp int64
		if days > 0 {
			exp = time.Now().Add(time.Duration(days) * 24 * time.Hour).UnixMilli()
		}
		cid, err := store.NewID()
		if err != nil {
			return err
		}
		subID, err := store.NewID()
		if err != nil {
			return err
		}
		var u [16]byte
		if _, err := rand.Read(u[:]); err != nil {
			return err
		}
		u[6] = (u[6] & 0x0f) | 0x40
		u[8] = (u[8] & 0x3f) | 0x80
		uuidStr := fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])

		cl := store.Client{
			ID:         cid,
			InboundID:  targetIB.ID,
			Email:      email,
			UUID:       uuidStr,
			SubID:      subID,
			Enable:     true,
			TotalBytes: gb * 1024 * 1024 * 1024,
			ExpiryAt:   exp,
			CreatedAt:  time.Now(),
		}
		createdID = cl.ID
		st.Clients = append(st.Clients, cl)
		return nil
	})
	if err != nil {
		_ = w.sendMessage(token, chatID, "❌ Error: "+err.Error(), nil)
		return
	}
	w.app.xr.Schedule()
	_ = w.sendMessage(token, chatID, "✅ Client created successfully!", nil)
	w.sendClientDetail(token, chatID, createdID)
}

func (a *App) testTelegramBot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token  string `json:"token"`
		ChatID string `json:"chat_id"`
	}
	if !decode(w, r, &req) {
		return
	}
	token := strings.TrimSpace(req.Token)
	rawChat := strings.TrimSpace(req.ChatID)
	if token == "" || rawChat == "" {
		fail(w, http.StatusBadRequest, "Both Bot Token and Admin Chat ID are required")
		return
	}
	var firstID int64
	for _, part := range strings.FieldsFunc(rawChat, func(r rune) bool {
		return r == ',' || r == ' ' || r == ';'
	}) {
		if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id != 0 {
			firstID = id
			break
		}
	}
	if firstID == 0 {
		fail(w, http.StatusBadRequest, "Invalid numeric Telegram Chat ID")
		return
	}

	worker := &tgBotWorker{app: a, client: &http.Client{Timeout: 12 * time.Second}}
	msg := "✅ <b>FastAsiaPanel Connected!</b>\n\n" +
		"Only your authorized Chat ID (<code>" + strconv.FormatInt(firstID, 10) + "</code>) is allowed to control this bot.\n" +
		"Send /menu to manage your panel."
	if err := worker.sendMessage(token, firstID, msg, mainMenuMarkup()); err != nil {
		fail(w, http.StatusBadRequest, "Telegram test failed: "+err.Error())
		return
	}
	reply(w, http.StatusOK, map[string]bool{"ok": true})
}

func tgFmtBytes(b int64) string {
	if b < 1024 {
		return fmt.Sprintf("%d B", b)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	val := float64(b)
	idx := -1
	for val >= 1024 && idx < len(units)-1 {
		val /= 1024
		idx++
	}
	return fmt.Sprintf("%.2f %s", val, units[idx])
}

type tgAlertTracker struct {
	mu           sync.Mutex
	quotaWarned  map[string]int64 // clientID -> lastResetAt
	quotaExhaust map[string]int64 // clientID -> lastResetAt
	expSoon      map[string]int64 // clientID -> expiryAt
	expDone      map[string]int64 // clientID -> expiryAt
	lastBackupAt time.Time
}

var tgAlerts = &tgAlertTracker{
	quotaWarned:  make(map[string]int64),
	quotaExhaust: make(map[string]int64),
	expSoon:      make(map[string]int64),
	expDone:      make(map[string]int64),
}

func (w *tgBotWorker) notifierLoop() {
	time.Sleep(15 * time.Second)
	ticker := time.NewTicker(2 * time.Minute)
	defer ticker.Stop()

	for {
		w.runScheduledChecks()
		<-ticker.C
	}
}

func (w *tgBotWorker) runScheduledChecks() {
	enabled, token, allowed := w.app.telegramConfig()
	if !enabled || token == "" || len(allowed) == 0 {
		return
	}

	s := w.app.st.Snapshot()
	notifyQuota := !strings.EqualFold(strings.TrimSpace(s.Settings["telegram_notify_quota"]), "false")
	notifyExpiry := !strings.EqualFold(strings.TrimSpace(s.Settings["telegram_notify_expiry"]), "false")
	dailyBackup := strings.EqualFold(strings.TrimSpace(s.Settings["telegram_daily_backup"]), "true")

	now := time.Now()
	nowMs := now.UnixMilli()
	soonMs := now.Add(24 * time.Hour).UnixMilli()

	// 1. Daily Database Backup (every 24h)
	if dailyBackup {
		tgAlerts.mu.Lock()
		due := tgAlerts.lastBackupAt.IsZero() || now.Sub(tgAlerts.lastBackupAt) >= 24*time.Hour
		if due {
			tgAlerts.lastBackupAt = now
		}
		tgAlerts.mu.Unlock()

		if due {
			for chatID := range allowed {
				_ = w.sendBackupDoc(token, chatID)
			}
		}
	}

	// 2. Client Quota & Expiry Alerts
	if !notifyQuota && !notifyExpiry {
		return
	}

	for _, c := range s.Clients {
		if !c.Enable {
			continue
		}

		// Quota checks (90% warning & 100% depleted)
		if notifyQuota && c.TotalBytes > 0 {
			used := c.Up + c.Down
			if used >= c.TotalBytes {
				tgAlerts.mu.Lock()
				already := tgAlerts.quotaExhaust[c.ID] == c.LastResetAt && tgAlerts.quotaExhaust[c.ID] != -1
				if !already {
					if c.LastResetAt == 0 {
						tgAlerts.quotaExhaust[c.ID] = 1
					} else {
						tgAlerts.quotaExhaust[c.ID] = c.LastResetAt
					}
				}
				tgAlerts.mu.Unlock()

				if !already {
					msg := fmt.Sprintf(
						"🚨 <b>Client Quota Exhausted (100%%)</b>\n\n"+
							"• <b>Client:</b> <code>%s</code>\n"+
							"• <b>Used:</b> %s / %s",
						c.Email, tgFmtBytes(used), tgFmtBytes(c.TotalBytes),
					)
					kb := map[string]any{
						"inline_keyboard": [][]map[string]string{
							{
								{"text": "🔄 Reset Traffic", "callback_data": "cl:reset:" + c.ID},
								{"text": "⏸ Disable", "callback_data": "cl:toggle:" + c.ID},
							},
						},
					}
					for chatID := range allowed {
						_ = w.sendMessage(token, chatID, msg, kb)
					}
				}
			} else if float64(used) >= float64(c.TotalBytes)*0.90 {
				tgAlerts.mu.Lock()
				marker := c.LastResetAt
				if marker == 0 {
					marker = 1
				}
				already := tgAlerts.quotaWarned[c.ID] == marker
				if !already {
					tgAlerts.quotaWarned[c.ID] = marker
				}
				tgAlerts.mu.Unlock()

				if !already {
					pct := int((float64(used) / float64(c.TotalBytes)) * 100)
					msg := fmt.Sprintf(
						"⚠️ <b>Client Quota Low (%d%%)</b>\n\n"+
							"• <b>Client:</b> <code>%s</code>\n"+
							"• <b>Used:</b> %s / %s",
						pct, c.Email, tgFmtBytes(used), tgFmtBytes(c.TotalBytes),
					)
					kb := map[string]any{
						"inline_keyboard": [][]map[string]string{
							{
								{"text": "🔄 Reset Traffic", "callback_data": "cl:reset:" + c.ID},
								{"text": "👤 View Client", "callback_data": "cl:view:" + c.ID},
							},
						},
					}
					for chatID := range allowed {
						_ = w.sendMessage(token, chatID, msg, kb)
					}
				}
			}
		}

		// Expiry checks (Expired & < 24h remaining)
		if notifyExpiry && c.ExpiryAt > 0 {
			if c.ExpiryAt <= nowMs {
				tgAlerts.mu.Lock()
				already := tgAlerts.expDone[c.ID] == c.ExpiryAt
				if !already {
					tgAlerts.expDone[c.ID] = c.ExpiryAt
				}
				tgAlerts.mu.Unlock()

				if !already {
					msg := fmt.Sprintf(
						"⏰ <b>Client Expired</b>\n\n"+
							"• <b>Client:</b> <code>%s</code>\n"+
							"• <b>Expired At:</b> %s",
						c.Email, time.UnixMilli(c.ExpiryAt).Format("2006-01-02 15:04"),
					)
					kb := map[string]any{
						"inline_keyboard": [][]map[string]string{
							{
								{"text": "📅 +30 Days", "callback_data": "cl:ext30:" + c.ID},
								{"text": "⏸ Disable", "callback_data": "cl:toggle:" + c.ID},
							},
						},
					}
					for chatID := range allowed {
						_ = w.sendMessage(token, chatID, msg, kb)
					}
				}
			} else if c.ExpiryAt <= soonMs {
				tgAlerts.mu.Lock()
				already := tgAlerts.expSoon[c.ID] == c.ExpiryAt
				if !already {
					tgAlerts.expSoon[c.ID] = c.ExpiryAt
				}
				tgAlerts.mu.Unlock()

				if !already {
					remHrs := int(time.Until(time.UnixMilli(c.ExpiryAt)).Hours())
					if remHrs < 1 {
						remHrs = 1
					}
					msg := fmt.Sprintf(
						"⏳ <b>Client Expiring Soon (~%dh left)</b>\n\n"+
							"• <b>Client:</b> <code>%s</code>\n"+
							"• <b>Expires At:</b> %s",
						remHrs, c.Email, time.UnixMilli(c.ExpiryAt).Format("2006-01-02 15:04"),
					)
					kb := map[string]any{
						"inline_keyboard": [][]map[string]string{
							{
								{"text": "📅 +30 Days", "callback_data": "cl:ext30:" + c.ID},
								{"text": "👤 View Client", "callback_data": "cl:view:" + c.ID},
							},
						},
					}
					for chatID := range allowed {
						_ = w.sendMessage(token, chatID, msg, kb)
					}
				}
			}
		}
	}
}
