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
    CommunicationType string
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

`BaseURL` 必须使用 HTTP 或 HTTPS，不能带 userinfo、query 或 fragment。`SourceSystem` 与 `CommunicationKey` 必填；密钥必须是 32 字节随机值的无填充 Base64URL 编码。`HTTPClient` 可选，状态查询及二维码申请默认超时 15 秒，HTTP 业务指令固定 5 秒。调用方可通过 `ctx` 提前取消。SDK 不跟随 HTTP 重定向。

- `CommunicationType` 为空或 `xinqiao.CommunicationHTTP`（`"http"`）时忽略 NSQ 配置；`xinqiao.CommunicationNSQ`（`"nsq"`）显式选择 NSQ。其他值返回 `ErrInvalidConfig`。升级时原队列接入方必须显式选择 NSQ。
- NSQ 消费组 `EventNSQDAddress/EventTopic/EventChannel` 和发布组 `AckNSQDAddress/AckTopic` 分别全空或完整填写。地址为 `主机:TCP端口`，端口 1 至 65535。Topic、Channel 遵循 go-nsq 命名规则，`EventTopic` 不允许 `#ephemeral`。`EventMaxInFlight` 不能为负，和 `EventMaxAttempts` 一样，传 `0` 使用 go-nsq 默认值。
- `NewClient` 只校验配置，不连接队列。部分配置、通道不匹配或调用未配置的队列能力返回包装的 `ErrInvalidConfig`。两种方式均可查询状态和申请二维码。
- `Close` 阻止后续操作并停止回执和业务指令共用的 NSQ producer；调用方需先单独停止已创建的 event consumer。

## 公众号状态查询

`status, err := client.GetWechatStatus(ctx, "1")` 返回 (WechatStatus, error)。POST /api/business/wechat/status 使用客户端 SourceSystem 与 CommunicationKey 的 HTTP 信封，无需 NSQ 或后台登录。以下示例为解密后的正文。

- 请求 `{"agent_id":"1"}`。agent_id 必填字符串，1 至 64 字符，首尾无空白，无默认值。
- 成功 `{"code":"SUCCESS","message":"查询成功","data":{"agent_id":"1","app_id":"wxDemo","config_status":2,"status":1}}`。agent_id 和 app_id 为字符串，config_status 为整数（0 未配置、1 配置中、2 完成），status 为 *int（0 禁用、1 启用）。未关联时 app_id 为空字符串、config_status 为 0、status 为 null（nil）。
- 失败 `{"code":"SUBJECT_NOT_FOUND","message":"主体不存在或已删除","data":null}`。400 INVALID_PARAMETERS 参数不合法、404 SUBJECT_NOT_FOUND 主体不存在、503 QUERY_FAILED 查询失败返回 *BusinessError。无信封的 HTTP 错误返回 *HTTPStatusError；协议错误见下方错误说明。
- 不自动重试、不缓存状态。调用方校验主体、选择当前公众号并判断可用性。

## 微信单点登录

```go
func (c *Client) RequestWechatSSO(ctx context.Context, agentID string) (WechatSSOAddress, error)
func (c *Client) ExchangeWechatSSO(ctx context.Context, input WechatSSOExchangeRequest) (WechatSSOIdentity, error)
func (c *Client) LogoutWechatSSO(ctx context.Context, sid string) error
```

HTTP 和 NSQ 模式均由业务后端通过 HTTPS POST 调用，沿用 `SourceSystem`、`CommunicationKey` 加密认证，不传后台 JWT。默认超时 15 秒，可由 `ctx` 提前取消，不自动重试。`ctx` 不可为 nil，以下请求字段均必填、无默认值。示例为加密前的请求和解密后的响应，成功为 HTTP 200，`code`、`message` 为字符串，`data` 为对象。完整流程见[微信单点登录-接口文档.md](../../../youxiaodi/docs/接口文档/微信单点登录-接口文档.md)。

### 申请认证地址

