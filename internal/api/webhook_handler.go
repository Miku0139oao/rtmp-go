package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/db"
)

const (
	maxWebhooks      = 32
	maxWebhookSecret = 256
)

// WebhookView is the API representation of an alert webhook. URL, Secret and
// BotToken are always masked; the full values never leave the server.
type WebhookView struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	URL       string    `json:"url"`
	Secret    string    `json:"secret"`
	HasSecret bool      `json:"has_secret"`
	BotToken  string    `json:"bot_token"`
	ChatID    string    `json:"chat_id"`
	Events    []string  `json:"events"`
	IsEnabled bool      `json:"is_enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// maskWebhookURL keeps the scheme and host (useful for identifying the
// destination) and masks the whole path and query, which usually carry the
// webhook token.
func maskWebhookURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "••••••••"
	}
	return u.Scheme + "://" + u.Host + "/••••••••"
}

func webhookView(w *db.AlertWebhook) WebhookView {
	events := make([]string, len(w.Events))
	copy(events, w.Events)
	v := WebhookView{
		ID:        w.ID,
		Name:      w.Name,
		Kind:      w.Kind,
		Events:    events,
		IsEnabled: w.IsEnabled,
		CreatedAt: w.CreatedAt,
		UpdatedAt: w.UpdatedAt,
	}
	switch w.Kind {
	case alert.KindGeneric:
		v.URL = maskWebhookURL(w.URL)
		v.Secret = MaskSecret(w.Secret)
		v.HasSecret = w.Secret != ""
	case alert.KindDiscord:
		v.URL = maskWebhookURL(w.URL)
	case alert.KindTelegram:
		v.BotToken = MaskSecret(w.BotToken)
		v.ChatID = w.ChatID
	}
	return v
}

// normalizeWebhookEvents validates names against the subscribable events and
// returns them deduplicated in canonical order.
func normalizeWebhookEvents(in []string) ([]string, string) {
	allowed := make(map[string]bool, len(alert.AllEvents))
	for _, ev := range alert.AllEvents {
		allowed[ev] = true
	}
	want := make(map[string]bool, len(in))
	for _, ev := range in {
		if !allowed[ev] {
			return nil, "events must be a subset of: " + strings.Join(alert.AllEvents, ", ")
		}
		want[ev] = true
	}
	out := make([]string, 0, len(want))
	for _, ev := range alert.AllEvents {
		if want[ev] {
			out = append(out, ev)
		}
	}
	return out, ""
}

func validateWebhookName(name string) string {
	if n := utf8.RuneCountInString(name); n < 1 || n > 64 {
		return "name must be 1-64 characters"
	}
	return ""
}

func validateWebhookSecret(secret string) string {
	if len(secret) > maxWebhookSecret {
		return "secret must be at most 256 characters"
	}
	if strings.ContainsAny(secret, "\r\n\t") {
		return "secret contains invalid characters"
	}
	return ""
}

func (rt *Router) validateWebhookURL(raw string) string {
	if err := alert.ValidateURL(raw, rt.opts.AlertAllowPrivateNetworks); err != nil {
		return err.Error()
	}
	return ""
}

func (rt *Router) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	webhooks, err := rt.db.ListWebhooks(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to list webhooks")
		return
	}
	views := make([]WebhookView, 0, len(webhooks))
	for i := range webhooks {
		views = append(views, webhookView(&webhooks[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"webhooks": views})
}

func (rt *Router) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string   `json:"name"`
		Kind      string   `json:"kind"`
		URL       string   `json:"url"`
		Secret    string   `json:"secret"`
		BotToken  string   `json:"bot_token"`
		ChatID    string   `json:"chat_id"`
		Events    []string `json:"events"`
		IsEnabled *bool    `json:"is_enabled"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	rawURL := strings.TrimSpace(req.URL)
	secret := req.Secret
	botToken := strings.TrimSpace(req.BotToken)
	chatID := strings.TrimSpace(req.ChatID)

	if msg := validateWebhookName(name); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if !alert.IsValidKind(kind) {
		writeErr(w, http.StatusBadRequest, "kind must be one of generic, discord, telegram")
		return
	}
	switch kind {
	case alert.KindGeneric:
		if botToken != "" || chatID != "" {
			writeErr(w, http.StatusBadRequest, "bot_token and chat_id are only valid for telegram webhooks")
			return
		}
		if msg := rt.validateWebhookURL(rawURL); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		if msg := validateWebhookSecret(secret); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
	case alert.KindDiscord:
		if secret != "" {
			writeErr(w, http.StatusBadRequest, "secret is only valid for generic webhooks")
			return
		}
		if botToken != "" || chatID != "" {
			writeErr(w, http.StatusBadRequest, "bot_token and chat_id are only valid for telegram webhooks")
			return
		}
		if msg := rt.validateWebhookURL(rawURL); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
	case alert.KindTelegram:
		if rawURL != "" || secret != "" {
			writeErr(w, http.StatusBadRequest, "url and secret are not valid for telegram webhooks")
			return
		}
		if err := alert.ValidateTelegramBotToken(botToken); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := alert.ValidateTelegramChatID(chatID); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	// Events omitted (JSON null) defaults to all events; an explicit [] means
	// "subscribed to nothing".
	events := append([]string(nil), alert.AllEvents...)
	if req.Events != nil {
		normalized, msg := normalizeWebhookEvents(req.Events)
		if msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		events = normalized
	}
	enabled := true
	if req.IsEnabled != nil {
		enabled = *req.IsEnabled
	}
	wh := &db.AlertWebhook{
		Name:      name,
		Kind:      kind,
		URL:       rawURL,
		Secret:    secret,
		BotToken:  botToken,
		ChatID:    chatID,
		Events:    events,
		IsEnabled: enabled,
	}

	rt.webhookMu.Lock()
	defer rt.webhookMu.Unlock()
	count, err := rt.db.CountWebhooks(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to create webhook")
		return
	}
	if count >= maxWebhooks {
		writeErr(w, http.StatusBadRequest, "maximum of 32 webhooks reached")
		return
	}
	created, err := rt.db.CreateWebhook(r.Context(), wh)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to create webhook")
		return
	}
	auditSetTarget(r, created.ID, created.Name)
	auditSetDetail(r, map[string]any{"kind": created.Kind})
	writeJSON(w, http.StatusCreated, map[string]any{"webhook": webhookView(created)})
}

