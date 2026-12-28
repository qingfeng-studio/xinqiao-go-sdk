package xinqiao

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	maxHTTPBodyBytes     = 16 << 10
	maxNSQBodyBytes      = 32 << 10
	maxPlaintextBytes    = 16 << 10
	nsqMessageContext    = "nsq"
	qrcodeRequestContext = "POST /api/business/wechat/qrcode"
	maxJavaScriptSafeInt = int64(1<<53 - 1)
)

var (
	sourceSystemPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	messageIDPattern    = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

	// ErrInvalidEnvelope indicates a malformed or unauthenticated signal envelope.
	ErrInvalidEnvelope = errors.New("信桥加密信封无效")
)

// Envelope is the encrypted HTTP and NSQ message envelope used by 信桥.
type Envelope struct {
	SourceSystem string `json:"source_system"` // Signal Bridge registered business-system identifier.
	MessageID    string `json:"message_id"`    // Message identifier shared by the event and its receipt.
	ReplyTo      string `json:"reply_to"`      // Original HTTP request ID; empty for NSQ messages.
	Timestamp    int64  `json:"timestamp"`     // Unix timestamp in seconds.
	Nonce        string `json:"nonce"`         // Fresh 24-byte nonce encoded as unpadded Base64URL.
	Data         string `json:"data"`          // Ciphertext and authentication tag encoded as unpadded Base64URL.
}

func decodeEnvelope(raw []byte, maxBytes int) (Envelope, error) {
	var envelope Envelope
	if len(raw) == 0 || len(raw) > maxBytes || !utf8.Valid(raw) {
		return envelope, ErrInvalidEnvelope
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&envelope) != nil || decoder.Decode(new(any)) != io.EOF {
		return Envelope{}, ErrInvalidEnvelope
	}
	return envelope, nil
}

func validateEnvelope(envelope Envelope, messageContext string, status int) error {
	if err := validateEnvelopeShape(envelope, messageContext, status); err != nil {
		return err
	}

	nonce, err := base64.RawURLEncoding.Strict().DecodeString(envelope.Nonce)
	if err != nil || len(nonce) != chacha20poly1305.NonceSizeX ||
		base64.RawURLEncoding.EncodeToString(nonce) != envelope.Nonce {
		return ErrInvalidEnvelope
	}

	if len(envelope.Data) == 0 ||
		len(envelope.Data) > base64.RawURLEncoding.EncodedLen(maxPlaintextBytes+chacha20poly1305.Overhead) {
		return ErrInvalidEnvelope
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(envelope.Data)
	if err != nil || len(data) < chacha20poly1305.Overhead ||
		len(data) > maxPlaintextBytes+chacha20poly1305.Overhead ||
		base64.RawURLEncoding.EncodeToString(data) != envelope.Data {
		return ErrInvalidEnvelope
	}
	return nil
}

func validateCommunicationKey(value string) ([]byte, error) {
	key, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || len(key) != chacha20poly1305.KeySize ||
		base64.RawURLEncoding.EncodeToString(key) != value {
		return nil, errors.New("信桥 communication_key 无效")
	}
	return key, nil
}

func newMessageID() (string, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return "", err
	}
	return hex.EncodeToString(id), nil
}

func encryptEnvelope(key []byte, sourceSystem, messageContext, replyTo string, status int, plaintext []byte, messageID string) (Envelope, error) {
	var envelope Envelope
	if len(plaintext) > maxPlaintextBytes || !utf8.Valid(plaintext) {
		return envelope, ErrInvalidEnvelope
	}
	if messageID == "" {
		var err error
		messageID, err = newMessageID()
		if err != nil {
			return envelope, err
		}
	}

	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(nonce); err != nil {
		return envelope, err
	}
	envelope = Envelope{
		SourceSystem: sourceSystem,
		MessageID:    messageID,
		ReplyTo:      replyTo,
		Timestamp:    time.Now().Unix(),
		Nonce:        base64.RawURLEncoding.EncodeToString(nonce),
	}
	if err := validateEnvelopeShape(envelope, messageContext, status); err != nil {
		return Envelope{}, err
	}

	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return Envelope{}, err
	}
	envelope.Data = base64.RawURLEncoding.EncodeToString(
		aead.Seal(nil, nonce, plaintext, messageAAD(envelope, messageContext, status)),
	)
	if err := validateEnvelope(envelope, messageContext, status); err != nil {
		return Envelope{}, err
	}
	return envelope, nil
}

func decryptEnvelope(key []byte, envelope Envelope, expectedSource, messageContext string, status int) ([]byte, error) {
	if err := validateEnvelope(envelope, messageContext, status); err != nil {
		return nil, err
	}
	if envelope.SourceSystem != expectedSource {
		return nil, ErrInvalidEnvelope
	}

	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	nonce, _ := base64.RawURLEncoding.DecodeString(envelope.Nonce)
	ciphertext, _ := base64.RawURLEncoding.DecodeString(envelope.Data)
	plaintext, err := aead.Open(nil, nonce, ciphertext, messageAAD(envelope, messageContext, status))
	if err != nil || !utf8.Valid(plaintext) {
		return nil, ErrInvalidEnvelope
	}
	return plaintext, nil
}

func validateEnvelopeShape(envelope Envelope, messageContext string, status int) error {
	if !sourceSystemPattern.MatchString(envelope.SourceSystem) ||
		!messageIDPattern.MatchString(envelope.MessageID) ||
		envelope.Timestamp <= 0 || envelope.Timestamp > maxJavaScriptSafeInt {
		return ErrInvalidEnvelope
	}
	if messageContext == nsqMessageContext {
		if envelope.ReplyTo != "" || status != 0 {
			return ErrInvalidEnvelope
		}
		return nil
	}
	method, path, ok := strings.Cut(messageContext, " ")
	if !ok || method == "" || !strings.HasPrefix(path, "/") ||
		strings.ContainsAny(method, "\t\r\n") || strings.ContainsAny(path, " \t\r\n") {
		return ErrInvalidEnvelope
	}
	if (status == 0 && envelope.ReplyTo != "") ||
		(status != 0 && !messageIDPattern.MatchString(envelope.ReplyTo)) {
		return ErrInvalidEnvelope
	}
	return nil
}

func messageAAD(envelope Envelope, messageContext string, status int) []byte {
	aad, _ := json.Marshal([]any{
		envelope.SourceSystem,
		envelope.MessageID,
		envelope.ReplyTo,
		envelope.Timestamp,
		envelope.Nonce,
		messageContext,
		status,
	})
	return aad
}
