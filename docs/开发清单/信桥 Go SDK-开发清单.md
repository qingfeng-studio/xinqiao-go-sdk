# 信桥 Go SDK

## 关联文档

- 功能依据：[信桥 Go SDK-功能文档.md](../功能文档/信桥%20Go%20SDK-功能文档.md)。
- 协议依据：[业务通信加密协议](../../../youxiaodi/youxiaodi-server/docs/business-http.md)、[业务事件通知接口](../../../youxiaodi/docs/接口文档/业务事件通知-接口文档.md)、[微信公众号二维码接口](../../../youxiaodi/docs/接口文档/微信公众号二维码-接口文档.md)。

## 开发清单

| 编号 | 开发任务 | 涉及项目 | 完成标准 | 状态 |
|---|---|---|---|---|
| 01 | 加密信封与 HTTP 二维码客户端 | xinqiao-go-sdk | 请求、响应的字段、AAD、nonce、密文和错误处理符合信桥协议 | 已完成 |
| 02 | NSQ 消费与事件解密 | xinqiao-go-sdk | 可监听信桥事件 Topic，将原始信封交付调用方，并由调用方显式解密及控制 NSQ 消息 | 已完成 |
| 03 | 事件回执发布 | xinqiao-go-sdk | 调用方显式发起 `event_ack`，沿用原事件 `message_id` 并生成新 nonce | 已完成 |
| 04 | 文档与静态核对 | xinqiao-go-sdk | README、公开 API 接口文档与实现一致，边界规则明确 | 已完成 |

实现中按任务完成度更新状态。Go 测试和构建由项目所有者执行，本次不主动运行。
