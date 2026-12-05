package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// A voice note must reach the agent marked as spoken, not as typed text; an
// empty transcript must not invent one.
func TestVoiceNoteWebhookTextKeepsMarker(t *testing.T) {
	got := voiceNoteWebhookText("bring milk and eggs")
	want := transcriptMarker + " bring milk and eggs"
	if got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
	if n := strings.Count(got, transcriptMarker); n != 1 {
		t.Fatalf("marker appears %d times, want 1", n)
	}
	if got := voiceNoteWebhookText(""); got != "" {
		t.Fatalf("empty transcript text = %q, want empty", got)
	}
}

// webhookHarness points the bridge at a local server and returns the payloads
// it receives.
func webhookHarness(t *testing.T) (*[]map[string]any, func()) {
	t.Helper()
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
			return
		}
		got = append(got, payload)
		w.WriteHeader(http.StatusOK)
	}))
	t.Setenv("WHATSAPP_INBOUND_WEBHOOK_URL", srv.URL)
	t.Setenv("HIKARI_INBOUND_WEBHOOK_KEY", "")
	return &got, srv.Close
}

// storeInTempDir builds a MessageStore rooted in a temp working directory.
func storeInTempDir(t *testing.T) *MessageStore {
	t.Helper()
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(old) })
	if err := os.MkdirAll("store", 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := NewMessageStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// A captioned image whose file is already in the store must arrive with the
// caption AND the absolute path the agent can open.
func TestInboundWebhookNamesDownloadedImage(t *testing.T) {
	store := storeInTempDir(t)
	const chatJID = "118279154724959@lid"
	const filename = "photo_20261205.jpg"

	if err := store.StoreChat(chatJID, "Test Chat", time.Now()); err != nil {
		t.Fatal(err)
	}
	// The row carries the media info downloadMedia reads back.
	if err := store.StoreMessage("IMG-OK-1", chatJID, "919100953160", "dinner at 8",
		time.Now(), false, "image", filename, "https://mmg.whatsapp.net/d/fake", nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	// The file already on disk: downloadMedia returns it without a client.
	chatDir := "store/" + strings.ReplaceAll(chatJID, ":", "_")
	if err := os.MkdirAll(chatDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chatDir, filename), []byte("jpeg"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantPath, err := filepath.Abs(filepath.Join(chatDir, filename))
	if err != nil {
		t.Fatal(err)
	}

	got, done := webhookHarness(t)
	defer done()

	msg := &events.Message{
		Info:    testMessageInfo("IMG-OK-1", chatJID),
		Message: &waProto.Message{ImageMessage: &waProto.ImageMessage{Caption: proto.String("dinner at 8")}},
	}
	postInboundWebhook(nil, store, msg, chatJID, "Test Chat", "dinner at 8", "image")

	if len(*got) != 1 {
		t.Fatalf("webhook calls = %d, want 1", len(*got))
	}
	text, _ := (*got)[0]["text"].(string)
	t.Logf("webhook text: %q", text)
	if !strings.Contains(text, "dinner at 8") {
		t.Fatalf("caption lost from webhook text: %q", text)
	}
	wantLine := "[image attached: " + wantPath + "]"
	if !strings.Contains(text, wantLine) {
		t.Fatalf("text = %q, want it to contain %q", text, wantLine)
	}
	if mt, _ := (*got)[0]["media_type"].(string); mt != "image" {
		t.Fatalf("media_type = %q, want image", mt)
	}
}

// A failed download must still deliver the message, with a note instead of a
// path. Nothing is dropped and the caption survives.
func TestInboundWebhookSurvivesFailedDownload(t *testing.T) {
	store := storeInTempDir(t)
	const chatJID = "118279154724959@lid"

	if err := store.StoreChat(chatJID, "Test Chat", time.Now()); err != nil {
		t.Fatal(err)
	}
	// Media row with no URL and no keys: the download cannot be completed.
	if err := store.StoreMessage("IMG-FAIL-1", chatJID, "919100953160", "look at this",
		time.Now(), false, "image", "missing.jpg", "", nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}

	got, done := webhookHarness(t)
	defer done()

	msg := &events.Message{
		Info:    testMessageInfo("IMG-FAIL-1", chatJID),
		Message: &waProto.Message{ImageMessage: &waProto.ImageMessage{Caption: proto.String("look at this")}},
	}
	postInboundWebhook(nil, store, msg, chatJID, "Test Chat", "look at this", "image")

	if len(*got) != 1 {
		t.Fatalf("message dropped on download failure: webhook calls = %d, want 1", len(*got))
	}
	text, _ := (*got)[0]["text"].(string)
	t.Logf("webhook text: %q", text)
	if !strings.Contains(text, "look at this") {
		t.Fatalf("caption lost: %q", text)
	}
	if !strings.Contains(text, "[image could not be downloaded]") {
		t.Fatalf("text = %q, want a could-not-download note", text)
	}
}

// An uncaptioned photo has no text of its own, so the media line is the whole
// message: the empty-text guard must not swallow it.
func TestInboundWebhookUncaptionedMediaStillPosts(t *testing.T) {
	store := storeInTempDir(t)
	const chatJID = "118279154724959@lid"

	if err := store.StoreChat(chatJID, "Test Chat", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.StoreMessage("VID-1", chatJID, "919100953160", "",
		time.Now(), false, "video", "clip.mp4", "", nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}

	got, done := webhookHarness(t)
	defer done()

	msg := &events.Message{
		Info:    testMessageInfo("VID-1", chatJID),
		Message: &waProto.Message{VideoMessage: &waProto.VideoMessage{}},
	}
	postInboundWebhook(nil, store, msg, chatJID, "Test Chat", "", "video")

	if len(*got) != 1 {
		t.Fatalf("webhook calls = %d, want 1", len(*got))
	}
	text, _ := (*got)[0]["text"].(string)
	if text != "[video could not be downloaded]" {
		t.Fatalf("text = %q, want the media note alone", text)
	}
}

// The payload contract is text-only: no new JSON fields may appear, or the
// receiving service's request model rejects the body.
func TestInboundWebhookPayloadHasNoNewFields(t *testing.T) {
	store := storeInTempDir(t)
	const chatJID = "118279154724959@lid"
	if err := store.StoreChat(chatJID, "Test Chat", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.StoreMessage("DOC-1", chatJID, "919100953160", "invoice",
		time.Now(), false, "document", "invoice.pdf", "", nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}

	got, done := webhookHarness(t)
	defer done()

	msg := &events.Message{
		Info:    testMessageInfo("DOC-1", chatJID),
		Message: &waProto.Message{DocumentMessage: &waProto.DocumentMessage{}},
	}
	postInboundWebhook(nil, store, msg, chatJID, "Test Chat", "invoice", "document")

	if len(*got) != 1 {
		t.Fatalf("webhook calls = %d, want 1", len(*got))
	}
	allowed := map[string]bool{
		"message_id": true, "chat_jid": true, "chat_name": true, "is_group": true,
		"sender_phone": true, "sender_name": true, "text": true, "media_type": true,
		"timestamp": true, "quoted_message_id": true, "quoted_message_text": true,
		"quoted_sender_phone": true, "mentioned_phones": true, "mentions_self": true,
	}
	for key := range (*got)[0] {
		if !allowed[key] {
			t.Fatalf("unexpected JSON field %q in inbound payload", key)
		}
	}
	text, _ := (*got)[0]["text"].(string)
	if !strings.Contains(text, "[document could not be downloaded]") {
		t.Fatalf("text = %q, want a could-not-download note", text)
	}
}
