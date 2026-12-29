# xinqiao-go-sdk

信桥 Go SDK，封装公众号状态查询、二维码申请、微信解绑、加密信封、NSQ 原始消息监听和事件回执。SDK 只提供协议与传输能力，不包含业务账号映射、权限或登录态逻辑。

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

## 微信解绑

接入方先校验操作人权限，从本地读取目标账号的绑定信息，再使用上面的 `client` 同步调用。无需配置 NSQ。

```go
result, err := client.UnbindWechat(ctx, xinqiao.UnbindWechatRequest{
    AgentID: "2",
    AppID:   "wx001",
    UserID:  "100",
    OpenID:  "openid_A",
})
if err != nil {
    var businessErr *xinqiao.BusinessError
    if errors.As(err, &businessErr) && businessErr.Code == "BINDING_CONFLICT" {
        return fmt.Errorf("账号已绑定其他微信，保留本地绑定: %w", err)
    }
    return err
}
if result.Unbound {
    // 信桥端已无此绑定，接入方可清除本地仍匹配的绑定。
}
```

原本无绑定或已解绑也返回成功。调用失败时保留本地绑定，超时不代表信桥未执行。SDK 不自动重试或发送回执。错误码和响应示例见[信桥 Go SDK-接口文档.md](docs/接口文档/信桥%20Go%20SDK-接口文档.md#微信解绑)。

## 接收扫码事件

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
