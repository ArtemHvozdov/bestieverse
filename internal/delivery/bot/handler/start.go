package handler

import (
	"github.com/ArtemHvozdov/bestieverse.git/internal/config"
	"github.com/ArtemHvozdov/bestieverse.git/internal/delivery/bot/keyboard"
	"github.com/ArtemHvozdov/bestieverse.git/pkg/formatter"
	"github.com/ArtemHvozdov/bestieverse.git/pkg/logger"
	"github.com/rs/zerolog"
	tele "gopkg.in/telebot.v3"
)

// StartHandler handles the /start command.
type StartHandler struct {
	cfg *config.Config
	log zerolog.Logger
}

func NewStartHandler(cfg *config.Config, log zerolog.Logger) *StartHandler {
	return &StartHandler{cfg: cfg, log: log}
}

// OnStart sends the launch instruction in a private chat. Group chats are ignored.
func (h *StartHandler) OnStart(c tele.Context) error {
	chat := c.Chat()
	if chat == nil || chat.Type != tele.ChatPrivate {
		return nil
	}

	opts := []interface{}{formatter.ParseMode}
	// Telegram rejects the whole message if a URL button has an empty URL.
	if url := h.cfg.Support.TelegramURL; url != "" {
		opts = append(opts, keyboard.SupportKeyboard(url))
	}

	if err := c.Send(h.cfg.Messages.BotMessageStart, opts...); err != nil {
		h.log.Error().Err(err).Str("chat", logger.ChatValue(chat.ID, chat.Title)).Msg("start: send instruction")
	}
	return nil
}
