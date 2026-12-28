package xinqiao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nsqio/go-nsq"
)

const qrcodePath = "/api/business/wechat/qrcode"

var (
	// ErrInvalidConfig indicates missing or malformed SDK configuration.
	ErrInvalidConfig = errors.New("信桥 SDK 配置无效")
	// ErrClientClosed indicates an operation on a closed client.
	ErrClientClosed = errors.New("信桥 SDK 客户端已关闭")
	// ErrDeliveryResolved indicates a second NSQ acknowledgement action.
	ErrDeliveryResolved = errors.New("NSQ 消息已确认或重投")
)

// Config contains protocol and transport settings for the 信桥 client.
type Config struct {
	BaseURL          string       // Base URL of the 信桥 business HTTP API.
	SourceSystem     string       // Registered business-system identifier.
	CommunicationKey string       // 32-byte shared key encoded as unpadded Base64URL.
	HTTPClient       *http.Client // Optional HTTP client; nil uses the SDK default.
	NSQ              NSQConfig    // Optional NSQ settings for event delivery and receipts.
}

// NSQConfig contains independent receive and receipt-publish settings.
type NSQConfig struct {
	EventNSQDAddress string // NSQD address that receives 信桥 events.
	EventTopic       string // Topic used by 信桥 to publish events.
	EventChannel     string // Channel used by this business-system consumer.
	EventMaxInFlight int    // Optional consumer concurrency; zero uses go-nsq's default.
	EventMaxAttempts uint16 // Optional delivery attempt limit; zero uses go-nsq's default.
	AckNSQDAddress   string // NSQD address that receives event_ack commands.
	AckTopic         string // Topic configured as the 信桥 listener topic.
}

// Client calls 信桥 and handles its encrypted message protocol.
type Client struct {
	baseURL      string
	sourceSystem string
	key          []byte
	httpClient   *http.Client
	nsqConfig    NSQConfig

	ackMu       sync.Mutex
	ackProducer *nsq.Producer
	closed      bool
}

// QRCodeRequest is passed through to the signal bridge QR-code endpoint.
type QRCodeRequest struct {
	AgentID       string          `json:"agent_id"`                 // Registered business-subject identifier.
	Type          string          `json:"type"`                     // Caller-selected QR-code purpose.
	Params        json.RawMessage `json:"params,omitempty"`         // Caller-owned JSON data, passed through unchanged.
	ExpireSeconds int             `json:"expire_seconds,omitempty"` // Caller-selected expiry; zero delegates the default to 信桥.
}

// QRCode contains the QR-code result returned by 信桥.
type QRCode struct {
	ShortCode string `json:"short_code"` // Short code used in the WeChat QR code and subsequent event.
	QRCodeURL string `json:"qrcode_url"` // WeChat QR-code image URL.
	ExpiresAt int64  `json:"expires_at"` // Public expiry time as Unix seconds.
}

// BusinessError represents an encrypted business-level HTTP error from 信桥.
type BusinessError struct {
	HTTPStatus int    // HTTP response status.
	Code       string // Signal Bridge business error code.
	Message    string // Localized business error description.
}

func (e *BusinessError) Error() string {
	return fmt.Sprintf("信桥请求失败 (%s): %s", e.Code, e.Message)
}

// HTTPStatusError represents an HTTP response that has no decryptable business body.
type HTTPStatusError struct {
	HTTPStatus int // HTTP response status.
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("信桥 HTTP 请求失败，状态码 %d", e.HTTPStatus)
}

// NewClient validates configuration and creates a client without opening network connections.
func NewClient(config Config) (*Client, error) {
	parsedURL, err := url.Parse(config.BaseURL)
	if err != nil || parsedURL == nil ||
		(parsedURL.Scheme != "http" && parsedURL.Scheme != "https") ||
		parsedURL.Host == "" || parsedURL.User != nil || parsedURL.RawQuery != "" ||
		parsedURL.ForceQuery || parsedURL.Fragment != "" {
		return nil, fmt.Errorf("%w: BaseURL", ErrInvalidConfig)
	}
	if !sourceSystemPattern.MatchString(config.SourceSystem) {
		return nil, fmt.Errorf("%w: SourceSystem", ErrInvalidConfig)
	}
	key, err := validateCommunicationKey(config.CommunicationKey)
	if err != nil {
		return nil, fmt.Errorf("%w: CommunicationKey", ErrInvalidConfig)
	}
	httpClient := config.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: rejectRedirects,
		}
	} else {
		copy := *httpClient
		copy.CheckRedirect = rejectRedirects
		httpClient = &copy
	}
	return &Client{
		baseURL:      strings.TrimRight(config.BaseURL, "/"),
		sourceSystem: config.SourceSystem,
		key:          key,
		httpClient:   httpClient,
		nsqConfig:    config.NSQ,
	}, nil
}

func rejectRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// CreateQRCode encrypts and submits one QR-code request; it does not retry the request.
func (c *Client) CreateQRCode(ctx context.Context, input QRCodeRequest) (QRCode, error) {
	var result QRCode
	if ctx == nil {
		return result, errors.New("context 不能为空")
	}
	if err := c.ensureOpen(); err != nil {
		return result, err
	}
	plaintext, err := json.Marshal(input)
	if err != nil {
		return result, fmt.Errorf("序列化二维码请求失败: %w", err)
	}
	envelope, err := encryptEnvelope(c.key, c.sourceSystem, qrcodeRequestContext, "", 0, plaintext, "")
	if err != nil {
		return result, fmt.Errorf("加密二维码请求失败: %w", err)
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return result, fmt.Errorf("序列化信桥信封失败: %w", err)
	}
	if len(body) > maxHTTPBodyBytes {
		return result, fmt.Errorf("%w: HTTP 请求超过 %d 字节", ErrInvalidEnvelope, maxHTTPBodyBytes)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+qrcodePath, bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return result, fmt.Errorf("调用信桥二维码接口失败: %w", err)
	}
	defer response.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxNSQBodyBytes+1))
	if err != nil {
		return result, fmt.Errorf("读取信桥二维码响应失败: %w", err)
	}
	if len(responseBody) > maxNSQBodyBytes {
		return result, fmt.Errorf("%w: HTTP 响应超过 %d 字节", ErrInvalidEnvelope, maxNSQBodyBytes)
	}
	if len(responseBody) == 0 {
		return result, &HTTPStatusError{HTTPStatus: response.StatusCode}
	}

	responseEnvelope, err := decodeEnvelope(responseBody, maxNSQBodyBytes)
	if err != nil {
		return result, err
	}
	if responseEnvelope.ReplyTo != envelope.MessageID {
		return result, ErrInvalidEnvelope
	}
	responsePlaintext, err := decryptEnvelope(
		c.key, responseEnvelope, c.sourceSystem, qrcodeRequestContext, response.StatusCode,
	)
	if err != nil {
		return result, err
	}

	var businessResponse struct {
		Code    string          `json:"code"`    // Signal Bridge business result code.
		Message string          `json:"message"` // Localized result description.
		Data    json.RawMessage `json:"data"`    // QR-code data on success.
	}
	if err := json.Unmarshal(responsePlaintext, &businessResponse); err != nil {
		return result, fmt.Errorf("%w: invalid business response", ErrInvalidEnvelope)
	}
	if businessResponse.Code != "SUCCESS" {
		return result, &BusinessError{
			HTTPStatus: response.StatusCode,
			Code:       businessResponse.Code,
			Message:    businessResponse.Message,
		}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return result, &HTTPStatusError{HTTPStatus: response.StatusCode}
	}
	if len(bytes.TrimSpace(businessResponse.Data)) == 0 ||
		bytes.Equal(bytes.TrimSpace(businessResponse.Data), []byte("null")) {
		return result, fmt.Errorf("%w: missing QR-code data", ErrInvalidEnvelope)
	}
	if err := json.Unmarshal(businessResponse.Data, &result); err != nil {
		return QRCode{}, fmt.Errorf("%w: invalid QR-code data", ErrInvalidEnvelope)
	}
	if result.ShortCode == "" || result.QRCodeURL == "" || result.ExpiresAt <= 0 {
		return QRCode{}, fmt.Errorf("%w: incomplete QR-code data", ErrInvalidEnvelope)
	}
	return result, nil
}

// DecryptEvent validates and decrypts a raw 信桥 NSQ envelope without interpreting its business body.
func (c *Client) DecryptEvent(body []byte) (Envelope, []byte, error) {
	if err := c.ensureOpen(); err != nil {
		return Envelope{}, nil, err
	}
	envelope, err := decodeEnvelope(body, maxNSQBodyBytes)
	if err != nil {
		return Envelope{}, nil, err
	}
	plaintext, err := decryptEnvelope(c.key, envelope, c.sourceSystem, nsqMessageContext, 0)
	if err != nil {
		return Envelope{}, nil, err
	}
	return envelope, plaintext, nil
}

// Close closes SDK-owned NSQ producers. Event consumers must be stopped separately.
func (c *Client) Close() error {
	c.ackMu.Lock()
	defer c.ackMu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.ackProducer == nil {
		return nil
	}
	c.ackProducer.Stop()
	c.ackProducer = nil
	return nil
}

func (c *Client) getAckProducerLocked() (*nsq.Producer, error) {
	if c.closed {
		return nil, ErrClientClosed
	}
	if c.nsqConfig.AckNSQDAddress == "" || c.nsqConfig.AckTopic == "" {
		return nil, fmt.Errorf("%w: ACK NSQ 地址或 Topic 未配置", ErrInvalidConfig)
	}
	if c.ackProducer != nil {
		return c.ackProducer, nil
	}
	producer, err := newNSQProducer(c.nsqConfig.AckNSQDAddress)
	if err != nil {
		return nil, fmt.Errorf("创建信桥回执 NSQ producer 失败: %w", err)
	}
	c.ackProducer = producer
	return producer, nil
}

func (c *Client) ensureOpen() error {
	c.ackMu.Lock()
	defer c.ackMu.Unlock()
	if c.closed {
		return ErrClientClosed
	}
	return nil
}
