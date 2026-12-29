# 信桥 Go SDK

## 安装与包

- Go module：`github.com/qingfeng-studio/xinqiao-go-sdk`
- Go 版本：1.22 或更新版本。
- 导入包名：`xinqiao`。

## 创建客户端

```go
type Config struct {
    BaseURL          string
    SourceSystem     string
    CommunicationKey string
    HTTPClient       *http.Client
    NSQ              NSQConfig
}

type NSQConfig struct {
    EventNSQDAddress string
    EventTopic       string
    EventChannel     string
    EventMaxInFlight int
    EventMaxAttempts uint16
    AckNSQDAddress   string
    AckTopic         string
}

func NewClient(config Config) (*Client, error)
func (c *Client) Close() error
```

`BaseURL` 必须使用 HTTP 或 HTTPS，不能带 userinfo、query 或 fragment。`SourceSystem` 与 `CommunicationKey` 必填；密钥必须是 32 字节随机值的无填充 Base64URL 编码。`HTTPClient` 可选，省略时 SDK 使用 15 秒超时的客户端。SDK 不跟随 HTTP 重定向。NSQ 配置仅在调用 NSQ 能力时要求对应字段。
`EventMaxInFlight` 和 `EventMaxAttempts` 是 NSQ 传输参数，传 `0` 时采用 go-nsq 默认值。
二维码请求不跟随 HTTP 重定向，收到 3xx 时返回 `*HTTPStatusError`。

`Close` 阻止客户端后续操作并停止 SDK 创建的 event_ack producer；调用方需先单独停止已创建的 event consumer。

## 公众号状态查询

`status, err := client.GetWechatStatus(ctx, "1")` 返回 (WechatStatus, error)。POST /api/business/wechat/status 使用客户端 SourceSystem 与 CommunicationKey 的 HTTP 信封，无需 NSQ 或后台登录。以下示例为解密后的正文。

- 请求 `{"agent_id":"1"}`。agent_id 必填字符串，1 至 64 字符，首尾无空白，无默认值。
- 成功 `{"code":"SUCCESS","message":"查询成功","data":{"agent_id":"1","app_id":"wxDemo","config_status":2,"status":1}}`。agent_id 和 app_id 为字符串，config_status 为整数（0 未配置、1 配置中、2 完成），status 为 *int（0 禁用、1 启用）。未关联时 app_id 为空字符串、config_status 为 0、status 为 null（nil）。
- 失败 `{"code":"SUBJECT_NOT_FOUND","message":"主体不存在或已删除","data":null}`。400 INVALID_PARAMETERS 参数不合法、404 SUBJECT_NOT_FOUND 主体不存在、503 QUERY_FAILED 查询失败返回 *BusinessError。无信封的 HTTP 错误返回 *HTTPStatusError；协议错误见下方错误说明。
- 不自动重试、不缓存状态。调用方校验主体、选择当前公众号并判断可用性。

## 二维码申请

```go
type QRCodeRequest struct {
    AgentID       string          `json:"agent_id"`
    Type          string          `json:"type"`
    Params        json.RawMessage `json:"params,omitempty"`
    ExpireSeconds int             `json:"expire_seconds,omitempty"`
}

type QRCode struct {
    ShortCode string `json:"short_code"`
    QRCodeURL string `json:"qrcode_url"`
    ExpiresAt int64  `json:"expires_at"`
}

func (c *Client) CreateQRCode(ctx context.Context, request QRCodeRequest) (QRCode, error)
```

SDK 向 `POST /api/business/wechat/qrcode` 发送加密请求，AAD context 为 `POST /api/business/wechat/qrcode`，请求状态为 `0`；按 HTTP 实际状态解密响应并核对 `reply_to`。不自动重试。`type`、`params` 和有效期默认值由调用方及信桥接口负责，SDK 不做场景判断。

错误通过 `error` 返回：

- `*BusinessError`：信桥返回的加密业务错误，含 `HTTPStatus`、`Code`、`Message`。
- `*HTTPStatusError`：没有可解密业务正文的 HTTP 错误。
- `ErrInvalidConfig`：客户端配置错误。
- `ErrInvalidEnvelope`：信封无效、认证失败或响应关联不匹配。
- `ErrClientClosed`：调用已关闭的客户端。
- `ErrDeliveryResolved`：对同一 NSQ 投递重复调用 `Finish`/`Requeue`。
- 其他错误：HTTP 传输或本地序列化错误。

## 微信解绑

`Client.UnbindWechat` 同步请求信桥解除指定业务账号的微信绑定，不影响同一微信绑定的其他账号。使用 `POST /api/business/wechat/unbind`，通过客户端的 `SourceSystem` 和 `CommunicationKey` 认证，无需后台登录或 NSQ 配置。接入方负责校验操作人权限。

