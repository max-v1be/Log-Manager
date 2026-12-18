package bot

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

var errMetadataKey = errors.New("LOG_METADATA_KEY is required and must be 32 random bytes, given as 64 hex characters or base64.")

// parseMetadataKey accepts exactly 256 bits of key material, hex or standard base64
func parseMetadataKey(encoded string) ([]byte, error) {
	encoded = strings.TrimSpace(encoded)
	if decoded, err := hex.DecodeString(encoded); err == nil && len(decoded) == 32 {
		return decoded, nil
	}

	if decoded, err := base64.StdEncoding.DecodeString(encoded); err == nil && len(decoded) == 32 {
		return decoded, nil
	}

	return nil, errMetadataKey
}

// guildKey derives the per-server AES-256 key: HMAC-SHA256(master, "log-manager/v2/topic/" + guild)
func (client api) guildKey(guildID string) []byte {
	mac := hmac.New(sha256.New, client.meta)
	mac.Write([]byte("log-manager/v2/topic/" + guildID))
	return mac.Sum(nil)
}

// Keep the original authenticated data and key derivation for existing ciphertext
// Only the public version label changes when a topic is rewritten
func aad(app, guildID string) []byte { return []byte("logbot:v2|" + app + "|" + guildID) }

func (client api) aead(guildID string) (cipher.AEAD, error) {
	if len(client.meta) != 32 {
		return nil, errMetadataKey
	}

	block, err := aes.NewCipher(client.guildKey(guildID))
	if err != nil {
		return nil, err
	}

	return cipher.NewGCM(block)
}

// seal encrypts a marker line with AES-256-GCM and a fresh random nonce, returning the full topic line
func (client api) seal(app, guildID, plain string) (string, error) {
	if !id(app) || !id(guildID) {
		return "", drift
	}

	gcm, err := client.aead(guildID)
	if err != nil {
		return "", err
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", errors.New("Cannot generate metadata nonce.")
	}

	out := gcm.Seal(nonce, nonce, []byte(plain), aad(app, guildID))
	return prefix + base64.RawURLEncoding.EncodeToString(out), nil
}

// open verifies and decrypts a topic line. Any failure is reported as drift
func (client api) open(app, guildID, line string) (string, error) {
	version := topicPrefix(line)
	if version == "" {
		return "", drift
	}

	raw, err := base64.RawURLEncoding.DecodeString(line[len(version):])
	if err != nil {
		return "", drift
	}

	gcm, err := client.aead(guildID)
	if err != nil || len(raw) < gcm.NonceSize() {
		return "", drift
	}

	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], aad(app, guildID))
	if err != nil {
		return "", drift
	}

	return string(plain), nil
}

func (client api) topicLine(metadata marker) (string, error) {
	return client.seal(metadata.app, metadata.guild, metadata.line())
}
