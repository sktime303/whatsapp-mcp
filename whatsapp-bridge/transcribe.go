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
	"go.mau.fi/whatsmeow/types/events"
)

// transcriptMarker prefixes a Deepgram transcript appended to an inbound voice
// note, so a reader can tell machine text from a human caption on the same row.
const transcriptMarker = "[voice note transcript]"

// deepgramListenURL is a var so tests can point it at a local server.
var deepgramListenURL = "https://api.deepgram.com/v1/listen?model=nova-3&smart_format=true&detect_language=true"

// AppendMessageContent adds text to an existing message row. It only ever
// UPDATEs: a transcript belongs on the same row as the audio it describes,
// never in a second row.
func (store *MessageStore) AppendMessageContent(id, chatJID, text string) error {
	_, err := store.db.Exec(
		`UPDATE messages SET content = CASE WHEN content = '' THEN ? ELSE content || char(10) || ? END WHERE id = ? AND chat_jid = ?`,
		text, text, id, chatJID,
	)
	return err
}

// transcribeAudioBytes sends encoded audio to Deepgram and returns the text.
func transcribeAudioBytes(audio []byte, contentType string) (string, error) {
	key := strings.TrimSpace(os.Getenv("DEEPGRAM_API_KEY"))
	if key == "" {
		return "", fmt.Errorf("DEEPGRAM_API_KEY is not set")
	}
	if contentType == "" {
		contentType = "audio/ogg"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, deepgramListenURL, bytes.NewReader(audio))
	if err != nil {
		return "", fmt.Errorf("build deepgram request: %w", err)
	}
	req.Header.Set("Authorization", "Token "+key)
	req.Header.Set("Content-Type", contentType)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("call deepgram: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read deepgram response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("deepgram %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Results struct {
			Channels []struct {
				Alternatives []struct {
					Transcript string `json:"transcript"`
				} `json:"alternatives"`
			} `json:"channels"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("parse deepgram response: %w", err)
	}
	if len(parsed.Results.Channels) == 0 || len(parsed.Results.Channels[0].Alternatives) == 0 {
		return "", nil
	}
	return strings.TrimSpace(parsed.Results.Channels[0].Alternatives[0].Transcript), nil
}

// voiceNoteWebhookText renders the text the inbound webhook sends for a voice
// note. The receiving API renders it verbatim, so the transcript carries the
// same marker the stored row gets; without it a spoken message arrives looking
// like something the sender typed. An empty transcript stays empty.
func voiceNoteWebhookText(transcript string) string {
	if transcript == "" {
		return ""
	}
	return transcriptMarker + " " + transcript
}

// transcribeInboundAudio downloads the voice note from WhatsApp and transcribes
// it with Deepgram. The caller appends the result to the stored row.
func transcribeInboundAudio(client *whatsmeow.Client, msg *events.Message) (string, error) {
	if client == nil {
		return "", fmt.Errorf("no whatsapp client")
	}
	aud := msg.Message.GetAudioMessage()
	if aud == nil {
		return "", fmt.Errorf("not an audio message")
	}
	if aud.GetURL() == "" && aud.GetDirectPath() == "" {
		return "", fmt.Errorf("audio message has no download location")
	}

	downloader := &MediaDownloader{
		URL:           mediaURLOrDirectPath(aud.GetURL(), aud.GetDirectPath()),
		DirectPath:    aud.GetDirectPath(),
		MediaKey:      aud.GetMediaKey(),
		FileLength:    aud.GetFileLength(),
		FileSHA256:    aud.GetFileSHA256(),
		FileEncSHA256: aud.GetFileEncSHA256(),
		MediaType:     whatsmeow.MediaAudio,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	audio, err := client.Download(ctx, downloader)
	if err != nil {
		return "", fmt.Errorf("download voice note: %w", err)
	}

	mimeType := aud.GetMimetype()
	if mimeType == "" {
		mimeType = "audio/ogg; codecs=opus"
	}
	return transcribeAudioBytes(audio, mimeType)
}
