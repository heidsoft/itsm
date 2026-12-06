package connector

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func mustAddr(t *testing.T, s string) netip.Addr {
	t.Helper()
	a, err := netip.ParseAddr(s)
	require.NoError(t, err)
	return a
}

// withStubResolver 在测试期间替换 DNS 解析，返回恢复函数。
func withStubResolver(stub func(string) ([]netip.Addr, error)) func() {
	orig := resolveEndpointHost
	resolveEndpointHost = stub
	return func() { resolveEndpointHost = orig }
}

func TestValidateEndpointURL_EmptyMeansDefault(t *testing.T) {
	require.NoError(t, ValidateEndpointURL(""))
	require.NoError(t, ValidateEndpointURL("   "))
}

func TestValidateEndpointURL_SchemeAndUserinfo(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"ftp", "ftp://open.feishu.cn"},
		{"file", "file:///etc/passwd"},
		{"gopher", "gopher://127.0.0.1"},
		{"no scheme", "open.feishu.cn"},
		{"userinfo", "https://user:pass@open.feishu.cn"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateEndpointURL(c.raw, "open.feishu.cn")
			require.Error(t, err)
			require.True(t, errors.Is(err, ErrUnsafeEndpoint))
		})
	}
}

func TestValidateEndpointURL_BadIPLiterals(t *testing.T) {
	cases := []string{
		"http://127.0.0.1",
		"http://localhost",
		"http://LOCALHOST",
		"http://foo.localhost",
		"http://10.0.0.5",
		"http://192.168.1.1",
		"http://172.16.0.1",
		"http://169.254.169.254/latest/meta-data", // 云元数据
		"http://100.64.0.1",                       // CGNAT
		"http://192.0.2.1",                        // TEST-NET
		"http://0.0.0.0",
		"http://[::1]",
		"http://[fd00::1]",
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			err := ValidateEndpointURL(raw)
			require.Error(t, err, "期望拒绝 %s", raw)
			require.True(t, errors.Is(err, ErrUnsafeEndpoint))
		})
	}
}

func TestValidateEndpointURL_PublicIPAllowed(t *testing.T) {
	require.NoError(t, ValidateEndpointURL("https://8.8.8.8"))
	require.NoError(t, ValidateEndpointURL("https://1.1.1.1/v1"))
	require.NoError(t, ValidateEndpointURL("http://[2606:4700:4700::1111]"))
}

func TestValidateEndpointURL_DomainResolution(t *testing.T) {
	t.Run("解析到公网放行", func(t *testing.T) {
		defer withStubResolver(func(string) ([]netip.Addr, error) {
			return []netip.Addr{mustAddr(t, "8.8.8.8")}, nil
		})()
		require.NoError(t, ValidateEndpointURL("https://api.example.com"))
	})
	t.Run("解析到私网拒绝", func(t *testing.T) {
		defer withStubResolver(func(string) ([]netip.Addr, error) {
			return []netip.Addr{mustAddr(t, "127.0.0.1")}, nil
		})()
		err := ValidateEndpointURL("https://evil.example.com")
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrUnsafeEndpoint))
	})
	t.Run("多IP任一私网即拒绝", func(t *testing.T) {
		defer withStubResolver(func(string) ([]netip.Addr, error) {
			return []netip.Addr{mustAddr(t, "8.8.8.8"), mustAddr(t, "10.0.0.1")}, nil
		})()
		err := ValidateEndpointURL("https://mixed.example.com")
		require.Error(t, err)
	})
	t.Run("解析失败拒绝", func(t *testing.T) {
		defer withStubResolver(func(string) ([]netip.Addr, error) {
			return nil, errors.New("dns failure")
		})()
		err := ValidateEndpointURL("https://unresolvable.example.com")
		require.Error(t, err)
	})
}

func TestValidateEndpointURL_AllowedHostsWhitelist(t *testing.T) {
	// 白名单命中即放行，不做 DNS 解析（用会失败的 stub 证明未走解析）
	defer withStubResolver(func(string) ([]netip.Addr, error) {
		return nil, errors.New("should not be called")
	})()
	require.NoError(t, ValidateEndpointURL("https://qyapi.weixin.qq.com", "qyapi.weixin.qq.com"))
	require.NoError(t, ValidateEndpointURL("https://QYAPI.WEIXIN.QQ.COM", "qyapi.weixin.qq.com"))

	// 非白名单域名拒绝
	err := ValidateEndpointURL("https://evil.example.com", "qyapi.weixin.qq.com")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrUnsafeEndpoint))

	// 白名单对 IP 字面量同样生效（evil 公网 IP 不在白名单）
	err = ValidateEndpointURL("https://8.8.8.8", "qyapi.weixin.qq.com")
	require.Error(t, err)
}
