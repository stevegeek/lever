package agent

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/stevegeek/lever/internal/httpjson"
	"github.com/stevegeek/lever/internal/wire"
)

// contacts and chat_send: the broker decides from the mTLS caller whom it
// may write to and stores the message itself, so these tools only pass the
// arguments on and return the broker's JSON.

const contactsDescription = "List the people you may write to with chat_send: every login you share a web chat with, " +
	"with its tier (operator or contact), when it last wrote to you, whether you may send now (can_send, next_allowed_at), " +
	"and for a contact how many unanswered messages you have started (open) of the most allowed (max_open)."

const chatSendDescription = "Send one message to a person's web chat. to is their login: for an answer, the login message_verify returned; " +
	"otherwise a login from contacts(). The text goes to their chat as it is, in one step. " +
	"Refusals: not-allowed, limit, rate, too-long, empty, bad-text, unavailable."

// chatToolSchemas are plain top-level objects with no combinator.
func chatToolSchemas(strProp func(string) map[string]any) []any {
	return []any{
		map[string]any{"name": "contacts", "description": contactsDescription,
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
		map[string]any{"name": "chat_send", "description": chatSendDescription,
			"inputSchema": map[string]any{"type": "object", "required": []string{"to", "text"},
				"properties": map[string]any{
					"to":   strProp("the person's login, exactly as message_verify or contacts() gave it"),
					"text": strProp("the whole message, exactly as it will be shown"),
				}}},
	}
}

func contactsTool(s *MCPServer, ctx context.Context, _ map[string]string) (string, error) {
	var raw json.RawMessage
	if err := httpjson.Post(ctx, s.client, s.brokerURL+wire.PathContacts, struct{}{}, &raw); err != nil {
		return "", err
	}
	return string(raw), nil
}

// chatSendTool passes to and text to the broker and returns its answer. A
// refusal is a normal result.
func chatSendTool(s *MCPServer, ctx context.Context, args map[string]string) (string, error) {
	// to goes untrimmed: the broker compares exactly, so " c@x" is
	// not-allowed rather than a guess.
	to, text := args["to"], args["text"]
	if to == "" || text == "" {
		return "", invalidParams{errors.New(`"to" and "text" are required`)}
	}
	var raw json.RawMessage
	if err := httpjson.Post(ctx, s.client, s.brokerURL+wire.PathChatSend, wire.ChatSendRequest{To: to, Text: text}, &raw); err != nil {
		return "", err
	}
	return string(raw), nil
}
