# xinqiao-go-sdk

信桥 Go SDK，封装公众号状态查询、二维码申请、微信解绑通知、加密信封、NSQ 原始消息监听和事件回执。SDK 只提供协议与传输能力，不包含业务账号映射、权限或登录态逻辑。

## 安装

```sh
go get github.com/qingfeng-studio/xinqiao-go-sdk
```

需要 Go 1.22 或更新版本。

## 查询主体当前公众号

使用下方初始化的 client 调用 `status, err := client.GetWechatStatus(ctx, "1")`。返回 AgentID、AppID、ConfigStatus 和可空的 Status（*int）。先检查 err 和返回的主体，再解引用非空状态。SDK 不自动重试。详见 [信桥 Go SDK-接口文档.md](<docs/接口文档/信桥 Go SDK-接口文档.md#公众号状态查询>)。

## 创建二维码

```go
client, err := xinqiao.NewClient(xinqiao.Config{
    BaseURL:          "https://signal-bridge.example.com",
    SourceSystem:     "gooki-tools",
    CommunicationKey: os.Getenv("XINQIAO_COMMUNICATION_KEY"),
})
if err != nil {
    return err
}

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

## 微信解绑通知

同步解绑方法已移除。接入方先校验权限、保留原绑定身份，实际完成本地解绑后，再使用已配置 `NSQ.AckNSQDAddress` 和 `NSQ.AckTopic` 的客户端发布通知。主体已切换公众号时仍传原 AppID 和 OpenID。

```go
err := client.PublishWechatUnbind(ctx, "unbind:1796083200:100:001", xinqiao.WechatUnbindEvent{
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

每次解绑使用独立的消息编号和实际发生时间。同一事件如需重发，沿用原编号和时间。方法只等待 NSQ 发布结果，不等待信桥入库，不自动重试，失败不回滚本地解绑。详见[信桥 Go SDK-接口文档.md](docs/接口文档/信桥%20Go%20SDK-接口文档.md#微信解绑通知)。

## 接收扫码事件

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

## 配置

```go
xinqiao.Config{
    BaseURL:          "https://signal-bridge.example.com",
    SourceSystem:     "gooki-tools",
    CommunicationKey: os.Getenv("XINQIAO_COMMUNICATION_KEY"),
    NSQ: xinqiao.NSQConfig{
        EventNSQDAddress: "nsqd-events:4150",
        EventTopic:       "gooki-tools-events",
        EventChannel:     "gooki-tools",
        AckNSQDAddress:   "nsqd-commands:4150",
        AckTopic:         "signal-bridge-commands",
    },
}
```

通信密钥只放在服务端配置或密钥管理系统中，不下发浏览器，也不写入日志。

完整公开 API 见[信桥 Go SDK 接口文档](docs/接口文档/信桥%20Go%20SDK-接口文档.md)。
