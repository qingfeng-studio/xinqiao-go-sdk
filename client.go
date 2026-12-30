package xinqiao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nsqio/go-nsq"
)

const qrcodePath = "/api/business/wechat/qrcode" // 公众号二维码申请路径
const commandPath = "/api/business/wechat/command" // HTTP 业务指令路径
const CommunicationHTTP = "http" // HTTP 事件回调和业务指令
const CommunicationNSQ = "nsq" // NSQ 双向通信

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
	CommunicationType string // 事件和指令的通信方式，留空使用 HTTP
	HTTPClient       *http.Client // Optional HTTP client; nil uses the SDK default.
	NSQ              NSQConfig    // NSQ 模式下的事件消费、回执和指令发布配置
}

// NSQConfig contains independent event receive and command publish settings.
type NSQConfig struct {
	EventNSQDAddress string // NSQD address that receives 信桥 events.
	EventTopic       string // Topic used by 信桥 to publish events.
	EventChannel     string // Channel used by this business-system consumer.
	EventMaxInFlight int    // Optional consumer concurrency; zero uses go-nsq's default.
	EventMaxAttempts uint16 // Optional delivery attempt limit; zero uses go-nsq's default.
	AckNSQDAddress   string // 接收回执、解绑和发送指令的 NSQD 地址
	AckTopic         string // Topic configured as the 信桥 listener topic.
}

// Client calls 信桥 and handles its encrypted message protocol.
type Client struct {
	baseURL      string // 信桥业务接口地址
	sourceSystem string // 业务系统标识
	key          []byte // 双向通信密钥
	httpClient   *http.Client // 业务 HTTP 客户端
	communicationType string // 事件和指令共用的通信方式
	nsqConfig    NSQConfig // NSQ 收发配置

	ackMu       sync.Mutex // 保护发布端和关闭状态
	ackProducer *nsq.Producer // 回执和指令共用的发布端
	closed      bool // 客户端是否已关闭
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
	switch config.CommunicationType {
	case "", CommunicationHTTP:
		config.CommunicationType = CommunicationHTTP
	case CommunicationNSQ:
		if err := validateNSQConfig(config.NSQ); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: CommunicationType", ErrInvalidConfig)
	}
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
		communicationType: config.CommunicationType,
		nsqConfig:    config.NSQ,
	}, nil
}

func rejectRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// CreateQRCode encrypts and submits one QR-code request; it does not retry the request.
func (c *Client) CreateQRCode(ctx context.Context, input QRCodeRequest) (QRCode, error) {
	var result QRCode
	data, err := c.post(ctx, qrcodePath, "", input)
	if err != nil {
		return result, err
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return QRCode{}, fmt.Errorf("%w: invalid QR-code data", ErrInvalidEnvelope)
	}
	if result.ShortCode == "" || result.QRCodeURL == "" || result.ExpiresAt <= 0 {
		return QRCode{}, fmt.Errorf("%w: incomplete QR-code data", ErrInvalidEnvelope)
	}
	return result, nil
}

// HTTPEvent 保留已认证的事件信封和回调路径，供调用方处理后生成关联回执。
type HTTPEvent struct {
	Envelope // 原事件信封，包含消息编号和防重放所需的 nonce
	messageContext string // 原请求用于认证的方法和路径
}

// DecryptHTTPEvent 读取并认证回调请求；接入方负责跨实例防重放及业务幂等。
func (c *Client) DecryptHTTPEvent(request *http.Request) (HTTPEvent, []byte, error) {
	if err := c.ensureOpen(); err != nil {
		return HTTPEvent{}, nil, err
	}
	if c.communicationType != CommunicationHTTP {
		return HTTPEvent{}, nil, fmt.Errorf("%w: 未选择 HTTP 通信", ErrInvalidConfig)
	}
	if request == nil || request.Method != http.MethodPost || request.URL == nil || request.Body == nil {
		return HTTPEvent{}, nil, ErrInvalidEnvelope
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return HTTPEvent{}, nil, ErrInvalidEnvelope
	}
	path := request.URL.Path
	if path == "" {
		path = "/"
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, maxMessageBytes+1))
	if err != nil {
		return HTTPEvent{}, nil, fmt.Errorf("读取信桥回调失败: %w", err)
	}
	envelope, err := decodeEnvelope(body, maxMessageBytes)
	if err != nil || !validHTTPTime(envelope.Timestamp) {
		return HTTPEvent{}, nil, ErrInvalidEnvelope
	}
	messageContext := http.MethodPost + " " + path
	plaintext, err := decryptEnvelope(c.key, envelope, c.sourceSystem, messageContext, 0)
	if err != nil {
		return HTTPEvent{}, nil, err
	}
	return HTTPEvent{Envelope: envelope, messageContext: messageContext}, plaintext, nil
}

