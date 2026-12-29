# 信桥 Go SDK

## 目标

为 Go 业务系统封装信桥通信协议与传输能力，避免每个接入方重复实现 HTTP 加解密、公众号状态查询、二维码申请、微信解绑、NSQ 监听和事件回执。

SDK 不承载接入方业务流程，不决定用户是否有权限登录。

## 功能范围

| 能力 | SDK 负责 | 接入方负责 |
|---|---|---|
| HTTP 通信 | 按信桥协议构造、加密、发送请求，校验并解密响应 | 提供请求字段和处理调用结果 |
| 公众号状态查询 | 按 `agent_id` 查询当前业务系统下该主体关联的公众号，返回信桥的状态数据 | 根据查询结果选择绑定范围、判断能否执行业务操作 |
| 二维码申请 | 发送调用方给定的 `agent_id`、`type`、`params`、`expire_seconds`，返回二维码结果 | 选择场景值并解释业务参数 |
| 微信解绑 | 按调用方指定的身份同步请求信桥解绑，返回结果或错误 | 校验操作人权限，确定目标绑定，处理本地绑定数据 |
| NSQ 监听 | 创建消费者并将原始消息体及消息操作句柄交给调用方 | 决定何时完成或重投 NSQ 消息 |
| 消息解密 | 显式解密调用方传入的信桥加密信封 | 决定何时解密及如何处理明文事件 |
| 事件回执 | 按协议构造并发送 `event_ack` | 决定是否发送、何时发送及回执状态 |

SDK 不映射 `open_id` 与业务用户，不维护账号白名单、登录会话、Cookie、权限或数据库，不根据 `qrcode_type` 执行业务流程。

## 配置

客户端配置暂定包含：

| 字段 | 类型 | 说明 |
|---|---|---|
| `BaseURL` | string | 信桥业务 HTTP 服务地址 |
| `SourceSystem` | string | 信桥登记的业务系统标识 |
| `CommunicationKey` | string | 双向通信密钥，仅保存在服务端 |
| `HTTPClient` | `*http.Client` | 可选 HTTP 客户端；未提供时使用 SDK 默认客户端 |

NSQ 使用独立配置，调用方分别指定事件消费的 NSQD、Topic、Channel，以及回执发布的 NSQD 和 Topic。不得把 NSQ 消费确认和信桥 `event_ack` 混为一项操作。
仅使用公众号状态查询、二维码申请或微信解绑等 HTTP 能力时，NSQ 配置可以不提供。
`EventMaxInFlight` 和 `EventMaxAttempts` 控制 go-nsq consumer；传 `0` 使用 go-nsq 默认值。

## 公开 API

### 客户端与二维码申请

```go
type Config struct {
    BaseURL          string
    SourceSystem     string
    CommunicationKey string
    HTTPClient       *http.Client
    NSQ              NSQConfig
}

func NewClient(config Config) (*Client, error)

type NSQConfig struct {
    EventNSQDAddress string
    EventTopic       string
    EventChannel     string
    EventMaxInFlight int
    EventMaxAttempts uint16
    AckNSQDAddress   string
    AckTopic         string
}

type CreateQRCodeRequest struct {
    AgentID       string
    Type          string
    Params        json.RawMessage
    ExpireSeconds int
}

type QRCode struct {
    ShortCode string
    QRCodeURL string
    ExpiresAt int64
}

func (c *Client) CreateQRCode(ctx context.Context, request CreateQRCodeRequest) (QRCode, error)
```

`Type` 和 `Params` 按调用方输入传递。SDK 不按类型补业务字段、设置场景默认有效期或解释 `Params`。通信协议格式与密文安全校验由 SDK 负责，业务字段校验由信桥接口和接入方各自负责。

### 公众号状态查询

调用方通过 `Client.GetWechatStatus(ctx, agentID)` 查询指定主体。业务系统身份取自客户端的 `SourceSystem`，请求正文只传字符串 `agent_id`。

| 成功响应的 `data` 字段 | 类型 | 含义 |
|---|---|---|
| `agent_id` | string | 本次查询的业务主体 ID |
| `app_id` | string | 当前关联的公众号 AppID，未配置时为空字符串 |
| `config_status` | integer | 配置状态：0 未配置、1 配置中、2 已完成 |
| `status` | integer 或 null | 管理状态：0 禁用、1 启用，未配置时为 `null` |

SDK 保留未配置、禁用和启用的区别，不把查询成功解释为公众号可用。主体不存在等业务错误、HTTP 错误和协议错误沿用现有 HTTP 错误处理，不将查询失败转换为未配置。SDK 不决定用户绑定或登录结果。

### 微信解绑

