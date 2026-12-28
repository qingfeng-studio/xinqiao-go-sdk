package xinqiao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type eventAckCommand struct {
	Type   string    `json:"type"`            // Fixed signal bridge command name.
	Status AckStatus `json:"status"`          // Protocol-defined receipt status.
	Error  string    `json:"error,omitempty"` // Optional processing failure detail.
}

// PublishEventAck publishes a caller-selected event receipt to the configured signal bridge listener topic.
func (c *Client) PublishEventAck(ctx context.Context, messageID string, status AckStatus, detail string) error {
	if ctx == nil {
		return errors.New("context 不能为空")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !messageIDPattern.MatchString(messageID) ||
		(status != AckReceived && status != AckFailed) ||
		len(detail) > 512 || !utf8.ValidString(detail) ||
		(status == AckReceived && detail != "") {
		return fmt.Errorf("%w: event_ack 参数无效", ErrInvalidEnvelope)
	}
	body, err := json.Marshal(eventAckCommand{Type: "event_ack", Status: status, Error: detail})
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
		return fmt.Errorf("发布 event_ack 到 NSQ 失败: %w", err)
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
