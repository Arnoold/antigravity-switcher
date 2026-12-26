package main

import "strings"

// parseWinProxy 解析 Windows 的 ProxyServer：
// "127.0.0.1:7897" 或 "http=…;https=…;socks=…"。
func parseWinProxy(s string) string {
	if s = strings.TrimSpace(s); s == "" {
		return ""
	}
	if !strings.Contains(s, "=") {
		if strings.Contains(s, "://") {
			return s
		}
		return "http://" + s
	}
	m := map[string]string{}
	for _, p := range strings.Split(s, ";") {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		m[strings.ToLower(k)] = v
	}
	for _, k := range []string{"https", "http", "socks"} {
		if v := m[k]; v != "" {
			if strings.Contains(v, "://") {
				return v
			}
			if k == "socks" {
				return "socks5://" + v
			}
			return "http://" + v
		}
	}
	return ""
}
