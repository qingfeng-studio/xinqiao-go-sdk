package xinqiao

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsqio/go-nsq"
)

// Delivery is one raw NSQ message and its explicit transport acknowledgement methods.
type Delivery interface {
	Body() []byte
	Finish() error
	Requeue(delay time.Duration) error
}

// EventHandler receives raw 信桥 envelopes and decides when to finish or requeue each delivery.
type EventHandler func(context.Context, Delivery)

// EventConsumer receives 信桥 messages from the configured NSQ event topic.
type EventConsumer struct {
	address     string
	topic       string
	channel     string
	maxInFlight int
	maxAttempts uint16

	mu       sync.Mutex
	consumer *nsq.Consumer
	started  bool
}

type nsqDelivery struct {
	message  *nsq.Message
	body     []byte
	resolved atomic.Bool
}

func validateNSQConfig(config NSQConfig) error {
	if config.EventMaxInFlight < 0 {
		return fmt.Errorf("%w: EventMaxInFlight 不能小于零", ErrInvalidConfig)
	}
	if config.EventNSQDAddress != "" || config.EventTopic != "" || config.EventChannel != "" {
		if !validNSQDAddress(config.EventNSQDAddress) || !nsq.IsValidTopicName(config.EventTopic) ||
			strings.Contains(config.EventTopic, "#") || !nsq.IsValidChannelName(config.EventChannel) {
			return fmt.Errorf("%w: 事件消费地址、Topic 或 Channel 无效", ErrInvalidConfig)
		}
	}
	if config.AckNSQDAddress != "" || config.AckTopic != "" {
		if !validNSQDAddress(config.AckNSQDAddress) || !nsq.IsValidTopicName(config.AckTopic) {
			return fmt.Errorf("%w: 指令发布地址或 Topic 无效", ErrInvalidConfig)
		}
	}
	return nil
}

func validNSQDAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || len(address) > 255 || strings.ContainsAny(host, "/ \t\r\n") {
		return false
	}
	number, err := strconv.ParseUint(port, 10, 16)
	return err == nil && number > 0
}

// NewEventConsumer creates an unconnected consumer from the client's NSQ event settings.
func (c *Client) NewEventConsumer() (*EventConsumer, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if c.communicationType != CommunicationNSQ {
		return nil, fmt.Errorf("%w: 未选择 NSQ 通信", ErrInvalidConfig)
	}
	if c.nsqConfig.EventNSQDAddress == "" {
		return nil, fmt.Errorf("%w: event NSQ 地址、Topic 或 Channel 未配置", ErrInvalidConfig)
	}
	return &EventConsumer{
		address:     c.nsqConfig.EventNSQDAddress,
		topic:       c.nsqConfig.EventTopic,
		channel:     c.nsqConfig.EventChannel,
		maxInFlight: c.nsqConfig.EventMaxInFlight,
		maxAttempts: c.nsqConfig.EventMaxAttempts,
	}, nil
}

// Start connects the consumer and delivers raw envelopes until the context is canceled.
func (c *EventConsumer) Start(ctx context.Context, handler EventHandler) error {
	if ctx == nil || handler == nil {
		return fmt.Errorf("%w: NSQ consumer context 和 handler 不能为空", ErrInvalidConfig)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return errors.New("NSQ event consumer 已启动")
	}
	c.started = true
	config := c.consumerConfig()
	consumer, err := nsq.NewConsumer(c.topic, c.channel, config)
	if err != nil {
		c.started = false
		c.mu.Unlock()
		return fmt.Errorf("创建 NSQ event consumer 失败: %w", err)
	}
	consumer.AddHandler(nsq.HandlerFunc(func(message *nsq.Message) error {
		message.DisableAutoResponse()
		delivery := &nsqDelivery{
			message: message,
			body:    append([]byte(nil), message.Body...),
		}
		handler(ctx, delivery)
		return nil
	}))
	c.consumer = consumer
	c.mu.Unlock()

	if err := consumer.ConnectToNSQD(c.address); err != nil {
		consumer.Stop()
		<-consumer.StopChan
		c.mu.Lock()
		c.consumer = nil
		c.started = false
		c.mu.Unlock()
		return fmt.Errorf("连接 NSQD 失败: %w", err)
	}

	go func() {
		<-ctx.Done()
		_ = c.Stop()
	}()
	return nil
}

func (c *EventConsumer) consumerConfig() *nsq.Config {
	config := nsq.NewConfig()
	if c.maxInFlight > 0 {
		config.MaxInFlight = c.maxInFlight
	}
	if c.maxAttempts > 0 {
		config.MaxAttempts = c.maxAttempts
	}
	return config
}

// Stop stops the consumer and waits for its handlers to exit.
func (c *EventConsumer) Stop() error {
	c.mu.Lock()
	consumer := c.consumer
	if consumer == nil {
		c.mu.Unlock()
		return nil
	}
	c.consumer = nil
	c.mu.Unlock()

	consumer.Stop()
	<-consumer.StopChan
	return nil
}

// Body returns a copy of the original NSQ message body.
func (d *nsqDelivery) Body() []byte {
	return append([]byte(nil), d.body...)
}

// Finish explicitly acknowledges this NSQ delivery.
func (d *nsqDelivery) Finish() error {
	if !d.resolved.CompareAndSwap(false, true) {
		return ErrDeliveryResolved
	}
	d.message.Finish()
	return nil
}

// Requeue explicitly requeues this NSQ delivery using go-nsq's retry backoff.
func (d *nsqDelivery) Requeue(delay time.Duration) error {
	if delay < 0 {
		return errors.New("NSQ 重投延迟不能小于零")
	}
	if !d.resolved.CompareAndSwap(false, true) {
		return ErrDeliveryResolved
	}
	d.message.Requeue(delay)
	return nil
}
