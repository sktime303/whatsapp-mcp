package main

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

func digitsOnly(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func normalizePhoneUser(raw string) string {
	digits := digitsOnly(raw)
	if len(digits) == 10 {
		return "91" + digits
	}
	return digits
}

func parseRecipientJID(raw string) (types.JID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return types.EmptyJID, fmt.Errorf("empty recipient")
	}
	if strings.Contains(raw, "@") {
		return types.ParseJID(raw)
	}
	user := normalizePhoneUser(raw)
	if user == "" {
		return types.EmptyJID, fmt.Errorf("empty recipient")
	}
	return types.NewJID(user, types.DefaultUserServer), nil
}

func resolveSendJID(client *whatsmeow.Client, raw string) (types.JID, error) {
	jid, err := parseRecipientJID(raw)
	if err != nil {
		return types.EmptyJID, err
	}
	if jid.Server != types.DefaultUserServer {
		return jid, nil
	}
	if client != nil && client.Store != nil && client.Store.LIDs != nil {
		if lid, lidErr := client.Store.LIDs.GetLIDForPN(context.Background(), jid); lidErr == nil && !lid.IsEmpty() {
			return lid, nil
		}
	}
	return jid, nil
}