```go
type UnbindWechatRequest struct {
    AgentID string `json:"agent_id"` // 业务系统内的主体标识
    AppID   string `json:"app_id"`   // 主体当前关联的公众号标识
    UserID  string `json:"user_id"`  // 目标业务账号标识
    OpenID  string `json:"open_id"`  // 待解绑的微信用户标识
}

type UnbindWechatResult struct {
    Unbound bool `json:"unbound"` // 信桥端目标账号已无绑定
}

func (c *Client) UnbindWechat(ctx context.Context, input UnbindWechatRequest) (UnbindWechatResult, error)
```

`ctx` 必填且不能为 `nil`。四个请求字段均为必填字符串，无默认值，不得为空或带首尾空白。`agent_id`、`user_id` 各最多 64 个字符，`app_id` 最多 64 字节，`open_id` 最多 128 字节。SDK 原样传递业务字段，由信桥校验。以下为加密前的请求及响应正文。

请求：

```json
{"agent_id":"2","app_id":"wx001","user_id":"100","open_id":"openid_A"}
```

成功（HTTP 200）：

```json
{"code":"SUCCESS","message":"微信解绑成功","data":{"unbound":true}}
```

失败（HTTP 409）：

```json
{"code":"BINDING_CONFLICT","message":"该账号已绑定其他微信，无法解绑","data":null}
```

`code` 和 `message` 分别为字符串结果码和本地化说明。成功时 `data` 是包含布尔字段 `unbound` 的对象，业务失败时为 `null`。只有 HTTP 200、`code=SUCCESS` 且 `data.unbound=true` 才返回 `Unbound=true` 和空错误。无记录、已解绑也算成功，不表示本次一定修改了记录。

| HTTP | `*BusinessError.Code` | 说明 |
|---|---|---|
| 400 | `INVALID_PARAMETERS` | 请求参数无效 |
| 404 | `SUBJECT_NOT_FOUND` | 本系统内未找到有效主体 |
| 409 | `WECHAT_ACCOUNT_MISMATCH` | 主体未关联指定公众号，或关联、配置版本已变更 |
| 409 | `BINDING_CONFLICT` | 账号已绑定其他微信，原绑定保留 |
| 409 | `REQUEST_REPLAYED` | 请求信封已使用 |
| 503 | `UNBIND_FAILED` | 信桥读取主体、公众号或执行解绑事务失败 |
| 503 | `QUERY_FAILED` | 防重放服务不可用 |

失败时返回零值结果和非空错误。空响应或 `code=SUCCESS` 但 HTTP 状态不是 200 时返回 `*HTTPStatusError`。信封校验失败、响应关联不匹配或成功正文中的 `unbound` 缺失、类型错误或不为 `true` 时，错误可用 `errors.Is(err, xinqiao.ErrInvalidEnvelope)` 判断。客户端已关闭返回 `ErrClientClosed`；请求取消、超时和其他通信错误均不能确认解绑成功。

SDK 不自动重试、不发送回执、不修改本地账号。接入方决定重试时，使用原目标身份再次调用，SDK 会生成新信封。

## NSQ 事件监听与解密

`Envelope` 是信桥六字段加密信封，包含 `source_system`、`message_id`、`reply_to`、`timestamp`、`nonce` 和 `data`。

```go
type Delivery interface {
    Body() []byte
    Finish() error
    Requeue(delay time.Duration) error
}

type EventHandler func(context.Context, Delivery)

type EventConsumer interface {
    Start(ctx context.Context, handler EventHandler) error
    Stop() error
}

func (c *Client) NewEventConsumer() (*EventConsumer, error)
func (c *Client) DecryptEvent(body []byte) (Envelope, []byte, error)
```

`NewEventConsumer` 使用 `NSQ.EventNSQDAddress`、`EventTopic`、`EventChannel` 建立原始消息监听。回调的 `Delivery.Body()` 是未解密的 JSON 信桥信封。调用方显式调用 `DecryptEvent`；其校验 NSQ context、状态 `0`、`source_system`、信封字段及认证标签，返回外层 `Envelope` 和原始业务正文，不解析业务字段。`EventMaxInFlight` 和 `EventMaxAttempts` 按 go-nsq consumer 配置传递，`0` 使用 go-nsq 默认值。

调用方必须显式调用 `Finish` 或 `Requeue`。二者均只能对一条投递生效一次；handler 返回时都未调用，则消息保持未确认，由 NSQ 按自身超时规则处理。SDK 不根据解密或业务处理结果自动选择。

## 事件回执

```go
type AckStatus string

const (
    AckReceived AckStatus = "received"
    AckFailed   AckStatus = "failed"
)

func (c *Client) PublishEventAck(
    ctx context.Context,
    messageID string,
    status AckStatus,
    detail string,
) error
```

回执发布到 `NSQ.AckNSQDAddress` 的 `NSQ.AckTopic`。外层 context 为 `nsq`、状态为 `0`、`reply_to` 为空；外层 `message_id` 沿用收到的事件编号，每次加密使用新 nonce。`AckReceived` 不允许附带错误；`detail` 最多 512 字节。是否发送、何时发送和业务状态由调用方决定。

发布错误会直接返回调用方；SDK 不自动重试或补发。
