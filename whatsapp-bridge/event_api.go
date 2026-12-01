package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"google.golang.org/protobuf/proto"
)

type CreateEventRequest struct {
	Chat               string `json:"chat"`
	Name               string `json:"name"`
	Description        string `json:"description,omitempty"`
	StartTime          string `json:"start_time"`
	EndTime            string `json:"end_time,omitempty"`
	LocationName       string `json:"location_name,omitempty"`
	JoinLink           string `json:"join_link,omitempty"`
	ExtraGuestsAllowed bool   `json:"extra_guests_allowed,omitempty"`
	CallLink           bool   `json:"call_link,omitempty"`
}

type CreateEventResponse struct {
	Success   bool   `json:"success"`
	Message   string `json:"message"`
	MessageID string `json:"message_id,omitempty"`
}

func parseEventTime(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("empty time")
	}
	if unix, err := time.Parse(time.RFC3339, raw); err == nil {
		return unix.Unix(), nil
	}
	// Allow bare unix seconds as a string.
	var sec int64
	if _, err := fmt.Sscanf(raw, "%d", &sec); err == nil && sec > 1_000_000_000 {
		return sec, nil
	}
	return 0, fmt.Errorf("expected RFC3339 or unix seconds, got %q", raw)
}

func sendWhatsAppEvent(client *whatsmeow.Client, req CreateEventRequest) (bool, string, string) {
	if !client.IsConnected() {
		return false, "Not connected to WhatsApp", ""
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		return false, "Event name is required", ""
	}
	startUnix, err := parseEventTime(req.StartTime)
	if err != nil {
		return false, fmt.Sprintf("Invalid start_time: %v", err), ""
	}

	chatJID, err := resolveJID(req.Chat)
	if err != nil {
		return false, fmt.Sprintf("Invalid chat: %v", err), ""
	}

	event := &waProto.EventMessage{
		Name:               proto.String(name),
		StartTime:          proto.Int64(startUnix),
		IsCanceled:         proto.Bool(false),
		ExtraGuestsAllowed: proto.Bool(req.ExtraGuestsAllowed),
		IsScheduleCall:     proto.Bool(req.CallLink),
	}
	if desc := strings.TrimSpace(req.Description); desc != "" {
		event.Description = proto.String(desc)
	}
	if endRaw := strings.TrimSpace(req.EndTime); endRaw != "" {
		endUnix, err := parseEventTime(endRaw)
		if err != nil {
			return false, fmt.Sprintf("Invalid end_time: %v", err), ""
		}
		if endUnix < startUnix {
			return false, "end_time must be after start_time", ""
		}
		event.EndTime = proto.Int64(endUnix)
	}
	if loc := strings.TrimSpace(req.LocationName); loc != "" {
		event.Location = &waProto.LocationMessage{
			Name: proto.String(loc),
		}
	}
	if link := strings.TrimSpace(req.JoinLink); link != "" {
		event.JoinLink = proto.String(link)
	}

	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return false, fmt.Sprintf("Failed to generate event secret: %v", err), ""
	}
	msg := &waProto.Message{
		EventMessage: event,
		MessageContextInfo: &waProto.MessageContextInfo{
			MessageSecret: secret,
		},
	}
	resp, err := client.SendMessage(context.Background(), chatJID, msg)
	if err != nil {
		return false, fmt.Sprintf("Failed to create event: %v", err), ""
	}
	return true, "Event created", string(resp.ID)
}

func registerEventRoutes(client *whatsmeow.Client) {
	http.HandleFunc("/api/create-event", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req CreateEventRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(req.Chat) == "" {
			http.Error(w, "Chat is required", http.StatusBadRequest)
			return
		}

		success, message, messageID := sendWhatsAppEvent(client, req)
		w.Header().Set("Content-Type", "application/json")
		if !success {
			w.WriteHeader(http.StatusInternalServerError)
		}
		json.NewEncoder(w).Encode(CreateEventResponse{
			Success:   success,
			Message:   message,
			MessageID: messageID,
		})
	})
}
