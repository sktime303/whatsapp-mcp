package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type inboundWebhookPayload struct {
	MessageID         string   `json:"message_id"`
	ChatJID           string   `json:"chat_jid"`
	ChatName          string   `json:"chat_name"`
	IsGroup           bool     `json:"is_group"`
	SenderPhone       string   `json:"sender_phone"`
	SenderName        string   `json:"sender_name"`
	Text              string   `json:"text"`
	MediaType         string   `json:"media_type,omitempty"`
	MediaPath         string   `json:"media_path,omitempty"`
	Timestamp         string   `json:"timestamp"`
	QuotedMessageID   string   `json:"quoted_message_id,omitempty"`
	QuotedMessageText string   `json:"quoted_message_text,omitempty"`
	QuotedSenderPhone string   `json:"quoted_sender_phone,omitempty"`
	QuotedIsSelf      bool     `json:"quoted_is_self,omitempty"`
	MentionedPhones   []string `json:"mentioned_phones,omitempty"`
	MentionsSelf      bool     `json:"mentions_self,omitempty"`
}

// storeRelativePath names a downloaded file the way the receiver can use it:
// relative to the store root both containers mount. The absolute path here is
// the bridge's own (/bridge/store/...), which exists in no other container.
func storeRelativePath(absPath string) string {
	const marker = "/store/"
	if i := strings.Index(absPath, marker); i >= 0 {
		return absPath[i+len(marker):]
	}
	return strings.TrimPrefix(strings.TrimSpace(absPath), "/")
}

func ownAccountKeys(client *whatsmeow.Client) map[string]struct{} {
	keys := map[string]struct{}{}
	add := func(jid types.JID) {
		if jid.IsEmpty() {
			return
		}
		bare := jid.ToNonAD()
		keys[bare.String()] = struct{}{}
		if bare.User == "" {
			return
		}
		keys[bare.User] = struct{}{}
		if bare.Server == types.DefaultUserServer {
			if phone := normalizePhoneUser(bare.User); phone != "" {
				keys[phone] = struct{}{}
			}
		}
	}
	if client == nil || client.Store == nil {
		return keys
	}
	if client.Store.ID != nil {
		add(*client.Store.ID)
	}
	add(client.Store.GetLID())
	return keys
}

func inboundMentions(client *whatsmeow.Client, msg *waProto.Message) (phones []string, mentionsSelf bool) {
	ctx := messageContextInfo(msg)
	if ctx == nil || len(ctx.GetMentionedJID()) == 0 {
		return nil, false
	}
	own := ownAccountKeys(client)
	seen := map[string]struct{}{}
	for _, mentioned := range ctx.GetMentionedJID() {
		jid, err := types.ParseJID(mentioned)
		if err != nil {
			continue
		}
		bare := jid.ToNonAD()
		if _, ok := own[mentioned]; ok {
			mentionsSelf = true
		}
		if _, ok := own[bare.String()]; ok {
			mentionsSelf = true
		}
		if _, ok := own[bare.User]; ok {
			mentionsSelf = true
		}
		phone := jidUserToMentionPhone(client, jid)
		if phone == "" {
			continue
		}
		if bare.Server != types.DefaultUserServer && mentionDigitsLookLikeLID(phone) {
			continue
		}
		phone = normalizePhoneUser(phone)
		if phone == "" {
			continue
		}
		if _, ok := own[phone]; ok {
			mentionsSelf = true
		}
		if _, dup := seen[phone]; dup {
			continue
		}
		seen[phone] = struct{}{}
		phones = append(phones, phone)
	}
	return phones, mentionsSelf
}

func resolveSenderPhone(client *whatsmeow.Client, msg *events.Message) string {
	sender := msg.Info.Sender
	if sender.Server == types.DefaultUserServer {
		return sender.User
	}
	if !msg.Info.SenderAlt.IsEmpty() && msg.Info.SenderAlt.Server == types.DefaultUserServer {
		return msg.Info.SenderAlt.User
	}
	if client != nil && client.Store != nil && client.Store.LIDs != nil {
		if pn, err := client.Store.LIDs.GetPNForLID(context.Background(), sender); err == nil && !pn.IsEmpty() {
			return pn.User
		}
	}
	return sender.User
}

func participantPhone(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	jid, err := types.ParseJID(raw)
	if err != nil {
		return ""
	}
	return jid.User
}

func truncateQuotedText(text string, max int) string {
	text = strings.TrimSpace(text)
	if max <= 0 || len(text) <= max {
		return text
	}
	return text[:max] + "…"
}

func messageContextInfo(msg *waProto.Message) *waProto.ContextInfo {
	if msg == nil {
		return nil
	}
	if m := msg.GetExtendedTextMessage(); m != nil {
		return m.GetContextInfo()
	}
	if m := msg.GetImageMessage(); m != nil {
		return m.GetContextInfo()
	}
	if m := msg.GetVideoMessage(); m != nil {
		return m.GetContextInfo()
	}
	if m := msg.GetAudioMessage(); m != nil {
		return m.GetContextInfo()
	}
	if m := msg.GetDocumentMessage(); m != nil {
		return m.GetContextInfo()
	}
	if m := msg.GetStickerMessage(); m != nil {
		return m.GetContextInfo()
	}
	return nil
}

func quotedMessagePreview(quoted *waProto.Message) string {
	if quoted == nil {
		return ""
	}
	text := extractTextContent(quoted)
	if text != "" {
		return truncateQuotedText(text, 500)
	}
	mediaType, _, _, _, _, _, _ := extractMediaInfo(quoted)
	if mediaType != "" {
		return "[" + mediaType + "]"
	}
	return ""
}

