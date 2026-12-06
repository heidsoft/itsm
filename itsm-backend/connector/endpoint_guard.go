package connector

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// ErrUnsafeEndpoint 表示连接器配置的目标端点未通过安全校验。
// 这类错误一律 fail-closed：连接器不得被初始化，更不得向其发送凭据。
var ErrUnsafeEndpoint = errors.New("unsafe connector endpoint")

const endpointResolveTimeout = 3 * time.Second

// blockedEndpointPrefixes 是不得作为连接器目标的网络段。
// 与 builtin/email 的 isPublicMailIP 保持同一口径：公网单播之外的
// 回环/私有/链路本地/CGNAT/文档/保留/组播/未指定地址全部拒绝。
var blockedEndpointPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // 基准测试
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // 保留
	netip.MustParsePrefix("2001:db8::/32"),   // IPv6 文档
}

// isPublicEndpointIP 判断一个 IP 是否可以作为连接器目标。
// 单播公网地址之外的全部拒绝（含 localhost/私网/链路本地/元数据 169.254/组播）。
func isPublicEndpointIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() ||
		ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, blocked := range blockedEndpointPrefixes {
		if blocked.Contains(ip) {
			return false
		}
	}
	return true
}

// ValidateEndpointURL 校验连接器配置的目标端点，防止 SSRF 与凭据外带。
//
// 背景：飞书/企微/钉钉的 Token 刷新会把明文 app_secret/corp_secret 拼进
// 请求（query 或 body）发往 base_url；若 base_url 可由 connector:write
// 配成任意地址，则 GET /connectors/health（仅需 connector:read）即可触发
// 服务端向攻击者可控主机发送凭据，同时构成内网探测（SSRF）。
//
// 校验规则（fail-closed）：
//  1. 端点为空：调用方用它表示「使用内置官方默认地址」，返回 nil，由各
//     NewClient 的硬编码公网默认域名兜底。
//  2. scheme 仅允许 http/https（大小写不敏感）。
//  3. 必须有 host，且不含 userinfo（防 user@evil 混淆）。
//  4. host 若为 IP 字面量：必须 isPublicEndpointIP。
//  5. host 若为域名：拒绝 localhost / *.localhost / 尾点，随后解析全部 IP，
//     任一落在非公网段即拒绝（防域名解析到内网）。
//  6. allowedHosts 非空时，host 必须（大小写不敏感、精确）命中白名单之一，
//     命中后即视为可信官方域名直接放行——不再做 DNS 解析，避免 CI 无外网
//     时误伤合法官方地址；带凭据的官方连接器靠白名单把目标收紧到已知域名。
//
// 注意：这是初始化期校验，不替代连接期 DNS rebinding 防护；对带凭据的
// 官方连接器以 allowedHosts 白名单为主，通用出站端点（webhook）以域名解析
// 校验为辅。
func ValidateEndpointURL(raw string, allowedHosts ...string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: 端点 URL 无法解析: %v", ErrUnsafeEndpoint, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w: 仅允许 http/https 端点", ErrUnsafeEndpoint)
	}
	if u.User != nil {
		return fmt.Errorf("%w: 端点 URL 不得包含 userinfo", ErrUnsafeEndpoint)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: 端点缺少 host", ErrUnsafeEndpoint)
	}
	host = strings.TrimSuffix(host, ".")

	if len(allowedHosts) > 0 {
		for _, allowed := range allowedHosts {
			if strings.EqualFold(host, strings.TrimSpace(allowed)) {
				return nil // 官方域名命中白名单即可信
			}
		}
		return fmt.Errorf("%w: 端点 host %q 不在允许的官方域名内", ErrUnsafeEndpoint, host)
	}

	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !isPublicEndpointIP(addr) {
			return fmt.Errorf("%w: 端点 IP %q 不是公网地址", ErrUnsafeEndpoint, host)
		}
		return nil
	}

	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return fmt.Errorf("%w: 不允许 localhost 端点", ErrUnsafeEndpoint)
	}
	ips, resolveErr := resolveEndpointHost(host)
	if resolveErr != nil || len(ips) == 0 {
		return fmt.Errorf("%w: 端点 host 无法解析: %q", ErrUnsafeEndpoint, host)
	}
	for _, ip := range ips {
		if !isPublicEndpointIP(ip) {
			return fmt.Errorf("%w: 端点 host %q 解析到非公网地址 %s", ErrUnsafeEndpoint, host, ip)
		}
	}
	return nil
}

// resolveEndpointHost 解析域名为 IP 列表；抽成变量便于测试注入确定性结果。
var resolveEndpointHost = func(host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(context.Background(), endpointResolveTimeout)
	defer cancel()
	var resolver net.Resolver
	return resolver.LookupNetIP(ctx, "ip", host)
}
