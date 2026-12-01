package main

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const (
	mentionPhoneMinDigits = 10
	mentionPhoneMaxDigits = 13
)

func mentionDigitsLookLikeLID(digits string) bool {
	return len(digits) > mentionPhoneMaxDigits
}

func normalizeMentionPhone(raw string) (string, error) {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if raw == "" {
		return "", fmt.Errorf("empty mention")
	}
	if strings.Contains(raw, "@") {
		jid, err := types.ParseJID(raw)
		if err != nil {
			return "", fmt.Errorf("invalid mention JID %q: %v", raw, err)
		}
		if jid.Server == types.HiddenUserServer || jid.Server == types.HostedLIDServer {
			return "", fmt.Errorf("mentions must be E.164 phone numbers, not LID (%s)", raw)
		}
		if jid.Server != types.DefaultUserServer {
			return "", fmt.Errorf("mentions must be phone numbers, not %s", raw)
		}
		raw = jid.User
	}
	phone := normalizePhoneUser(raw)
	if phone == "" {
		return "", fmt.Errorf("empty mention phone")
	}
	if len(phone) < mentionPhoneMinDigits {
		return "", fmt.Errorf("mention phone too short (%s)", raw)
	}
	if mentionDigitsLookLikeLID(phone) {
		return "", fmt.Errorf("mention looks like WhatsApp LID, use E.164 phone instead (%s)", raw)
	}
	return phone, nil
}

func resolveMentionSendJID(client *whatsmeow.Client, phone string) (types.JID, error) {
	pn := types.NewJID(phone, types.DefaultUserServer)
	if client != nil && client.Store != nil && client.Store.LIDs != nil {
		if lid, err := client.Store.LIDs.GetLIDForPN(context.Background(), pn); err == nil && !lid.IsEmpty() {
			return lid.ToNonAD(), nil
		}
	}
	return pn.ToNonAD(), nil
}

var mentionAtPhoneRe = regexp.MustCompile(`@(\d{10,13})\b`)

type resolvedMention struct {
	raw   string
	phone string
	jid   types.JID
}

func mentionTokenCandidates(phone, raw string) []string {
	seen := make(map[string]struct{}, 4)
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(strings.TrimPrefix(s, "@"))
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	add(phone)
	add(raw)
	add(digitsOnly(raw))
	if len(phone) >= 12 && strings.HasPrefix(phone, "91") {
		add(phone[2:])
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

func messageContainsMentionToken(message, phone, raw string) bool {
	message = strings.TrimSpace(message)
	for _, token := range mentionTokenCandidates(phone, raw) {
		if strings.Contains(message, "@"+token) {
			return true
		}
	}
	return false
}

func phonesInMessageText(message string) []string {
	matches := mentionAtPhoneRe.FindAllStringSubmatch(message, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		phone, err := normalizeMentionPhone(m[1])
		if err != nil {
			continue
		}
		if _, dup := seen[phone]; dup {
			continue
		}
		seen[phone] = struct{}{}
		out = append(out, phone)
	}
	return out
}

func rewriteOutboundMentionText(message string, mentions []resolvedMention) string {
	out := message
	for _, m := range mentions {
		token := m.jid.User
		if token == "" {
			continue
		}
		for _, candidate := range mentionTokenCandidates(m.phone, m.raw) {
			if candidate == token {
				continue
			}
			out = strings.ReplaceAll(out, "@"+candidate, "@"+token)
		}
	}
	return out
}

func resolveMentions(client *whatsmeow.Client, message string, mentions []string) ([]resolvedMention, error) {
	if len(mentions) == 0 {
		mentions = phonesInMessageText(message)
	}
	if len(mentions) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(mentions))
	out := make([]resolvedMention, 0, len(mentions))
	for _, raw := range mentions {
		phone, err := normalizeMentionPhone(raw)
		if err != nil {
			return nil, err
		}
		if !messageContainsMentionToken(message, phone, raw) {
			return nil, fmt.Errorf("message text must include @%s for mention %q", phone, strings.TrimSpace(raw))
		}
		jid, err := resolveMentionSendJID(client, phone)
		if err != nil {
			return nil, err
		}
		key := jid.String()
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, resolvedMention{raw: raw, phone: phone, jid: jid})
	}
	return out, nil
}

func setTextWithMentions(client *whatsmeow.Client, msg *waProto.Message, message string, mentions []string) error {
	resolved, err := resolveMentions(client, message, mentions)
	if err != nil {
		return err
	}
	if len(resolved) == 0 {
		msg.Conversation = proto.String(message)
		return nil
	}
	text := rewriteOutboundMentionText(message, resolved)
	jids := make([]string, 0, len(resolved))
	for _, item := range resolved {
		jids = append(jids, item.jid.String())
	}
	msg.ExtendedTextMessage = &waProto.ExtendedTextMessage{
		Text: proto.String(text),
		ContextInfo: &waProto.ContextInfo{
			MentionedJID: jids,
		},
	}
	return nil
}

func jidUserToMentionPhone(client *whatsmeow.Client, jid types.JID) string {
	if jid.Server == types.DefaultUserServer {
		return jid.User
	}
	if client != nil && client.Store != nil && client.Store.LIDs != nil {
		if pn, err := client.Store.LIDs.GetPNForLID(context.Background(), jid); err == nil && !pn.IsEmpty() {
			return pn.User
		}
	}
	return jid.User
}

func normalizeInboundMentionText(client *whatsmeow.Client, msg *waProto.Message, text string) string {
	ctx := messageContextInfo(msg)
	if ctx == nil || len(ctx.MentionedJID) == 0 {
		return text
	}
	out := text
	for _, mentioned := range ctx.MentionedJID {
		jid, err := types.ParseJID(mentioned)
		if err != nil {
			continue
		}
		phone := jidUserToMentionPhone(client, jid)
		if phone == "" || phone == jid.User {
			continue
		}
		out = strings.ReplaceAll(out, "@"+jid.User, "@"+phone)
	}
	return out
}
