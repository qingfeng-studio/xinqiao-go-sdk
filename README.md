# xinqiao-go-sdk

信桥 Go SDK，支持 HTTP 或 NSQ 收取微信事件、回执、上报解绑、发送客服文本和模板消息。公众号状态查询、二维码申请和微信单点登录请求始终走加密 HTTP。SDK 不处理业务账号映射、权限或登录态。

## 安装

```sh
go get github.com/qingfeng-studio/xinqiao-go-sdk
```

需要 Go 1.22 或更新版本。

## 选择通信方式

新客户端默认 HTTP，无需 NSQ。**原 NSQ 接入方升级时须显式设置 `CommunicationType: xinqiao.CommunicationNSQ`**，不能仅填写队列地址。收发方式与信桥登记的设置保持一致，失败不自动重试或切换通道。

```go
client, err := xinqiao.NewClient(xinqiao.Config{
    BaseURL:          "https://signal-bridge.example.com",
    SourceSystem:     "gooki-tools",
    CommunicationKey: os.Getenv("XINQIAO_COMMUNICATION_KEY"),
    CommunicationType: xinqiao.CommunicationHTTP,
})
if err != nil {
    return err
}
```

客户端可复用，进程退出前调用 `client.Close()`。队列配置见 [NSQ 配置](#nsq-配置)。

## 查询主体当前公众号

使用上方初始化的 client 调用 `status, err := client.GetWechatStatus(ctx, "1")`。返回 AgentID、AppID、ConfigStatus 和可空的 Status（*int）。先检查 err 和返回的主体，再解引用非空状态。SDK 不自动重试。详见 [信桥 Go SDK-接口文档.md](<docs/接口文档/信桥 Go SDK-接口文档.md#公众号状态查询>)。

## 微信单点登录

两种通信模式均使用 HTTPS `BaseURL` 调用以下方法。先在业务后端申请认证地址，失败或超时时由业务系统回退密码登录。

```go
address, err := client.RequestWechatSSO(ctx, agentID)
if err != nil {
    return err
}
```

将 `address.RequestID` 和原主体关联到发起浏览器，按 `address.ExpiresAt` 设置有效期，再跳转 `address.URL`。回跳时先核对浏览器和原请求编号，再使用信桥返回的 `code` 兑换一次，不自动重试。

```go
identity, err := client.ExchangeWechatSSO(ctx, xinqiao.WechatSSOExchangeRequest{
    AgentID:   agentID,
    RequestID: requestID,
    Code:      code,
})
if err != nil {
    return err
}
```

核对当前公众号和会话有效期后，用 `identity.AppID`、`identity.OpenID` 匹配本地账号。待选记录和登录会话关联 `identity.SID`，沿用 `identity.ExpiresAt`。兑换成功即纳入退出通知范围，无须上报登录结果。

用户主动退出 SSO 会话时，先注销本地会话，再调用 `err := client.LogoutWechatSSO(ctx, sid)`。失败不恢复本地会话。不要记录认证链接、授权码或 `sid`。错误类型见 [信桥 Go SDK-接口文档.md](<docs/接口文档/信桥 Go SDK-接口文档.md#微信单点登录>)。

### 接收退出通知

[HTTP 接收事件](#http-接收事件)和 [NSQ 接收事件](#nsq-接收事件)共用下列业务处理逻辑。在 `handleApplicationEvent` 中解析正文并核对来源后，先按事件类型分流，不要统一要求 `agent_id`。以下为接入方处理 `wechat.sso_logout` 的示例，`revokeSystem` 和 `revokeSubject` 均需同时清理匹配的会话和待选记录。

```go
if event.Type == "wechat.sso_logout" {
    if event.SID == "" || event.Status != "revoked" {
        return errors.New("退出通知无效")
    }
    switch event.LogoutScope {
    case "system":
        return revokeSystem(ctx, event.SID)
    case "subject":
        if event.SubjectID <= 0 || event.AgentID == "" || event.AgentID != agentID {
            return errors.New("退出主体无效")
        }
        return revokeSubject(ctx, event.SID, event.AgentID)
    default:
        return errors.New("退出范围无效")
    }
}
```

通知只发给业务系统。校验通过且无匹配记录时也返回 `nil`，由接收入口回执 `AckReceived`；校验或处理失败回执 `AckFailed`。收到通知不再次发起统一退出。

## 创建二维码

```go
qr, err := client.CreateQRCode(ctx, xinqiao.QRCodeRequest{
    AgentID: "gooki-tools",
    Type:    "login",
    Params:  json.RawMessage(`{"session_id":"server-generated-value"}`),
})
if err != nil {
    return err
}
```

`Type`、`AgentID`、`Params` 和 `ExpireSeconds` 由调用方给定。SDK 不解释业务参数或选择二维码用途。

## HTTP 接收事件

在信桥登记业务系统的公网回调地址，如 `https://example.com/wechat/events`。地址留空时不推送事件，仍可主动提交指令。保留回调路径，信桥等待加密响应的超时为 5 秒。

以下 `acceptNonce` 和 `handleApplicationEvent` 由接入方实现。前者按来源和 nonce 在共享存储中原子判重，有效期覆盖 330 秒，存储故障时拒绝处理。后者按事件类型核对业务归属，按事件编号幂等处理，本地处理成功才返回 `nil`。

```go
mux.HandleFunc("POST /wechat/events", func(w http.ResponseWriter, r *http.Request) {
    event, plaintext, err := client.DecryptHTTPEvent(r)
    if err != nil {
        w.WriteHeader(http.StatusUnauthorized)
        return
    }
    if !acceptNonce(r.Context(), event.SourceSystem, event.Nonce) {
        w.WriteHeader(http.StatusConflict)
        return
    }
    status, detail := xinqiao.AckReceived, ""
    if err := handleApplicationEvent(r.Context(), event.Envelope, plaintext); err != nil {
        status, detail = xinqiao.AckFailed, "业务处理失败"
    }
    reply, err := client.EncryptHTTPAck(event, http.StatusOK, status, detail)
    if err != nil {
        w.WriteHeader(http.StatusInternalServerError)
        return
    }
    w.Header().Set("Content-Type", "application/json")
    w.WriteHeader(http.StatusOK)
    _, _ = w.Write(reply)
})
```

HTTP 回执直接写回原请求，不调用 `PublishEventAck`。认证失败或无法确认业务结果时不能回执成功。`wechat.binding_success` 只表示信桥取得微信身份，本地绑定成功后才确认。

## 发送客服文本和模板消息

两种方式共用以下调用。每次发送由调用方提供独立的消息编号，示例编号仅用于展示。

```go
if err := client.SendWechatText(ctx, "text:100:001", xinqiao.WechatTextRequest{
    AgentID: "2", AppID: "wxExample", OpenID: "openDemo", Content: "已处理",
}); err != nil {
    return err
}
if err := client.SendWechatTemplate(ctx, "template:100:002", xinqiao.WechatTemplateRequest{
    AgentID: "2", OpenID: "openDemo", TemplateCode: "alert",
    Data: map[string]string{"first_context": "已处理"},
}); err != nil {
    return err
}
```

HTTP 指令超时 5 秒，`nil` 表示信桥已处理；NSQ 的 `nil` 只表示发布成功。处理 `wechat.send_result` 时，按外层 `MessageID` 关联原指令，读取正文 `status`（`sent`、`failed`、`unknown`）。**发送不按消息编号去重，超时后重复提交可能重复发送。** 错误分类见[信桥 Go SDK-接口文档.md](docs/接口文档/信桥%20Go%20SDK-接口文档.md#业务指令)。

## 微信解绑通知

接入方先校验权限、保留原绑定身份，实际完成本地解绑后，再异步调用 SDK 通知信桥记录历史。主体已切换公众号时仍传原 AppID 和 OpenID。

```go
err = client.PublishWechatUnbind(ctx, "unbind:1796083200:100:001", xinqiao.WechatUnbindEvent{
    AgentID: "2",
    AppID: "wx001",
    UserID: "100",
    OpenID: "openid_A",
    OccurredAt: 1796083200,
})
if err != nil {
    log.Printf("发布微信解绑通知失败: %v", err)
}
```

每次解绑使用独立的消息编号和实际发生时间。HTTP 等待指令处理结果，NSQ 只等待发布结果。失败不回滚本地解绑。详见[信桥 Go SDK-接口文档.md](docs/接口文档/信桥%20Go%20SDK-接口文档.md#微信解绑通知)。

## NSQ 接收事件

`wechat.binding_success` 仅表示取得微信身份。接入方通过 `short_code` 核对申请，按外层 `message_id` 幂等处理，本地绑定成功后才回执 `AckReceived`，拒绝或失败回执 `AckFailed`。普通扫码和关注不代表绑定成功。

```go
consumer, err := client.NewEventConsumer()
if err != nil {
    return err
}
if err := consumer.Start(ctx, func(ctx context.Context, delivery xinqiao.Delivery) {
    envelope, plaintext, err := client.DecryptEvent(delivery.Body())
    if err != nil {
        _ = delivery.Requeue(0)
        return
    }

    // 在这里解析 plaintext 并执行接入方自己的业务处理。
    if err := handleApplicationEvent(ctx, envelope, plaintext); err != nil {
        _ = client.PublishEventAck(ctx, envelope.MessageID, xinqiao.AckFailed, err.Error())
        _ = delivery.Finish()
        return
    }
    if err := client.PublishEventAck(ctx, envelope.MessageID, xinqiao.AckReceived, ""); err != nil {
        log.Printf("publish event_ack: %v", err)
    }
    // 业务处理已完成，本例选择确认 NSQ 投递。
    delivery.Finish()
}); err != nil {
    return err
}
```

NSQ `Finish` / `Requeue` 与信桥 `event_ack` 是分开的操作。接入方负责决定何时调用，不由 SDK 根据业务结果自动处理。进程退出时调用 `consumer.Stop()` 和 `client.Close()`。

## NSQ 配置

事件消费组对应信桥的发送配置，`EventChannel` 由接入方选择。指令发布组对应信桥的监听配置，回执、解绑和发送指令共用此组。每组可独立留空，部分填写会导致初始化失败。

```go
client, err := xinqiao.NewClient(xinqiao.Config{
    BaseURL:          "https://signal-bridge.example.com",
    SourceSystem:     "gooki-tools",
    CommunicationKey: os.Getenv("XINQIAO_COMMUNICATION_KEY"),
    CommunicationType: xinqiao.CommunicationNSQ,
    NSQ: xinqiao.NSQConfig{
        EventNSQDAddress: "nsqd-events:4150",
        EventTopic:       "gooki-tools-events",
        EventChannel:     "gooki-tools",
        AckNSQDAddress:   "nsqd-commands:4150",
        AckTopic:         "signal-bridge-commands",
    },
})
if err != nil {
    return err
}
```

通信密钥只放在服务端配置或密钥管理系统中，不下发浏览器，也不写入日志。

完整公开 API 见[信桥 Go SDK 接口文档](docs/接口文档/信桥%20Go%20SDK-接口文档.md)。