// jidMatchesOwn reports whether a JID (PN or LID, with or without device) is
// one of this account's identities.
func jidMatchesOwn(client *whatsmeow.Client, raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	own := ownAccountKeys(client)
	if _, ok := own[raw]; ok {
		return true
	}
	if jid, err := types.ParseJID(raw); err == nil {
		bare := jid.ToNonAD()
		if _, ok := own[bare.String()]; ok {
			return true
		}
		if _, ok := own[bare.User]; ok {
			return true
		}
		if phone := normalizePhoneUser(bare.User); phone != "" {
			if _, ok := own[phone]; ok {
				return true
			}
		}
	}
	if phone := normalizePhoneUser(raw); phone != "" {
		if _, ok := own[phone]; ok {
			return true
		}
	}
	return false
}

// extractQuotedReply reads the message a reply points at: its id, a text
// preview, who wrote it, and whether it was one of our own messages. The
// context info carries the quote most of the time; the message store fills in
// what the phone left out — DM replies carry no Participant, some clients send
// the stanza id without the quoted body, and messages sent through /api/send
// are stored with is_from_me so a reply to them is recognisable.
func extractQuotedReply(client *whatsmeow.Client, store *MessageStore, msg *waProto.Message) (messageID, preview, senderPhone string, isSelf bool) {
	ctxInfo := messageContextInfo(msg)
	if ctxInfo == nil {
		return "", "", "", false
	}
	messageID = strings.TrimSpace(ctxInfo.GetStanzaID())
	if messageID == "" {
		return "", "", "", false
	}

	preview = quotedMessagePreview(ctxInfo.GetQuotedMessage())

	if participant := strings.TrimSpace(ctxInfo.GetParticipant()); participant != "" {
		isSelf = jidMatchesOwn(client, participant)
		if jid, err := types.ParseJID(participant); err == nil {
			senderPhone = jidUserToMentionPhone(client, jid)
			if senderPhone == "" {
				senderPhone = jid.User
			}
		} else {
			senderPhone = participantPhone(participant)
		}
	}

	if store != nil {
		if stored, ok := store.LookupMessage(messageID); ok {
			if preview == "" && strings.TrimSpace(stored.Content) != "" {
				preview = truncateQuotedText(stored.Content, 500)
			}
			if stored.IsFromMe {
				isSelf = true
			}
			if senderPhone == "" && !stored.IsFromMe && strings.TrimSpace(stored.Sender) != "" {
				senderPhone = normalizePhoneUser(stored.Sender)
			}
		}
	}

	return messageID, preview, senderPhone, isSelf
}

func postInboundWebhook(client *whatsmeow.Client, messageStore *MessageStore, msg *events.Message, chatJID, chatName, text, mediaType string) {
	url := strings.TrimSpace(os.Getenv("WHATSAPP_INBOUND_WEBHOOK_URL"))
	if url == "" {
		return
	}
	if msg.Info.IsFromMe {
		return
	}
	if strings.TrimSpace(text) == "" && strings.TrimSpace(mediaType) == "" {
		return
	}

	text = normalizeInboundMentionText(client, msg.Message, text)

	// A captioned photo/video/document would otherwise reach the agent as
	// caption text alone, with media_type set but no file. Download it the
	// same way the /download endpoint does and name the store-relative path in
	// both the text (a hint the agent can read) and media_path (the field the
	// receiver resolves against the store it mounts). A failed download must
	// never drop the message — it degrades to a note in the text.
	mediaPath := ""
	switch mediaType {
	case "image", "video", "document":
		ok, _, _, absPath, derr := downloadMedia(client, messageStore, msg.Info.ID, chatJID)
		if ok && derr == nil && absPath != "" {
			mediaPath = storeRelativePath(absPath)
			text = strings.TrimSpace(text + "\n[" + mediaType + " attached: " + mediaPath + "]")
		} else {
			if derr != nil {
				fmt.Printf("Inbound media download failed for %s: %v\n", msg.Info.ID, derr)
			}
			text = strings.TrimSpace(text + "\n[" + mediaType + " could not be downloaded]")
		}
	}

	senderPhone := resolveSenderPhone(client, msg)
	senderName := strings.TrimSpace(msg.Info.PushName)
	if senderName == "" || senderName == "-" {
		senderName = chatName
	}

	quotedID, quotedText, quotedSender, quotedIsSelf := extractQuotedReply(client, messageStore, msg.Message)
	mentionedPhones, mentionsSelf := inboundMentions(client, msg.Message)

	isGroup := strings.HasSuffix(chatJID, "@g.us")
	payload := inboundWebhookPayload{
		MessageID:         msg.Info.ID,
		ChatJID:           chatJID,
		ChatName:          chatName,
		IsGroup:           isGroup,
		SenderPhone:       senderPhone,
		SenderName:        senderName,
		Text:              text,
		MediaType:         mediaType,
		MediaPath:         mediaPath,
		Timestamp:         msg.Info.Timestamp.UTC().Format(time.RFC3339),
		QuotedMessageID:   quotedID,
		QuotedMessageText: quotedText,
		QuotedSenderPhone: quotedSender,
		QuotedIsSelf:      quotedIsSelf,
		MentionedPhones:   mentionedPhones,
		MentionsSelf:      mentionsSelf,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return
	}

	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(os.Getenv("HIKARI_INBOUND_WEBHOOK_KEY")); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Do(req)
	if err != nil {
		fmt.Printf("Inbound webhook error: %v\n", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(resp.Body)
		fmt.Printf("Inbound webhook failed: %d %s\n", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
}