// DecryptEvent validates and decrypts a raw 信桥 NSQ envelope without interpreting its business body.
func (c *Client) DecryptEvent(body []byte) (Envelope, []byte, error) {
	if err := c.ensureOpen(); err != nil {
		return Envelope{}, nil, err
	}
	if c.communicationType != CommunicationNSQ {
		return Envelope{}, nil, fmt.Errorf("%w: 未选择 NSQ 通信", ErrInvalidConfig)
	}
	envelope, err := decodeEnvelope(body, maxMessageBytes)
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
		return nil, fmt.Errorf("创建信桥指令 NSQ producer 失败: %w", err)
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

// WechatStatus 保存信桥返回的主体当前公众号配置和管理状态。
type WechatStatus struct {
	AgentID      string `json:"agent_id"`      // 业务系统内主体标识
	AppID        string `json:"app_id"`        // 公众号标识，未关联时为空
	ConfigStatus int    `json:"config_status"` // 配置进度
	Status       *int   `json:"status"`        // 管理状态，未配置时为空
}

// GetWechatStatus 查询主体的当前公众号，不缓存、不判断业务可用性。
func (c *Client) GetWechatStatus(ctx context.Context, agentID string) (WechatStatus, error) {
	data, err := c.post(ctx, "/api/business/wechat/status", "", map[string]string{"agent_id": agentID})
	if err != nil {
		return WechatStatus{}, err
	}
	var status WechatStatus
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &status) != nil || json.Unmarshal(data, &fields) != nil || status.AgentID == "" ||
		fields["status"] == nil || fields["app_id"] == nil || fields["config_status"] == nil ||
		string(fields["app_id"]) == "null" || string(fields["config_status"]) == "null" {
		return WechatStatus{}, fmt.Errorf("%w: invalid WeChat status data", ErrInvalidEnvelope)
	}
	return status, nil
}

func (c *Client) post(ctx context.Context, path, messageID string, input any) (json.RawMessage, error) {
	if ctx == nil {
		return nil, errors.New("context 不能为空")
	}
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	plaintext, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("序列化HTTP请求失败: %w", err)
	}
	envelope, err := encryptEnvelope(c.key, c.sourceSystem, http.MethodPost+" "+path, "", 0, plaintext, messageID)
	if err != nil {
		return nil, fmt.Errorf("加密HTTP请求失败: %w", err)
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("序列化信桥信封失败: %w", err)
	}
	limit := maxHTTPBodyBytes
	client := c.httpClient
	if path == commandPath {
		limit = maxMessageBytes
		// 指令使用独立超时，不修改查询、二维码或调用方共享的客户端。
		commandClient := *client
		commandClient.Timeout = 5 * time.Second
		client = &commandClient
	}
	if len(body) > limit {
		return nil, fmt.Errorf("%w: HTTP 请求超过 %d 字节", ErrInvalidEnvelope, limit)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("调用信桥HTTP接口失败: %w", err)
	}
	defer response.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxMessageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取信桥HTTP响应失败: %w", err)
	}
	if len(responseBody) > maxMessageBytes {
		return nil, fmt.Errorf("%w: HTTP 响应超过 %d 字节", ErrInvalidEnvelope, maxMessageBytes)
	}
	if len(responseBody) == 0 {
		return nil, &HTTPStatusError{HTTPStatus: response.StatusCode}
	}

	responseEnvelope, err := decodeEnvelope(responseBody, maxMessageBytes)
	if err != nil {
		return nil, err
	}
	if responseEnvelope.ReplyTo != envelope.MessageID {
		return nil, ErrInvalidEnvelope
	}
	if path == commandPath && (responseEnvelope.Nonce == envelope.Nonce || !validHTTPTime(responseEnvelope.Timestamp)) {
		return nil, ErrInvalidEnvelope
	}
	responsePlaintext, err := decryptEnvelope(
		c.key, responseEnvelope, c.sourceSystem, http.MethodPost+" "+path, response.StatusCode,
	)
	if err != nil {
		return nil, err
	}

	var businessResponse struct {
		Code    string          `json:"code"`    // Signal Bridge business result code.
		Message string          `json:"message"` // Localized result description.
		Data    json.RawMessage `json:"data"`    // Business data on success.
	}
	if err := json.Unmarshal(responsePlaintext, &businessResponse); err != nil {
		return nil, fmt.Errorf("%w: invalid business response", ErrInvalidEnvelope)
	}
	if path == commandPath && (businessResponse.Code == "" || string(businessResponse.Data) != "null") {
		return nil, ErrInvalidEnvelope
	}
	if businessResponse.Code != "SUCCESS" {
		return nil, &BusinessError{
			HTTPStatus: response.StatusCode,
			Code:       businessResponse.Code,
			Message:    businessResponse.Message,
		}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, &HTTPStatusError{HTTPStatus: response.StatusCode}
	}
	if path == commandPath {
		return nil, nil
	}
	if len(bytes.TrimSpace(businessResponse.Data)) == 0 ||
		bytes.Equal(bytes.TrimSpace(businessResponse.Data), []byte("null")) {
		return nil, fmt.Errorf("%w: missing business data", ErrInvalidEnvelope)
	}
	return businessResponse.Data, nil
}
