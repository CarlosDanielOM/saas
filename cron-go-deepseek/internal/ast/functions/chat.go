package functions

import (
	"dimacron/internal/ast"
)

func registerChat(r *ast.Registry, deps Adapters) error {
	if err := chatRegisterChatFunctions(r, deps); err != nil {
		return err
	}
	if err := chatRegisterTriggerFunctions(r, deps); err != nil {
		return err
	}
	if err := chatRegisterEventsubFunctions(r, deps); err != nil {
		return err
	}
	if err := chatRegisterTTSFunctions(r, deps); err != nil {
		return err
	}
	return nil
}

func chatRegisterChatFunctions(r *ast.Registry, _ Adapters) error {
	announceMetadata := ast.FunctionMeta{
		Description:  "Sends a Twitch announcement. Optional first word selects blue, green, orange, purple or primary; default primary. Message must be 1-500 characters. Returns the message for normal delivery if the announcement fails.",
		Syntax:       "announce [color] message",
		Category:     "chat",
		Examples:     []string{"announce Welcome everyone!", "announce purple Five minutes left!"},
		MinUserLevel: 7,
		Keywords:     []string{"announcement", "announce", "anuncio"},
	}
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "announce",
			handler: chatAnnounceHandler,
			meta:    announceMetadata,
		},
		{
			name:    "announcement",
			handler: chatAnnounceHandler,
			meta:    chatWithAlias(announceMetadata, "announce"),
		},
		{
			name:    "shoutout",
			handler: chatShoutoutHandler,
			meta: ast.FunctionMeta{
				Description:  "Sends only a native Twitch shoutout to the target login (optional @). Missing or invalid targets do nothing.",
				Syntax:       "shoutout target",
				Category:     "chat",
				Examples:     []string{"shoutout streamer"},
				MinUserLevel: 7,
				Keywords:     []string{"shoutout", "twitch shoutout", "recomendar canal"},
			},
		},
		{
			name:    "chat.announcement",
			handler: chatAnnounceHandler,
			meta:    chatWithAlias(announceMetadata, "announce"),
		},
		{
			name:    "chat.send",
			handler: chatChatSendHandler,
			meta: ast.FunctionMeta{
				Description: "Sends a message to chat as the bot.",
				Syntax:      "chat.send message",
				Category:    "chat",
				Examples:    []string{"chat.send Hello everyone!"},
				Keywords:    []string{"send message", "say", "enviar mensaje", "decir en chat", "hablar"},
			},
		},
	}
	for _, fn := range functions {
		if err := r.Register(fn.name, fn.handler, fn.meta); err != nil {
			return err
		}
	}
	return nil
}

func chatWithAlias(meta ast.FunctionMeta, aliasOf string) ast.FunctionMeta {
	meta.Examples = append([]string(nil), meta.Examples...)
	meta.Keywords = append([]string(nil), meta.Keywords...)
	meta.Surfaces = append([]string(nil), meta.Surfaces...)
	meta.AliasOf = aliasOf
	return meta
}
