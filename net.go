package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Route 是一条线路的检查结果。
type Route struct {
	Via    string `json:"via"`    // 走的代理（不含账号密码），空 = 直连
	IP     string `json:"ip"`     // 出口 IP，空 = 没查到
	Loc    string `json:"loc"`    // 国家代码
	Google bool   `json:"google"` // 能不能连上谷歌的登录服务器
}

// NetReport：Login 是换号台授权、查额度走的线路；Term 是没设代理的终端里 agy 走的线路。
type NetReport struct {
	Login Route  `json:"login"`
	Term  Route  `json:"term"`
	Level string `json:"level"` // ok / warn / bad
	Tip   string `json:"tip"`
	at    time.Time
}

// NetError 表示网络看着不对，要用户确认后才继续。
type NetError struct{ Tip string }

func (e *NetError) Error() string { return e.Tip }

var (
	traceURL  = env("AGT_TRACE_URL", "https://www.cloudflare.com/cdn-cgi/trace") // 只问出口 IP 和国家
	googleURL = env("AGT_GOOGLE_URL", "https://oauth2.googleapis.com/")          // agy 登录、续期连的服务器
)

var checkNet = checkNetNow // 测试时替换

func loginProxy() string {
	for _, kv := range withProxy(os.Environ()) {
		if k, v, _ := strings.Cut(kv, "="); strings.EqualFold(k, "HTTPS_PROXY") && v != "" {
			return v
		}
	}
	return ""
}

// probe 查一条线路。单次失败常是偶发，各重试一次。
func probe(proxy string) (r Route) {
	tr := &http.Transport{DisableKeepAlives: true}
	if proxy != "" {
		if !strings.Contains(proxy, "://") {
			proxy = "http://" + proxy
		}
		u, err := url.Parse(proxy)
		if err != nil {
			r.Via = "代理地址写错了"
			return r
		}
		tr.Proxy, r.Via = http.ProxyURL(u), u.Host
	}
	c := http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(u string) (string, bool) {
		for range 2 {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			q, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
			x, err := c.Do(q)
			if err == nil {
				b, e := io.ReadAll(io.LimitReader(x.Body, 1<<14))
				x.Body.Close()
				err = e
				if err == nil {
					cancel()
					return string(b), true
				}
			}
			cancel()
		}
		return "", false
	}
	var w sync.WaitGroup
	w.Go(func() { _, r.Google = get(googleURL) })
	var trace string
	w.Go(func() { trace, _ = get(traceURL) })
	w.Wait()
	for _, l := range strings.Split(trace, "\n") {
		switch k, v, _ := strings.Cut(strings.TrimSpace(l), "="); k {
		case "ip":
			r.IP = v
		case "loc":
			r.Loc = v
		}
	}
	return r
}

func checkNetNow() NetReport {
	var n NetReport
	p := loginProxy()
	var w sync.WaitGroup
	w.Go(func() { n.Login = probe(p) })
	if p != "" {
		w.Go(func() { n.Term = probe("") })
	}
	w.Wait()
	if p == "" {
		n.Term = n.Login
	}
	n.judge()
	return n
}

func (n *NetReport) judge() {
	a, b := n.Login, n.Term
	n.Level = "bad"
	switch {
	case !a.Google:
		n.Tip = "连不上谷歌的登录服务器，请先检查代理软件"
	case a.IP == "":
		n.Tip = "查不到出口 IP，不能确认现在走的是哪条线路"
	case a.Loc == "CN":
		n.Tip = "出口是中国大陆 IP（" + a.IP + "），请先检查代理软件"
	case !b.Google || b.IP == "":
		n.Level, n.Tip = "warn", "换号台这边正常，但终端里没设代理的话，agy 连不上谷歌。打开代理软件的虚拟网卡（TUN）模式可以解决"
	case b.Loc == "CN" || b.Loc != a.Loc || (b.IP != a.IP && strings.Contains(a.IP, ":") == strings.Contains(b.IP, ":")): // 一个 IPv4 一个 IPv6 没法直接比
		n.Level, n.Tip = "warn", "换号台走 "+a.IP+"，没设代理的终端走 "+b.IP+"，两边出口不一样。建议打开代理软件的虚拟网卡（TUN）模式"
	default:
		n.Level = "ok"
	}
}

var (
	netMu   sync.Mutex
	netLast NetReport
)

// netReport 查网络；maxAge 之内查过就直接用。
func netReport(maxAge time.Duration) NetReport {
	netMu.Lock()
	defer netMu.Unlock()
	if netLast.at.IsZero() || time.Since(netLast.at) > maxAge {
		netLast = checkNet()
		netLast.at = time.Now()
	}
	return netLast
}

// needNet 在加号、切换前确认网络正常；坏结果每次都重查，修好后重试就能过。
func needNet(force bool) error {
	if force {
		return nil
	}
	t := time.Now()
	n := netReport(time.Minute)
	if n.Level == "bad" && n.at.Before(t) { // 是之前查的，可能已经修好了
		n = netReport(0)
	}
	if n.Level == "bad" {
		return &NetError{n.Tip}
	}
	return nil
}

func (r Route) String() string {
	via, ip, g := "直连", "出口查不到", "连不上谷歌"
	if r.Via != "" {
		via = "代理 " + r.Via
	}
	if r.IP != "" {
		ip = fmt.Sprintf("出口 %s（%s）", r.IP, r.Loc)
	}
	if r.Google {
		g = "能连上谷歌"
	}
	return via + "，" + ip + "，" + g
}
