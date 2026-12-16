package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func testMessageStore(t *testing.T) *MessageStore {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:?_foreign_keys=on")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_, err = db.Exec(`
		CREATE TABLE chats (jid TEXT PRIMARY KEY, name TEXT, last_message_time TIMESTAMP);
		CREATE TABLE messages (
			id TEXT, chat_jid TEXT, sender TEXT, content TEXT, timestamp TIMESTAMP,
			is_from_me BOOLEAN, media_type TEXT, filename TEXT, url TEXT,
			media_key BLOB, file_sha256 BLOB, file_enc_sha256 BLOB, file_length INTEGER,
			PRIMARY KEY (id, chat_jid), FOREIGN KEY (chat_jid) REFERENCES chats(jid)
		);
	`)
	if err != nil {
		t.Fatalf("schema: %v", err)
	}
	return &MessageStore{db: db}
}

func replyMessage(stanzaID, quotedText, participant string) *waProto.Message {
	ci := &waProto.ContextInfo{StanzaID: proto.String(stanzaID)}
	if quotedText != "" {
		ci.QuotedMessage = &waProto.Message{Conversation: proto.String(quotedText)}
	}
	if participant != "" {
		ci.Participant = proto.String(participant)
	}
	return &waProto.Message{
		ExtendedTextMessage: &waProto.ExtendedTextMessage{
			Text:        proto.String("reply body"),
			ContextInfo: ci,
		},
	}
}

func TestExtractQuotedReplyOwnMessageFromStore(t *testing.T) {
	store := testMessageStore(t)
	now := time.Now()
	chat := "919100953160-1562349184@g.us"
	store.EnsureChat(chat, now)
	if err := store.StoreMessage("SENT1", chat, "918019634433", "ask me anything", now, true, "", "", "", nil, nil, nil, 0); err != nil {
		t.Fatalf("store sent: %v", err)
	}

	// Group reply to our own message: participant is our LID, body not embedded.
	msg := replyMessage("SENT1", "", "198363853131999:5@lid")
	id, preview, _, isSelf := extractQuotedReply(nil, store, msg)
	if id != "SENT1" || preview != "ask me anything" || !isSelf {
		t.Fatalf("got id=%q preview=%q isSelf=%v", id, preview, isSelf)
	}
}

func TestExtractQuotedReplyOtherSenderEmbedded(t *testing.T) {
	store := testMessageStore(t)
	now := time.Now()
	chat := "919100953160-1562349184@g.us"
	store.EnsureChat(chat, now)
	_ = store.StoreMessage("IN1", chat, "919977533160", "hey there", now, false, "", "", "", nil, nil, nil, 0)

	msg := replyMessage("IN1", "hey there", "919977533160@s.whatsapp.net")
	id, preview, sender, isSelf := extractQuotedReply(nil, store, msg)
	if id != "IN1" || preview != "hey there" || sender != "919977533160" || isSelf {
		t.Fatalf("got id=%q preview=%q sender=%q isSelf=%v", id, preview, sender, isSelf)
	}
}

func TestExtractQuotedReplyDMLookupFillsMissingParticipant(t *testing.T) {
	store := testMessageStore(t)
	now := time.Now()
	chat := "118279154724959@lid"
	store.EnsureChat(chat, now)
	_ = store.StoreMessage("IN2", chat, "919100953160", "the earlier question", now, false, "", "", "", nil, nil, nil, 0)

	// DM reply: ContextInfo has no Participant and no embedded quoted body.
	msg := replyMessage("IN2", "", "")
	id, preview, sender, isSelf := extractQuotedReply(nil, store, msg)
	if id != "IN2" || preview != "the earlier question" || sender != "919100953160" || isSelf {
		t.Fatalf("got id=%q preview=%q sender=%q isSelf=%v", id, preview, sender, isSelf)
	}
}

func TestQuotedIsSelfMarshalsInPayload(t *testing.T) {
	b, err := json.Marshal(inboundWebhookPayload{MessageID: "m1", QuotedMessageID: "SENT1", QuotedIsSelf: true})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["quoted_is_self"] != true || m["quoted_message_id"] != "SENT1" {
		t.Fatalf("payload: %s", b)
	}
}

func TestStoreSentMessageRoundTrip(t *testing.T) {
	store := testMessageStore(t)
	chat := "919100953160-1562349184@g.us"
	now := time.Now()
	store.EnsureChat(chat, now)
	if err := store.StoreMessage("SENT2", chat, "918019634433", "hello", now, true, "", "", "", nil, nil, nil, 0); err != nil {
		t.Fatalf("store: %v", err)
	}
	got, ok := store.LookupMessage("SENT2")
	if !ok || !got.IsFromMe || got.Content != "hello" || got.Sender != "918019634433" {
		t.Fatalf("lookup: %+v ok=%v", got, ok)
	}
}

func TestPostInboundWebhookCarriesReplyContext(t *testing.T) {
	var got inboundWebhookPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("WHATSAPP_INBOUND_WEBHOOK_URL", srv.URL)

	store := testMessageStore(t)
	chat := "919100953160-1562349184@g.us"
	now := time.Now()
	store.EnsureChat(chat, now)
	_ = store.StoreMessage("SENT9", chat, "918019634433", "original line", now, true, "", "", "", nil, nil, nil, 0)

	ev := &events.Message{}
	ev.Info.ID = "REPLY1"
	ev.Info.Chat = types.NewJID("919100953160-1562349184", "g.us")
	ev.Info.Sender = types.NewJID("919977533160", types.DefaultUserServer)
	ev.Info.Timestamp = now
	ev.Info.PushName = "Tester"
	ev.Message = replyMessage("SENT9", "", "198363853131999:5@lid")

	postInboundWebhook(nil, store, ev, chat, "THE FAMILY", "reply body", "")

	if got.MessageID != "REPLY1" || got.QuotedMessageID != "SENT9" || !got.QuotedIsSelf ||
		got.QuotedMessageText != "original line" {
		t.Fatalf("payload: %+v", got)
	}
}
