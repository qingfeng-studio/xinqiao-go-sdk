package xinqiao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nsqio/go-nsq"
)

// AckStatus is a protocol-level event receipt status.
type AckStatus string

const (
	// AckReceived means the caller has accepted and processed the business event.
	AckReceived AckStatus = "received"
	// AckFailed means the caller reports that business-event processing failed.
	AckFailed AckStatus = "failed"
)

// eventAckCommand 保存业务系统对收到事件的处理回执。
type eventAckCommand struct {
	Type   string    `json:"type"`            // Fixed signal bridge command name.
	Status AckStatus `json:"status"`          // Protocol-defined receipt status.
	Error  string    `json:"error,omitempty"` // Optional processing failure detail.
}

func newEventAck(status AckStatus, detail string) (eventAckCommand, error) {
	if (status != AckReceived && status != AckFailed) ||
		len(detail) > 512 || !utf8.ValidString(detail) ||
		(status == AckReceived && detail != "") {
		return eventAckCommand{}, fmt.Errorf("%w: event_ack 参数无效", ErrInvalidEnvelope)
	}
	return eventAckCommand{Type: "event_ack", Status: status, Error: detail}, nil
}

// EncryptHTTPAck 生成原回调的加密响应，由接入方使用相同的 HTTP 状态码写回。
func (c *Client) EncryptHTTPAck(event HTTPEvent, httpStatus int, status AckStatus, detail string) ([]byte, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if c.communicationType != CommunicationHTTP {
		return nil, fmt.Errorf("%w: 未选择 HTTP 通信", ErrInvalidConfig)
	}
	if event.messageContext == "" || event.SourceSystem != c.sourceSystem ||
		httpStatus < 200 || httpStatus > 599 || httpStatus == 204 || httpStatus == 205 || httpStatus == 304 ||
		(status == AckReceived && httpStatus/100 != 2) {
		return nil, ErrInvalidEnvelope
	}
	command, err := newEventAck(status, detail)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(command)
	if err != nil {
		return nil, err
	}
	reply, err := encryptEnvelope(c.key, c.sourceSystem, event.messageContext, event.MessageID, httpStatus, body, "")
	if err != nil {
		return nil, err
	}
	return json.Marshal(reply)
}

// PublishEventAck 按调用方的处理结果发布 NSQ 回执，绑定身份通知应在本地绑定成功后才回执 received。
func (c *Client) PublishEventAck(ctx context.Context, messageID string, status AckStatus, detail string) error {
	if c.communicationType != CommunicationNSQ {
		return fmt.Errorf("%w: HTTP 回调请使用 EncryptHTTPAck", ErrInvalidConfig)
	}
	command, err := newEventAck(status, detail)
	if err != nil {
		return err
	}
	return c.publishCommand(ctx, messageID, command.Type, command)
}

// WechatUnbindEvent 保存业务系统完成本地解绑时的原绑定身份和发生时间。
type WechatUnbindEvent struct {
	AgentID string `json:"agent_id"` // 原业务主体外部标识
	AppID string `json:"app_id"` // 原公众号标识
	UserID string `json:"user_id"` // 业务账号标识
	OpenID string `json:"open_id"` // 原公众号下的微信用户标识
	OccurredAt int64 `json:"occurred_at"` // 本地解绑时间，Unix 秒
}

// wechatUnbindCommand 为解绑事件附加固定的信桥指令类型。
type wechatUnbindCommand struct {
	Type string `json:"type"` // 固定为 unbind
	WechatUnbindEvent // 原绑定身份和解绑时间
}

// PublishWechatUnbind 按所选方式通知信桥本地解绑结果，不执行解绑。
func (c *Client) PublishWechatUnbind(ctx context.Context, messageID string, event WechatUnbindEvent) error {
	for _, id := range []string{event.AgentID, event.AppID, event.UserID, event.OpenID} {
		if id == "" || !utf8.ValidString(id) || id != strings.TrimSpace(id) {
			return fmt.Errorf("%w: unbind 身份字段无效", ErrInvalidEnvelope)
		}
	}
	if utf8.RuneCountInString(event.AgentID) > 64 || utf8.RuneCountInString(event.UserID) > 64 ||
		len(event.AppID) > 64 || len(event.OpenID) > 128 ||
		event.OccurredAt <= 0 || event.OccurredAt > 253402300799 {
		return fmt.Errorf("%w: unbind 参数无效", ErrInvalidEnvelope)
	}
	command := wechatUnbindCommand{Type: "unbind", WechatUnbindEvent: event}
	return c.publishCommand(ctx, messageID, command.Type, command)
}

// WechatTextRequest 保存调用方提供的客服文本发送参数。
type WechatTextRequest struct {
	AgentID string `json:"agent_id"` // 业务主体外部标识
	AppID string `json:"app_id"` // 当前关联的公众号
	OpenID string `json:"open_id"` // 接收人的公众号身份
	Content string `json:"content"` // 客服文本
}