`RequestWechatSSO` 调用 `/api/business/wechat/sso/request`。业务系统须启用 SSO 并登记回跳地址，主体和关联公众号有效。`agentID` 对应 `agent_id`，为本系统的主体标识字符串，1 至 64 字符，无首尾空白。

- 请求 `{"agent_id":"1"}`。
- 成功 `{"code":"SUCCESS","message":"请求已处理","data":{"request_id":"0123456789abcdef0123456789abcdef","url":"https://xq.example.com/wechat/sso?request_id=0123456789abcdef0123456789abcdef","expires_at":1800000300}}`。
- `WechatSSOAddress.RequestID` 为 32 位小写十六进制字符串，`URL` 为仅携带对应 `request_id` 的 HTTPS 认证地址字符串，`ExpiresAt` 为请求到期时间（`int64`，Unix 秒，有效期 5 分钟）。接入方须在跳转前将请求编号关联到发起浏览器。

### 兑换授权码

`ExchangeWechatSSO` 调用 `/api/business/wechat/sso/exchange`。`WechatSSOExchangeRequest` 的 `AgentID`、`RequestID` 为原主体和与发起浏览器核对过的请求编号，`Code` 为回跳携带的信桥一次性授权码，均为字符串。授权码最长有效 60 秒，且不超过会话到期时间。

- 请求 `{"agent_id":"1","request_id":"0123456789abcdef0123456789abcdef","code":"7.0123456789abcdef0123456789abcdef"}`。
- 成功 `{"code":"SUCCESS","message":"请求已处理","data":{"source_system":"demo","agent_id":"1","app_id":"wxExample","open_id":"oExample","sid":"7.abcdef0123456789abcdef0123456789","expires_at":1800604800}}`。
- `WechatSSOIdentity` 的 `SourceSystem`、`AgentID`、`AppID`、`OpenID`、`SID` 分别是来源系统、主体、公众号 AppID、公众号 OpenID、统一会话标识，均为字符串。`ExpiresAt` 是原统一会话到期时间（`int64`，Unix 秒）。SDK 核对响应来源和主体；接入方仍须核对当前公众号、有效期和本地账号。

### 统一退出

`LogoutWechatSSO` 调用 `/api/business/wechat/sso/logout`。仅已兑换该会话且仍有关联的业务系统可发起。先退出本地会话，再提交该会话的 `sid` 字符串。

- 请求 `{"sid":"7.abcdef0123456789abcdef0123456789"}`。
- 成功 `{"code":"SUCCESS","message":"请求已处理","data":{"revoked":true}}`。仅布尔值 `revoked=true` 时返回 `nil`，表示统一会话已失效，不表示其他系统均已处理通知。失败不回滚本地退出。

### 错误与通知

