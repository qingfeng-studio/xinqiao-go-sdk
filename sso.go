package xinqiao

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var ssoRequestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// WechatSSOAddress 保存信桥签发的认证地址和临时请求信息。
type WechatSSOAddress struct {
	RequestID string `json:"request_id"` // 关联发起浏览器和回跳的请求编号
	URL       string `json:"url"`        // 信桥统一认证页面地址
	ExpiresAt int64  `json:"expires_at"` // 认证请求到期时间，Unix 秒
}

// WechatSSOExchangeRequest 指定本次兑换的原始登录请求及一次性授权码。
type WechatSSOExchangeRequest struct {
	AgentID   string `json:"agent_id"`   // 发起登录的业务主体标识
	RequestID string `json:"request_id"` // 申请认证地址时返回的请求编号
	Code      string `json:"code"`       // 信桥回跳携带的一次性授权码
}

// WechatSSOIdentity 保存信桥确认的公众号身份和原统一会话信息。
type WechatSSOIdentity struct {
	SourceSystem string `json:"source_system"` // 来源业务系统标识
	AgentID      string `json:"agent_id"`      // 业务主体标识
	AppID        string `json:"app_id"`        // 公众号 AppID
	OpenID       string `json:"open_id"`       // 用户在该公众号下的 OpenID
	SID          string `json:"sid"`           // 统一会话标识
	ExpiresAt    int64  `json:"expires_at"`    // 原统一会话到期时间，Unix 秒
}

// wechatSSOLogoutResult 保存信桥对统一会话注销的确认。
type wechatSSOLogoutResult struct {
	Revoked bool `json:"revoked"` // 统一会话是否已失效
}

// RequestWechatSSO 申请统一认证地址，由调用方将请求编号关联到发起浏览器。
func (c *Client) RequestWechatSSO(ctx context.Context, agentID string) (WechatSSOAddress, error) {
	var address WechatSSOAddress
	if err := c.postSSO(ctx, "/api/business/wechat/sso/request", map[string]string{"agent_id": agentID}, &address); err != nil {
		return WechatSSOAddress{}, err
	}
	u, err := url.Parse(address.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		u.EscapedPath() != "/wechat/sso" || !ssoRequestIDPattern.MatchString(address.RequestID) ||
		u.RawQuery != "request_id="+address.RequestID || address.ExpiresAt <= 0 {
		return WechatSSOAddress{}, fmt.Errorf("%w: 单点登录认证地址无效", ErrInvalidEnvelope)
	}
	return address, nil
}

// ExchangeWechatSSO 兑换一次性授权码，不创建本地登录态。
func (c *Client) ExchangeWechatSSO(ctx context.Context, input WechatSSOExchangeRequest) (WechatSSOIdentity, error) {
	var identity WechatSSOIdentity
	if err := c.postSSO(ctx, "/api/business/wechat/sso/exchange", input, &identity); err != nil {
		return WechatSSOIdentity{}, err
	}
	if identity.SourceSystem != c.sourceSystem || identity.AgentID == "" || identity.AgentID != input.AgentID ||
		identity.AppID == "" || identity.OpenID == "" || identity.SID == "" || identity.ExpiresAt <= 0 {
		return WechatSSOIdentity{}, fmt.Errorf("%w: 单点登录身份响应无效", ErrInvalidEnvelope)
	}
	return identity, nil
}

// LogoutWechatSSO 请求注销统一会话，不代表其他业务系统已处理退出通知。
func (c *Client) LogoutWechatSSO(ctx context.Context, sid string) error {
	var result wechatSSOLogoutResult
	if err := c.postSSO(ctx, "/api/business/wechat/sso/logout", map[string]string{"sid": sid}, &result); err != nil {
		return err
	}
	if !result.Revoked {
		return fmt.Errorf("%w: 未确认统一会话已注销", ErrInvalidEnvelope)
	}
	return nil
}

func (c *Client) postSSO(ctx context.Context, path string, input, result any) error {
	if !strings.HasPrefix(strings.ToLower(c.baseURL), "https://") {
		return fmt.Errorf("%w: 单点登录需要 HTTPS 地址", ErrInvalidConfig)
	}
	data, err := c.post(ctx, path, "", input)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, result); err != nil {
		return fmt.Errorf("%w: 单点登录响应格式无效", ErrInvalidEnvelope)
	}
	return nil
}