// WechatTemplateRequest 保存调用方提供的模板消息参数。
type WechatTemplateRequest struct {
	AgentID string `json:"agent_id"` // 业务主体外部标识
	OpenID string `json:"open_id"` // 接收人的公众号身份
	TemplateCode string `json:"template_code"` // 业务模板编码
	Data map[string]string `json:"data"` // 业务模板变量
	URL string `json:"url,omitempty"` // 可选跳转地址
}

var templateCodePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)

func validWechatTarget(agentID, openID string) bool {
	return agentID != "" && len(agentID) <= 64 && utf8.ValidString(agentID) &&
		openID != "" && len(openID) <= 128 && utf8.ValidString(openID)
}

func validWechatText(value string) bool {
	return len(value) <= 2048 && strings.TrimSpace(value) != "" && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

// SendWechatText 提交一次客服文本指令，实际发送结果通过事件通知。
func (c *Client) SendWechatText(ctx context.Context, messageID string, input WechatTextRequest) error {
	if !validWechatTarget(input.AgentID, input.OpenID) || input.AppID == "" || len(input.AppID) > 64 ||
		!utf8.ValidString(input.AppID) || !validWechatText(input.Content) {
		return fmt.Errorf("%w: send_text 参数无效", ErrInvalidEnvelope)
	}
	// command 为客服文本附加固定指令类型。
	command := struct {
		Type string `json:"type"` // 固定为 send_text
		WechatTextRequest // 调用方的原始文本参数
	}{Type: "send_text", WechatTextRequest: input}
	return c.publishCommand(ctx, messageID, command.Type, command)
}

// SendWechatTemplate 提交一次模板消息指令，模板授权及映射由信桥判断。
func (c *Client) SendWechatTemplate(ctx context.Context, messageID string, input WechatTemplateRequest) error {
	if !validWechatTarget(input.AgentID, input.OpenID) || !templateCodePattern.MatchString(input.TemplateCode) ||
		len(input.Data) == 0 || len(input.Data) > 6 {
		return fmt.Errorf("%w: send_template 参数无效", ErrInvalidEnvelope)
	}
	for key, value := range input.Data {
		switch key {
		case "first_context", "second_context", "third_context", "fourth_context", "fifth_context", "sixth_context":
			if !validWechatText(value) {
				return fmt.Errorf("%w: 模板变量内容无效", ErrInvalidEnvelope)
			}
		default:
			return fmt.Errorf("%w: 模板变量名无效", ErrInvalidEnvelope)
		}
	}
	if input.URL != "" {
		target, err := url.Parse(input.URL)
		if err != nil || len(input.URL) > 2048 || !utf8.ValidString(input.URL) || strings.ContainsAny(input.URL, "\x00\r\n") ||
			(target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" || target.User != nil {
			return fmt.Errorf("%w: 模板跳转地址无效", ErrInvalidEnvelope)
		}
	}
	// command 为模板参数附加固定指令类型。
	command := struct {
		Type string `json:"type"` // 固定为 send_template
		WechatTemplateRequest // 调用方的原始模板参数
	}{Type: "send_template", WechatTemplateRequest: input}
	return c.publishCommand(ctx, messageID, command.Type, command)
}

// publishCommand 仅通过所选方式投递一次，消息编号只放在外层信封。
func (c *Client) publishCommand(ctx context.Context, messageID, kind string, command any) error {
	if ctx == nil {
		return errors.New("context 不能为空")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !messageIDPattern.MatchString(messageID) {
		return fmt.Errorf("%w: %s 参数无效", ErrInvalidEnvelope, kind)
	}
	if c.communicationType == CommunicationHTTP {
		_, err := c.post(ctx, commandPath, messageID, command)
		return err
	}
	body, err := json.Marshal(command)
	if err != nil {
		return err
	}
	envelope, err := encryptEnvelope(
		c.key, c.sourceSystem, nsqMessageContext, "", 0, body, messageID,
	)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	if len(raw) > maxMessageBytes {
		return ErrInvalidEnvelope
	}

	c.ackMu.Lock()
	defer c.ackMu.Unlock()
	producer, err := c.getAckProducerLocked()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := producer.Publish(c.nsqConfig.AckTopic, raw); err != nil {
		return fmt.Errorf("发布 %s 到 NSQ 失败: %w", kind, err)
	}
	return nil
}

func newNSQProducer(address string) (*nsq.Producer, error) {
	producer, err := nsq.NewProducer(address, nsq.NewConfig())
	if err != nil {
		return nil, err
	}
	if err := producer.Ping(); err != nil {
		producer.Stop()
		return nil, err
	}
	return producer, nil
}
