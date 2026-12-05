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
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

const testVoiceNote = "store/118279154724959@lid/audio_20261205_073554_198.ogg"

func testMessageInfo(id, chatJID string) types.MessageInfo {
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		panic(err)
	}
	return types.MessageInfo{
		MessageSource: types.MessageSource{Chat: jid, Sender: jid},
		ID:            id,
		Timestamp:     time.Now(),
		PushName:      "Test",
	}
}

// A captioned image must yield the caption from the parse path.
func TestExtractCaptionFromMedia(t *testing.T) {
	img := &waProto.Message{ImageMessage: &waProto.ImageMessage{
		Caption: proto.String("dinner at 8, bring the blue folder"),
		URL:     proto.String("https://mmg.whatsapp.net/d/fake"),
	}}
	if got := extractTextContent(img); got != "dinner at 8, bring the blue folder" {
		t.Fatalf("caption lost: got %q", got)
	}
	if mt, _, _, _, _, _, _ := extractMediaInfo(img); mt != "image" {
		t.Fatalf("media type = %q, want image", mt)
	}

	vid := &waProto.Message{VideoMessage: &waProto.VideoMessage{Caption: proto.String("clip")}}
	if got := extractTextContent(vid); got != "clip" {
		t.Fatalf("video caption lost: got %q", got)
	}
	doc := &waProto.Message{DocumentMessage: &waProto.DocumentMessage{Caption: proto.String("invoice")}}
	if got := extractTextContent(doc); got != "invoice" {
		t.Fatalf("document caption lost: got %q", got)
	}
	plain := &waProto.Message{Conversation: proto.String("hello")}
	if got := extractTextContent(plain); got != "hello" {
		t.Fatalf("text message regressed: got %q", got)
	}
}

// End to end: an inbound captioned image through handleMessage lands in one row
// carrying both media_type and the caption text.
func TestHandleMessageStoresCaptionWithMedia(t *testing.T) {
	t.Setenv("WHATSAPP_INBOUND_WEBHOOK_URL", "")
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.MkdirAll("store", 0o755); err != nil {
		t.Fatal(err)
	}

	store, err := NewMessageStore()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const chatJID = "118279154724959@lid"
	if err := store.StoreChat(chatJID, "Test Chat", time.Now()); err != nil {
		t.Fatal(err)
	}

	msg := &events.Message{
		Info: testMessageInfo("CAPTION-TEST-1", chatJID),
		Message: &waProto.Message{ImageMessage: &waProto.ImageMessage{
			Caption: proto.String("dinner at 8"),
			URL:     proto.String("https://mmg.whatsapp.net/d/fake"),
		}},
	}
	handleMessage(nil, store, msg, waLog.Stdout("Test", "ERROR", false))

	var content, mediaType string
	if err := store.db.QueryRow(
		"SELECT content, media_type FROM messages WHERE id = ? AND chat_jid = ?",
		"CAPTION-TEST-1", chatJID,
	).Scan(&content, &mediaType); err != nil {
		t.Fatalf("row not stored: %v", err)
	}
	t.Logf("stored row: media_type=%q content=%q", mediaType, content)
	if mediaType != "image" || content != "dinner at 8" {
		t.Fatalf("row = media_type %q content %q; want image / dinner at 8", mediaType, content)
	}
}

// A transcript is appended to the audio row itself, never inserted as a new one.
func TestTranscriptAppendsToSameRow(t *testing.T) {
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.MkdirAll("store", 0o755); err != nil {
		t.Fatal(err)
	}

	store, err := NewMessageStore()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const chatJID = "118279154724959@lid"
	if err := store.StoreChat(chatJID, "Test Chat", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.StoreMessage("AUDIO-TEST-1", chatJID, "919100953160", "", time.Now(), false,
		"audio", "audio_test.ogg", "https://mmg.whatsapp.net/d/fake", nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendMessageContent("AUDIO-TEST-1", chatJID, transcriptMarker+" bring milk and eggs"); err != nil {
		t.Fatal(err)
	}

	var count int
	if err := store.db.QueryRow("SELECT count(*) FROM messages WHERE chat_jid = ?", chatJID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows = %d, want 1 (transcript must not add a row)", count)
	}

	var content string
	if err := store.db.QueryRow(
		"SELECT content FROM messages WHERE id = ? AND chat_jid = ?", "AUDIO-TEST-1", chatJID,
	).Scan(&content); err != nil {
		t.Fatal(err)
	}
	want := transcriptMarker + " bring milk and eggs"
	if content != want {
		t.Fatalf("content = %q, want %q", content, want)
	}
}

// The Deepgram call shape and response parsing, against a local stand-in.
func TestTranscribeAudioBytesParsesResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Token test-key" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Content-Type"); !strings.HasPrefix(got, "audio/ogg") {
			t.Errorf("Content-Type = %q", got)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"results": map[string]any{
				"channels": []any{map[string]any{
					"alternatives": []any{map[string]any{"transcript": "hello from deepgram"}},
				}},
			},
		})
	}))
	defer srv.Close()

	oldURL := deepgramListenURL
	deepgramListenURL = srv.URL
	defer func() { deepgramListenURL = oldURL }()
	t.Setenv("DEEPGRAM_API_KEY", "test-key")

	got, err := transcribeAudioBytes([]byte("fake-ogg"), "audio/ogg; codecs=opus")
	if err != nil {
		t.Fatal(err)
	}
	if got != "hello from deepgram" {
		t.Fatalf("transcript = %q", got)
	}
}

// Real Deepgram against a voice note already in the bridge store. Skipped when
// no key is present so the suite still runs on a bare checkout.
func TestTranscribeExistingVoiceNote(t *testing.T) {
	if strings.TrimSpace(os.Getenv("DEEPGRAM_API_KEY")) == "" {
		t.Skip("DEEPGRAM_API_KEY not set")
	}
	path := os.Getenv("TEST_VOICE_NOTE")
	if path == "" {
		path = testVoiceNote
	}
	audio, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("no voice note at %s: %v", filepath.Clean(path), err)
	}
	text, err := transcribeAudioBytes(audio, "audio/ogg; codecs=opus")
	if err != nil {
		t.Fatalf("deepgram: %v", err)
	}
	if strings.TrimSpace(text) == "" {
		t.Fatalf("empty transcript for %s", path)
	}
	t.Logf("TRANSCRIPT[%s]: %s", filepath.Base(path), text)
}