接入方显式调用 `Client.UnbindWechat`。业务系统身份取自客户端 `SourceSystem`，请求正文只传四个必填字符串：主体 `agent_id`、当前公众号 `app_id`、目标业务账号 `user_id` 和待解除的微信 `open_id`。SDK 不查询或补全绑定关系。字段限制及错误码见[微信公众号管理-接口文档.md](../../../youxiaodi/docs/接口文档/微信公众号管理-接口文档.md#业务系统微信解绑)。

- 只有 HTTP 200、`code=SUCCESS` 且 `data.unbound=true` 才确认信桥端解绑成功。目标账号原本无记录或已解绑也返回成功，不表示本次一定修改了记录。
- 主体不存在、公众号不匹配或账号已绑定其他微信时，返回信桥业务错误。通信失败、请求取消或响应无法校验时，不能确认解绑成功。
- SDK 不发送事件回执，不修改本地账号。接入方决定是否重试；重试时保持目标身份不变，SDK 为每次调用生成新的请求信封。

### NSQ 消费与显式解密

消费者向调用方交付原始信封，不在后台替调用方解密或执行业务：

```go
type Delivery interface {
    Body() []byte
    Finish() error
    Requeue(delay time.Duration) error
}

type EventConsumer interface {
    Start(ctx context.Context, handler func(context.Context, Delivery)) error
    Stop() error
}

func (c *Client) NewEventConsumer() (*EventConsumer, error)

type Envelope struct {
    SourceSystem string
    MessageID    string
    ReplyTo      string
    Timestamp    int64
    Nonce        string
    Data         string
}

func (c *Client) DecryptEvent(body []byte) (Envelope, []byte, error)
```

调用方显式调用 `DecryptEvent`，得到经过信桥协议校验的外层信息和业务正文，再自行解析事件及处理业务。SDK 不根据 handler 的返回或业务内容自动调用 `Finish`、`Requeue`。

### 信桥事件回执

```go
type AckStatus string

const (
    AckReceived AckStatus = "received"
    AckFailed   AckStatus = "failed"
)

func (c *Client) PublishEventAck(ctx context.Context, messageID string, status AckStatus, detail string) error
```

调用方传入收到事件的外层 `message_id`。SDK 为回执生成新的 nonce 并按信桥协议加密发布；是否发送回执及选择何种状态由调用方决定。

## 通信规则

- 公众号状态查询使用 `POST /api/business/wechat/status`，二维码申请使用 `POST /api/business/wechat/qrcode`，微信解绑使用 `POST /api/business/wechat/unbind`。三者复用信桥 HTTP 加密信封，AAD context 使用各自实际的 HTTP 方法和路径，请求状态为 `0`，响应按实际 HTTP 状态解密并核对 `reply_to`。
- NSQ 事件及回执使用 context `nsq`、状态 `0`、空 `reply_to`。回执外层 `message_id` 沿用对应事件编号，每次加密生成新 nonce。
- HTTP 和 NSQ 信封按信桥当前协议严格校验；密钥、完整密文和解密正文不得写入 SDK 日志。
- SDK 不自动重试公众号状态查询、二维码申请或微信解绑。
- 二维码 HTTP 请求不跟随重定向；redirect 响应原样交给调用方检查。
- NSQ `Finish`/`Requeue` 与向信桥发送 `event_ack` 是分开的操作，由接入方明确调用。

## 验收标准

1. Go 接入方可通过版本化 Go module 引入 SDK，无须复制 SDK 源文件。
2. 二维码申请通过信桥协议加密请求并解密响应，返回 `short_code`、`qrcode_url`、`expires_at`。
3. SDK 不限制 `type` 为特定业务场景，不解释、改写或补齐 `params`。
4. NSQ 消费接口可交付原始信封，调用方可显式调用 SDK 解密，并独立控制 NSQ `Finish` 或 `Requeue`。
5. 事件回执由调用方显式触发，并沿用关联事件的外层 `message_id`。
6. SDK 不实现 OpenID 账号映射、登录权限、登录态或业务数据库操作。
7. SDK 不隐式重试二维码申请、自动处理业务事件或自动发送业务回执。
8. SDK 的信封字段、AAD、加密结果和错误校验与信桥协议一致。
9. 无需配置 NSQ 即可按主体查询公众号状态。成功时返回上述四个字段，未配置时保留 `status=null`，不与禁用混淆；查询失败返回对应错误，不自动重试。
10. 无需配置 NSQ 即可显式调用微信解绑。按[微信解绑](#微信解绑)的条件确认成功，重复解绑可成功，绑定冲突、通信异常或结果不完整时返回错误。

## 暂不包含

- Web 页面、登录二维码展示页面和浏览器轮询。
- 业务账号白名单、OpenID 绑定、登录会话及权限管理。
- 业务系统数据库 schema 或登录结果存储。
- 自动业务重试、自动补发、自动事件回执策略。
- 非 Go 语言 SDK。
