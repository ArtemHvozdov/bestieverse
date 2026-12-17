package handler

import (
	"testing"

	"github.com/ArtemHvozdov/bestieverse.git/internal/config"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tele "gopkg.in/telebot.v3"
)

// startContext implements only the tele.Context methods used by StartHandler.
type startContext struct {
	tele.Context
	chat *tele.Chat
	sent []interface{}
	opts []interface{}
}

func (c *startContext) Chat() *tele.Chat { return c.chat }

func (c *startContext) Send(what interface{}, opts ...interface{}) error {
	c.sent = append(c.sent, what)
	c.opts = opts
	return nil
}

func TestStartHandler_OnStart(t *testing.T) {
	tests := []struct {
		name        string
		chatType    tele.ChatType
		supportURL  string
		wantSent    bool
		wantSupport bool
	}{
		{"private chat", tele.ChatPrivate, "https://t.me/support", true, true},
		{"private chat without support url", tele.ChatPrivate, "", true, false},
		{"group", tele.ChatGroup, "https://t.me/support", false, false},
		{"supergroup", tele.ChatSuperGroup, "https://t.me/support", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Messages.BotMessageStart = "start message"
			cfg.Support.TelegramURL = tt.supportURL
			c := &startContext{chat: &tele.Chat{ID: 1, Type: tt.chatType}}

			require.NoError(t, NewStartHandler(cfg, zerolog.Nop()).OnStart(c))

			if !tt.wantSent {
				assert.Empty(t, c.sent)
				return
			}
			assert.Equal(t, []interface{}{"start message"}, c.sent)
			assert.Contains(t, c.opts, tele.ModeHTML)

			var markup *tele.ReplyMarkup
			for _, o := range c.opts {
				if m, ok := o.(*tele.ReplyMarkup); ok {
					markup = m
				}
			}
			if !tt.wantSupport {
				assert.Nil(t, markup)
				return
			}
			require.NotNil(t, markup)
			assert.Equal(t, tt.supportURL, markup.InlineKeyboard[0][0].URL)
		})
	}
}