- 三个方法的业务失败均返回 `*BusinessError`。示例 `{"code":"SSO_INVALID","message":"登录请求无效或已过期，请从原系统重新登录","data":null}`。HTTP 400 `SSO_INVALID` 表示参数、配置、凭据、时效或归属无效，包括重复兑换；HTTP 503 `SSO_UNAVAILABLE` 表示存储、微信或认证服务异常。
- 非 HTTPS 的 `BaseURL` 返回包装的 `ErrInvalidConfig`。无响应正文返回 `*HTTPStatusError`；信封无效、成功数据缺失、认证地址或身份不匹配、未确认注销均可用 `errors.Is(err, xinqiao.ErrInvalidEnvelope)` 判断。超时和取消由调用方处理。
- 兑换成功即纳入退出通知范围，不另行上报登录结果。`wechat.sso_logout` 仅投递到业务系统。按[业务事件通知-接口文档.md](../../../youxiaodi/docs/接口文档/业务事件通知-接口文档.md#单点登录退出通知)校验来源和明确的 `logout_scope`。`system` 按 `sid` 处理，不要求主体；`subject` 须核对主体，按 `sid + agent_id` 处理。不得根据字段缺失推断范围。
- HTTP 使用 `DecryptHTTPEvent` 和 `EncryptHTTPAck`，NSQ 使用 `DecryptEvent` 和 `PublishEventAck`。清理匹配的会话及待选记录后显式回执；校验通过但无匹配也回执 `AckReceived`，校验或处理失败回执 `AckFailed`。见 [README.md](../../README.md#接收退出通知)。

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

## HTTP 事件与回执

```go
func (c *Client) DecryptHTTPEvent(request *http.Request) (HTTPEvent, []byte, error)
func (c *Client) EncryptHTTPAck(event HTTPEvent, httpStatus int, status AckStatus, detail string) ([]byte, error)
```

仅 HTTP 模式可用。信桥向业务方配置的 `notify_url` 发送 `POST`，`Content-Type: application/json`。业务方提供路由，使用 `SourceSystem` 和 `CommunicationKey` 认证，不需要后台 JWT。HTTP 和 NSQ 事件信封、回执和业务指令最多 32 KiB，明文最多 16 KiB。以下 JSON 均为加密前或解密后的正文。

| 必填参数 | 类型 | 说明 |
|---|---|---|
| `request` | `*http.Request` | 原始回调，方法、路径和未读取的请求体须保留。SDK 读取正文，使用 `POST ` 加 `URL.Path` 认证，空路径按 `/`，不含查询串 |
| `event` | `HTTPEvent` | 传回成功解密得到的原对象，内嵌 `Envelope` 并保留认证路径，不可自行构造或修改 |
| `httpStatus` | `int` | 实际写回的 HTTP 状态码，200 至 599，排除不能带响应正文的 204、205、304。成功回执须为 2xx |
| `status` | `AckStatus` | `AckReceived` 或 `AckFailed`，不自动推断 |
| `detail` | `string` | 成功传空字符串；失败可传 UTF-8 原因，最多 512 字节，无说明传空字符串 |

`DecryptHTTPEvent` 返回已认证事件、原始正文和错误。请求 `reply_to` 必须为空，时间允许过去 300 秒至未来 30 秒。来源、时效、路径、信封字段或认证失败返回 `ErrInvalidEnvelope`，无可信事件及正文；读取失败返回读取错误。接入方应在解密后按系统和 nonce 跨实例防重放，核对业务归属并按事件编号幂等处理。

`EncryptHTTPAck` 返回可直接写入原响应的 JSON 字节及错误。信封生成新 `message_id` 和 nonce，`reply_to` 为原事件编号；用实际状态码认证，不再向信桥请求回执接口。参数无效返回 `ErrInvalidEnvelope`。超时、空响应或无效响应不是业务成功。

```json
{"type":"event_ack","status":"received"}
```

```json
{"type":"event_ack","status":"failed","error":"绑定申请已失效"}
```

事件包括 `wechat.subscribe`、`wechat.scan`、`wechat.binding_success`、`wechat.send_result` 和 [wechat.sso_logout](#错误与通知)。NSQ 解密后得到同样的正文。事件字段和示例见[业务事件通知-接口文档.md](../../../youxiaodi/docs/接口文档/业务事件通知-接口文档.md#关注与扫码事件)，调用示例见 [README.md](../../README.md#http-接收事件)。

## 业务指令

`PublishWechatUnbind`、`SendWechatText` 和 `SendWechatTemplate` 共用以下约定。`ctx` 必填且不可为 `nil`。`messageID` 为调用方指定的外层消息编号，必填，匹配 `^[A-Za-z0-9._:-]{1,64}$`。使用当前系统的通信密钥，只能操作所属主体。SDK 不自动重试、不切换方式。

| 方式 | 发送及返回 |
|---|---|
| HTTP | 加密 `POST /api/business/wechat/command`，认证上下文同方法及路径。校验响应来源、时效、实际状态码、nonce 及 `reply_to`。`nil` 表示信桥已处理指令，即使没有回调地址也能提交 |
| NSQ | 发布到 `NSQ.AckNSQDAddress` 的 `AckTopic`，context 为 `nsq`、状态为 `0`、`reply_to` 为空。`nil` 只表示 NSQ 发布成功。已进入 `Publish` 的请求不由 `ctx` 中断 |

HTTP 成功和失败示例：

```json
{"code":"SUCCESS","message":"微信业务指令已处理","data":null}
```

```json
{"code":"TARGET_NOT_FOUND","message":"业务主体或公众号不存在或不匹配","data":null}
```

`code`、`message` 为字符串，`data` 固定为 `null`。加密业务错误返回 `*BusinessError`：400 `INVALID_PARAMETERS` 参数错误、403 `COMMUNICATION_MISMATCH` 方式不符、404 `TARGET_NOT_FOUND` 目标不存在、409 `REQUEST_REPLAYED` 重复 nonce、503 `QUERY_FAILED` 或 `COMMAND_FAILED` 服务异常。空响应返回 `*HTTPStatusError`，不可信信封或本地协议参数错误返回 `ErrInvalidEnvelope`，传输错误直接返回或包装原错误。

### 客服文本与模板消息

```go
func (c *Client) SendWechatText(ctx context.Context, messageID string, input WechatTextRequest) error
func (c *Client) SendWechatTemplate(ctx context.Context, messageID string, input WechatTemplateRequest) error
```

| `input` 字段 | 类型 | 协议字段 | 必填及规则 |
|---|---|---|---|
| `AgentID` | string | `agent_id` | 两者必填，主体 ID，最多 64 字节 |
| `OpenID` | string | `open_id` | 两者必填，微信接收人，最多 128 字节 |
| `AppID` | string | `app_id` | 仅文本必填，当前公众号，最多 64 字节 |
| `Content` | string | `content` | 仅文本必填，非空白 UTF-8，最多 2048 字节，不含 NUL |
| `TemplateCode` | string | `template_code` | 仅模板必填，字母开头，1 至 64 位字母、数字、下划线或连字符，须获授权且模板已启用 |
| `Data` | `map[string]string` | `data` | 仅模板必填，`first_context` 至 `sixth_context` 中的 1 至 6 项，值与文本约束相同 |
| `URL` | string | `url` | 仅模板可选，默认空；HTTP/HTTPS 跳转地址，最多 2048 字节，无用户信息、换行及 NUL |

```json
{"type":"send_text","agent_id":"2","app_id":"wxExample","open_id":"openDemo","content":"已处理"}
```

```json
{"type":"send_template","agent_id":"2","open_id":"openDemo","template_code":"alert","data":{"first_context":"已处理"}}
```

返回 `nil` 不等于微信已送达。发送结果按已配置的事件方向通知，外层沿用指令 `message_id`，正文 `status` 为 `sent`、`failed` 或 `unknown`。两种方式均不按编号去重，重复提交可能再次发送。详见[业务事件通知-接口文档.md](../../../youxiaodi/docs/接口文档/业务事件通知-接口文档.md#业务发送结果)。

## 微信解绑通知

接入方校验权限并完成本地解绑后，调用 `Client.PublishWechatUnbind` 通知信桥记录历史。原同步 HTTP 解绑方法已移除。SDK 不查询当前公众号、不执行解绑、不自动重试。

通过[业务指令](#业务指令)所选方式上报历史，不要求公众号仍关联当前主体。

```go
func (c *Client) PublishWechatUnbind(ctx context.Context, messageID string, event WechatUnbindEvent) error
```

以下参数全部必填，无默认值。`event` 为 `xinqiao.WechatUnbindEvent`，四个身份字段均为非空 UTF-8 字符串，不允许首尾空白。

| Go 参数或字段 | 类型 | 协议字段 | 说明 |
|---|---|---|---|
| `ctx` | `context.Context` | 不发送 | 不可为 `nil`；发布前检查取消和超时 |
| `messageID` | `string` | 外层 `message_id` | 调用方为每次解绑提供独立编号，匹配 `^[A-Za-z0-9._:-]{1,64}$`；重发同一事件沿用原编号 |
| `event.AgentID` | `string` | `agent_id` | 原业务主体外部 ID，最多 64 个字符 |
| `event.AppID` | `string` | `app_id` | 原公众号 AppID，最多 64 字节，不随主体当前关联变更 |
| `event.UserID` | `string` | `user_id` | 原业务账号 ID，最多 64 个字符 |
| `event.OpenID` | `string` | `open_id` | 原公众号下的微信身份，最多 128 字节 |
| `event.OccurredAt` | `int64` | `occurred_at` | 本地解绑时间，Unix 秒，1 至 253402300799 |

调用示例见 [README.md](../../README.md#微信解绑通知)。外层 `message_id` 示例为 `unbind:1796083200:100:001`。SDK 固定正文 `type` 为字符串 `unbind`，加密前正文：

```json
{"type":"unbind","agent_id":"2","app_id":"wx001","user_id":"100","open_id":"openid_A","occurred_at":1796083200}
```

返回 `error`，不产生二次回执。

- 成功示例：`err == nil`，HTTP 表示指令已处理，NSQ 仅表示已发布。
- 失败示例：`OpenID` 为空时返回 `信桥加密信封无效: unbind 身份字段无效`。参数或信封无效可用 `errors.Is(err, xinqiao.ErrInvalidEnvelope)` 判断。未配置发布地址或 Topic 返回包装的 `ErrInvalidConfig`，客户端已关闭返回 `ErrClientClosed`。
- `ctx` 为空返回 `context 不能为空`；发布前发现取消或超时返回 `ctx.Err()`。加密、连接或发布异常返回对应错误，不回滚本地解绑。

直接换绑时，原微信解绑和新微信绑定回执分别发送，不能复用新绑定的事件编号。信桥如何处理通知见[业务事件通知-接口文档.md](../../../youxiaodi/docs/接口文档/业务事件通知-接口文档.md#解绑通知)。

## NSQ 事件监听与解密

`Envelope` 是信桥六字段加密信封，包含 `source_system`、`message_id`、`reply_to`、`timestamp`、`nonce` 和 `data`。

```go
type Delivery interface {
    Body() []byte
    Finish() error
    Requeue(delay time.Duration) error
}

type EventHandler func(context.Context, Delivery)

func (c *Client) NewEventConsumer() (*EventConsumer, error)
func (c *EventConsumer) Start(ctx context.Context, handler EventHandler) error
func (c *EventConsumer) Stop() error
func (c *Client) DecryptEvent(body []byte) (Envelope, []byte, error)
```

`NewEventConsumer` 使用 `NSQ.EventNSQDAddress`、`EventTopic`、`EventChannel` 建立原始消息监听。回调的 `Delivery.Body()` 是未解密的 JSON 信桥信封。调用方显式调用 `DecryptEvent`；其校验 NSQ context、状态 `0`、`source_system`、信封字段及认证标签，返回外层 `Envelope` 和原始业务正文，不解析业务字段。`EventMaxInFlight` 和 `EventMaxAttempts` 按 go-nsq consumer 配置传递，`0` 使用 go-nsq 默认值。

调用方必须显式调用 `Finish` 或 `Requeue`。二者均只能对一条投递生效一次；handler 返回时都未调用，则消息保持未确认，由 NSQ 按自身超时规则处理。SDK 不根据解密或业务处理结果自动选择。

## NSQ 事件回执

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

绑定身份通知沿用 `wechat.binding_success`，只代表信桥取得了微信身份。调用方解密后按 `short_code` 核对申请，按外层 `message_id` 幂等处理。本地绑定成功后才回执 `AckReceived`，业务拒绝或处理失败回执 `AckFailed` 并说明原因。普通扫码、关注回执和 NSQ `Finish` 均不代表绑定成功。字段见[业务事件通知-接口文档.md](../../../youxiaodi/docs/接口文档/业务事件通知-接口文档.md#绑定身份通知)。

发布错误会直接返回调用方；SDK 不自动重试或补发。
