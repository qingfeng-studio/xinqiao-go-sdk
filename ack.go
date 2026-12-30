package xinqiao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// PublishEventAck 按调用方的处理结果发布回执，绑定身份通知应在本地绑定成功后才回执 received。
func (c *Client) PublishEventAck(ctx context.Context, messageID string, status AckStatus, detail string) error {
	if (status != AckReceived && status != AckFailed) ||
		len(detail) > 512 || !utf8.ValidString(detail) ||
		(status == AckReceived && detail != "") {
		return fmt.Errorf("%w: event_ack 参数无效", ErrInvalidEnvelope)
	}
	command := eventAckCommand{Type: "event_ack", Status: status, Error: detail}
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

// PublishWechatUnbind 发布一次本地解绑通知，仅返回 NSQ 发布结果，不等待信桥处理。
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

// publishCommand 复用信桥监听 Topic，消息编号只放在外层信封。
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
	if len(raw) > maxNSQBodyBytes {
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
