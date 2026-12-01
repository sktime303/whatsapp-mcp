package main

import "database/sql"

// lookupMediaByMessageID resolves media when chat_jid from the client is wrong
// (e.g. phone JID while messages.db keys DMs by @lid).
func (store *MessageStore) lookupMediaByMessageID(messageID string) (
	chatJID, mediaType, filename, url string,
	mediaKey, fileSHA256, fileEncSHA256 []byte,
	fileLength uint64,
	err error,
) {
	err = store.db.QueryRow(
		`SELECT chat_jid, media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length
		 FROM messages WHERE id = ?`,
		messageID,
	).Scan(&chatJID, &mediaType, &filename, &url, &mediaKey, &fileSHA256, &fileEncSHA256, &fileLength)
	if err == sql.ErrNoRows {
		return "", "", "", "", nil, nil, nil, 0, err
	}
	return
}