func (rt *Router) handleUpdateWebhook(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	var req struct {
		Kind        *string   `json:"kind"`
		Name        *string   `json:"name"`
		URL         *string   `json:"url"`
		Secret      *string   `json:"secret"`
		BotToken    *string   `json:"bot_token"`
		ChatID      *string   `json:"chat_id"`
		Events      *[]string `json:"events"`
		IsEnabled   *bool     `json:"is_enabled"`
		ClearSecret *bool     `json:"clear_secret"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rt.webhookMu.Lock()
	defer rt.webhookMu.Unlock()
	wh, err := rt.db.GetWebhook(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "webhook not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load webhook")
		return
	}
	auditSetTarget(r, wh.ID, wh.Name)
	if req.Kind != nil && strings.TrimSpace(*req.Kind) != "" {
		if strings.ToLower(strings.TrimSpace(*req.Kind)) != wh.Kind {
			writeErr(w, http.StatusBadRequest, "kind cannot be changed; create a new webhook instead")
			return
		}
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if msg := validateWebhookName(name); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		wh.Name = name
	}
	if req.URL != nil {
		rawURL := strings.TrimSpace(*req.URL)
		if rawURL != "" {
			if wh.Kind == alert.KindTelegram {
				writeErr(w, http.StatusBadRequest, "url is not valid for telegram webhooks")
				return
			}
			if msg := rt.validateWebhookURL(rawURL); msg != "" {
				writeErr(w, http.StatusBadRequest, msg)
				return
			}
			wh.URL = rawURL
		}
	}
	if req.ClearSecret != nil && *req.ClearSecret {
		if wh.Kind != alert.KindGeneric {
			writeErr(w, http.StatusBadRequest, "clear_secret is only valid for generic webhooks")
			return
		}
		wh.Secret = ""
	} else if req.Secret != nil && *req.Secret != "" {
		if wh.Kind != alert.KindGeneric {
			writeErr(w, http.StatusBadRequest, "secret is only valid for generic webhooks")
			return
		}
		if msg := validateWebhookSecret(*req.Secret); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		wh.Secret = *req.Secret
	}
	if req.BotToken != nil {
		botToken := strings.TrimSpace(*req.BotToken)
		if botToken != "" {
			if wh.Kind != alert.KindTelegram {
				writeErr(w, http.StatusBadRequest, "bot_token is only valid for telegram webhooks")
				return
			}
			if err := alert.ValidateTelegramBotToken(botToken); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			wh.BotToken = botToken
		}
	}
	if req.ChatID != nil {
		chatID := strings.TrimSpace(*req.ChatID)
		if chatID != "" {
			if wh.Kind != alert.KindTelegram {
				writeErr(w, http.StatusBadRequest, "chat_id is only valid for telegram webhooks")
				return
			}
			if err := alert.ValidateTelegramChatID(chatID); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			wh.ChatID = chatID
		}
	}
	if req.Events != nil {
		normalized, msg := normalizeWebhookEvents(*req.Events)
		if msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		wh.Events = normalized
	}
	if req.IsEnabled != nil {
		wh.IsEnabled = *req.IsEnabled
	}
	updated, err := rt.db.UpdateWebhook(r.Context(), wh)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "webhook not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to update webhook")
		return
	}
	fields := make([]string, 0, 7)
	if req.Name != nil {
		fields = append(fields, "name")
	}
	if req.URL != nil {
		fields = append(fields, "url")
	}
	if req.Secret != nil || req.ClearSecret != nil {
		fields = append(fields, "secret")
	}
	if req.BotToken != nil {
		fields = append(fields, "bot_token")
	}
	if req.ChatID != nil {
		fields = append(fields, "chat_id")
	}
	if req.Events != nil {
		fields = append(fields, "events")
	}
	if req.IsEnabled != nil {
		fields = append(fields, "is_enabled")
	}
	auditSetTarget(r, updated.ID, updated.Name)
	auditSetDetail(r, map[string]any{"fields": fields})
	writeJSON(w, http.StatusOK, map[string]any{"webhook": webhookView(updated)})
}

func (rt *Router) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	rt.webhookMu.Lock()
	defer rt.webhookMu.Unlock()
	wh, err := rt.db.GetWebhook(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "webhook not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to delete webhook")
		return
	}
	auditSetTarget(r, wh.ID, wh.Name)
	if err := rt.db.DeleteWebhook(r.Context(), id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "webhook not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to delete webhook")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (rt *Router) handleTestWebhook(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid webhook id")
		return
	}
	wh, err := rt.db.GetWebhook(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "webhook not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to load webhook")
		return
	}
	auditSetTarget(r, wh.ID, wh.Name)
	if rt.alerts == nil {
		writeErr(w, http.StatusServiceUnavailable, "alerting is not configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := rt.alerts.SendTest(ctx, *wh); err != nil {
		writeErr(w, http.StatusBadGateway, "test notification failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
