package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

type ReactMessageRequest struct {
	Chat      string `json:"chat"`
	MessageID string `json:"message_id"`
	Sender    string `json:"sender,omitempty"`
	Emoji     string `json:"emoji"`
}

type ReactMessageResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

func resolveJID(raw string) (types.JID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return types.EmptyJID, fmt.Errorf("empty JID")
	}
	if strings.Contains(raw, "@") {
		return types.ParseJID(raw)
	}
	return types.JID{User: raw, Server: types.DefaultUserServer}, nil
}

func sendWhatsAppReaction(client *whatsmeow.Client, chatRaw, senderRaw, messageID, emoji string) (bool, string) {
	if !client.IsConnected() {
		return false, "Not connected to WhatsApp"
	}

	emoji = strings.TrimSpace(emoji)
	if emoji == "" {
		return false, "Emoji is required"
	}
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return false, "Message ID is required"
	}

	chatJID, err := resolveJID(chatRaw)
	if err != nil {
		return false, fmt.Sprintf("Invalid chat: %v", err)
	}

	senderRaw = strings.TrimSpace(senderRaw)
	if senderRaw == "" {
		senderRaw = chatRaw
	}
	senderJID, err := resolveJID(senderRaw)
	if err != nil {
		return false, fmt.Sprintf("Invalid sender: %v", err)
	}

	msg := client.BuildReaction(chatJID, senderJID, types.MessageID(messageID), emoji)
	_, err = client.SendMessage(context.Background(), chatJID, msg)
	if err != nil {
		return false, fmt.Sprintf("Failed to send reaction: %v", err)
	}
	return true, "Reaction sent"
}

func registerReactionRoutes(client *whatsmeow.Client) {
	http.HandleFunc("/api/react", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req ReactMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		if strings.TrimSpace(req.Chat) == "" {
			http.Error(w, "Chat is required", http.StatusBadRequest)
			return
		}

		success, message := sendWhatsAppReaction(
			client,
			req.Chat,
			req.Sender,
			req.MessageID,
			req.Emoji,
		)

		w.Header().Set("Content-Type", "application/json")
		if !success {
			w.WriteHeader(http.StatusInternalServerError)
		}
		json.NewEncoder(w).Encode(ReactMessageResponse{
			Success: success,
			Message: message,
		})
	})
}
