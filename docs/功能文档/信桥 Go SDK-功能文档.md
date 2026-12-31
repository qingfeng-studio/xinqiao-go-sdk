# 信桥 Go SDK

## 目标

为 Go 业务系统封装信桥通信协议与传输能力。按[业务事件通知-功能文档.md](../../../youxiaodi/docs/功能文档/业务事件通知-功能文档.md#通信配置)选择 HTTP 或 NSQ，事件、回执、解绑及消息指令使用同一方式。公众号状态查询、二维码申请和微信单点登录请求仍使用加密 HTTP。

SDK 不承载接入方业务流程，不决定用户是否有权限登录。

## 功能范围

| 能力 | SDK 负责 | 接入方负责 |
|---|---|---|
| HTTP 通信 | 按信桥协议构造、加密、发送请求，校验并解密响应 | 提供请求字段和处理调用结果 |
| 微信单点登录 | 申请认证地址、兑换授权码、发起统一退出，复用事件接收和显式回执 | 关联浏览器、匹配本地账号、管理会话和待选记录、判断注销范围 |
| 公众号状态查询 | 按 `agent_id` 查询当前业务系统下该主体关联的公众号，返回信桥的状态数据 | 根据查询结果选择绑定范围、判断能否执行业务操作 |
| 二维码申请 | 发送调用方给定的 `agent_id`、`type`、`params`、`expire_seconds`，返回二维码结果 | 选择场景值并解释业务参数 |
| 解绑通知 | 按调用方提供的原绑定身份和事件信息向信桥发送通知 | 校验权限、完成本地解绑、异步发起通知 |
| 客服文本和模板消息 | 按所选方式传输发送指令，支持接收发送结果事件 | 提供业务参数、处理发送结果 |
| HTTP 回调 | 校验并解密事件请求，按调用方提供的处理结果生成加密响应 | 提供回调入口，核对业务归属、幂等处理并返回响应 |
| NSQ 监听 | 创建消费者并将原始消息体及消息操作句柄交给调用方 | 决定何时完成或重投 NSQ 消息 |
| 消息解密 | 显式解密调用方传入的信桥加密信封 | 决定何时解密及如何处理明文事件 |
| 事件回执 | 将 `event_ack` 封装为 HTTP 回调响应或 NSQ 回执消息 | 明确提供对应事件的实际处理结果 |

SDK 不映射 `open_id` 与业务用户，不维护账号白名单、登录会话、Cookie、权限或数据库，不根据 `qrcode_type` 执行业务流程。

## 配置

客户端配置：

| 字段 | 类型 | 说明 |
|---|---|---|
| `BaseURL` | string | 信桥业务 HTTP 服务地址 |
| `SourceSystem` | string | 信桥登记的业务系统标识 |
| `CommunicationKey` | string | 双向通信密钥，仅保存在服务端 |
| `CommunicationType` | string | 留空默认 `http`；使用 NSQ 时显式填写 `nsq`，不根据队列配置推断 |
| `HTTPClient` | `*http.Client` | 可选 HTTP 客户端；未提供时使用 SDK 默认客户端 |
| `NSQ` | `NSQConfig` | 仅 NSQ 模式使用，事件消费组和指令发布组各自完整填写或全部留空 |

接入方选择与信桥登记一致的通信方式。HTTP 模式不要求 NSQ 配置，不创建 NSQ 消费者或生产者。NSQ 模式按需分别指定事件消费的 NSQD、Topic、Channel，以及回执、解绑通知和发送指令发布的 NSQD 和 Topic。仅使用公众号状态查询、二维码申请时也无需提供 NSQ 配置。
`EventMaxInFlight` 和 `EventMaxAttempts` 控制 go-nsq consumer；传 `0` 使用 go-nsq 默认值。

## 公开 API

### 客户端与二维码申请

```go
type Config struct {
    BaseURL          string
    SourceSystem     string
    CommunicationKey string
    CommunicationType string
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

type QRCodeRequest struct {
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

func (c *Client) CreateQRCode(ctx context.Context, request QRCodeRequest) (QRCode, error)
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

### 微信单点登录

- `RequestWechatSSO` 返回 `WechatSSOAddress`，核对 HTTPS 认证地址和请求编号。接入方保存浏览器与请求的对应关系并处理跳转。
- `ExchangeWechatSSO` 接收 `WechatSSOExchangeRequest`，核对响应来源和主体，返回 `WechatSSOIdentity` 中的公众号身份、`SID` 和原会话到期时间。SDK 不续期、不签发业务令牌、不上报登录结果。
- `LogoutWechatSSO` 仅提交 `sid`，确认信桥已注销统一会话，不等待其他系统完成退出。
- `wechat.sso_logout` 沿用 HTTP 或 NSQ 事件通道。业务系统按明确的 `logout_scope` 处理，SDK 不要求所有事件都包含主体，不代为注销或回执。

三个请求均使用 HTTPS 和现有加密信封，不自动重试。参数、错误见[信桥 Go SDK-接口文档.md](../接口文档/信桥%20Go%20SDK-接口文档.md#微信单点登录)，调用与接收示例见 [README.md](../../README.md#微信单点登录)。

### 解绑通知

接入方完成本地解绑后显式调用 SDK 发送 HTTP 或 NSQ 通知，不请求信桥解除绑定。业务系统身份取自客户端 `SourceSystem`，传递原主体、原公众号、业务账号、原微信身份、发生时间和事件编号。SDK 不查询当前公众号或绑定关系，不修改接入方数据，也不隐式重试。

NSQ 发布成功不代表信桥已记录事件。两种方式的通知结果均不决定本地解绑结果。解绑通知与新绑定回执是两项独立操作，见[业务事件通知-功能文档.md](../../../youxiaodi/docs/功能文档/业务事件通知-功能文档.md#绑定与解绑事件)。

### HTTP 事件与业务指令

接入方通过 `DecryptHTTPEvent` 校验回调请求的来源、时间、实际路径和密文，取得原消息编号、nonce 和事件正文。接入方负责防重放及业务幂等。完成本地处理后将原事件、HTTP 状态码、回执状态及失败原因传给 `EncryptHTTPAck`，将生成的加密响应直接写回，不再另发回执。SDK 不根据 HTTP 状态或收到请求自动确认业务成功。

`PublishWechatUnbind`、`SendWechatText` 和 `SendWechatTemplate` 按所选方式向信桥发送指令。HTTP 指令超时为 5 秒，NSQ 指令复用回执发布端，不重试或切换方式。文本和模板指令不按编号去重，调用成功不表示微信已送达。接入方通过所选方式接收 `wechat.send_result`，按外层消息编号关联指令。详见[信桥 Go SDK-接口文档.md](../接口文档/信桥%20Go%20SDK-接口文档.md#业务指令)。

### NSQ 消费与显式解密

消费者向调用方交付原始信封，不在后台替调用方解密或执行业务：

```go
type Delivery interface {
    Body() []byte
    Finish() error
    Requeue(delay time.Duration) error
}

func (c *Client) NewEventConsumer() (*EventConsumer, error)
func (c *EventConsumer) Start(ctx context.Context, handler EventHandler) error
func (c *EventConsumer) Stop() error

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

HTTP 回执见[HTTP 事件与业务指令](#http-事件与业务指令)。以下为 NSQ 回执：

```go
type AckStatus string

const (
    AckReceived AckStatus = "received"
    AckFailed   AckStatus = "failed"
)

func (c *Client) PublishEventAck(ctx context.Context, messageID string, status AckStatus, detail string) error
```

调用方传入收到事件的外层 `message_id`。SDK 为回执生成新的 nonce 并按信桥协议加密发布，不自动回执。对绑定身份通知，接入方按本地绑定结果选择 `received` 或 `failed`，不能仅因收到通知就确认绑定成功。

## 通信规则

- 公众号状态查询使用 `POST /api/business/wechat/status`，二维码申请使用 `POST /api/business/wechat/qrcode`。两者复用信桥 HTTP 加密信封，AAD context 使用各自实际的 HTTP 方法和路径，请求状态为 `0`，响应按实际 HTTP 状态解密并核对 `reply_to`。
- HTTP 指令使用 `POST /api/business/wechat/command`；���调使用 `POST` 加空格及原回调路径。响应使用实际状态码，`reply_to` 关联请求编号。
- NSQ 事件、回执及业务指令使用 context `nsq`、状态 `0`、空 `reply_to`。回执外层 `message_id` 沿用对应事件编号，每次加密生成新 nonce。
- HTTP 和 NSQ 信封按信桥当前协议严格校验；密钥、完整密文和解密正文不得写入 SDK 日志。
- SDK 不自动重试公众号状态查询、二维码申请或解绑通知。
- 二维码 HTTP 请求不跟随重定向；redirect 响应原样交给调用方检查。
- NSQ `Finish`/`Requeue` 与向信桥发送 `event_ack` 是分开的操作，由接入方明确调用。

## 验收标准

1. Go 接入方可通过版本化 Go module 引入 SDK，无须复制 SDK 源文件。
2. 二维码申请通过信桥协议加密请求并解密响应，返回 `short_code`、`qrcode_url`、`expires_at`。
3. SDK 不限制 `type` 为特定业务场景，不解释、改写或补齐 `params`。
4. NSQ 消费接口可交付原始信封，调用方可显式调用 SDK 解密，并独立控制 NSQ `Finish` 或 `Requeue`。
5. 事件回执由调用方显式触发，HTTP 响应关联原请求，NSQ 回执沿用事件的外层 `message_id`。
6. SDK 不实现 OpenID 账号映射、登录权限、登录态或业务数据库操作。
7. SDK 不隐式重试二维码申请、自动处理业务事件或自动发送业务回执。
8. SDK 的信封字段、AAD、加密结果和错误校验与信桥协议一致。
9. 无需配置 NSQ 即可按主体查询公众号状态。成功时返回上述四个字段，未配置时保留 `status=null`，不与禁用混淆；查询失败返回对应错误，不自动重试。
10. 公众号切换后仍可按原身份发布[解绑通知](#解绑通知)，不请求信桥执行解绑。发布失败对调用方可见，不自动重试或回滚本地解绑。
11. 不配置 NSQ 即可接收并校验 HTTP 事件、生成加密回执和发送业务指令。两种方式均支持发送结果通知；无效信封不能作为可信业务事件，通信失败不切换方式。
12. 两种通信模式均可申请认证地址、兑换授权码、发起统一退出，并可接收系统级或主体级退出通知和显式回执。返回的身份和到期时间与信桥一致，接口错误对接入方可见。

## 暂不包含

- Web 页面、登录二维码展示页面和浏览器轮询。
- 业务账号白名单、OpenID 绑定、登录会话及权限管理。
- 业务系统数据库 schema 或登录结果存储。
- 自动业务重试、自动补发、自动事件回执策略。
- 非 Go 语言 SDK。
