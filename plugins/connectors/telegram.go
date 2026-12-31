package connectors

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
	"github.com/segz7448/novabase/tools/router"
)

var telegramToken = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{20,100}$`)

type telegramConfig struct {
	Token  string `json:"token"`
	ChatID string `json:"chatId"`
}

func (c *telegramConfig) valid() bool {
	c.Token = strings.TrimSpace(c.Token)
	id, err := strconv.ParseInt(strings.TrimSpace(c.ChatID), 10, 64)
	c.ChatID = strconv.FormatInt(id, 10)
	return err == nil && id != 0 && telegramToken.MatchString(c.Token)
}

func (p *service) bindTelegram(g *router.RouterGroup[*core.RequestEvent]) {
	g.PUT("/telegram", func(e *core.RequestEvent) error {
		var in telegramConfig
		if err := e.BindBody(&in); err != nil || !in.valid() {
			return e.BadRequestError("Enter a bot token and numeric chat ID.", nil)
		}
		if p.vault.aead == nil {
			return connectorError(e, errKey)
		}
		if err := p.telegram(e.Request.Context(), in, "getChat", ""); err != nil {
			return connectorError(e, err)
		}
		if err := p.vault.save(e.App, "telegram", in); err != nil {
			return connectorError(e, err)
		}
		audit.Write(e.App, "update", "_connector:telegram", "telegram", e.Auth.Id, "superuser", e.RealIP(), nil)
		return e.NoContent(http.StatusNoContent)
	})
	g.DELETE("/telegram", remove("telegram"))
	g.POST("/telegram/test", func(e *core.RequestEvent) error {
		if err := SendTelegram(e.Request.Context(), e.App, "NovaBase connector test."); err != nil {
			return connectorError(e, err)
		}
		return e.JSON(http.StatusOK, map[string]any{"accepted": true})
	})
}

// SendTelegram sends a plain-text message to the chat selected by a superuser.
// Call after commit (or from a job). It never retries on its own: the provider
// may already have accepted a request when the caller loses its response.
func SendTelegram(ctx context.Context, app core.App, text string) error {
	if strings.TrimSpace(text) == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > 4096 {
		return errProvider
	}
	p, ok := app.Store().Get(storeKey).(*service)
	if !ok || !p.initialized.Load() {
		return errNotConfigured
	}
	var c telegramConfig
	if err := p.vault.read(app, "telegram", &c); err != nil {
		return err
	}
	if !c.valid() {
		return errDecrypt
	}
	return p.telegram(ctx, c, "sendMessage", text)
}

func (p *service) telegram(ctx context.Context, c telegramConfig, method, text string) error {
	chatID, err := strconv.ParseInt(c.ChatID, 10, 64)
	if err != nil {
		return errProvider
	}
	body := struct {
		ChatID         int64  `json:"chat_id"`
		Text           string `json:"text,omitempty"`
		DisablePreview *struct {
			Disabled bool `json:"is_disabled"`
		} `json:"link_preview_options,omitempty"`
	}{ChatID: chatID, Text: text}
	if method == "sendMessage" {
		body.DisablePreview = &struct {
			Disabled bool `json:"is_disabled"`
		}{true}
	}
	var result struct {
		OK     bool `json:"ok"`
		Result struct {
			ID        int64 `json:"id"`
			MessageID int64 `json:"message_id"`
			Chat      struct {
				ID int64 `json:"id"`
			} `json:"chat"`
		} `json:"result"`
	}
	if err := p.postJSON(ctx, "https://api.telegram.org/bot"+c.Token+"/"+method, body, nil, &result); err != nil || !result.OK {
		return errProvider
	}
	if method == "getChat" && result.Result.ID != chatID || method == "sendMessage" && (result.Result.MessageID <= 0 || result.Result.Chat.ID != chatID) {
		return errProvider
	}
	return nil
}
