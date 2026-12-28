package main

// 用假凭据和独立条目测试，不碰真实登录。

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// 测试程序自己兼任假的 agy。
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "login" {
		fmt.Print("Open this URL:\n\n  https://accounts.google.com/o/oauth2/auth?x=1\n\nPaste the code:\n")
		b, _ := io.ReadAll(io.LimitReader(os.Stdin, 9))
		if string(b) != "good-code" {
			fmt.Println("Error: invalid code")
			os.Exit(1)
		}
		if err := setLive(os.Getenv("FAKE_CRED")); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "acp" {
		b, _ := io.ReadAll(io.LimitReader(os.Stdin, 200))
		if m := os.Getenv("FAKE_TIER"); m != "" && strings.Contains(string(b), "initialize") {
			fmt.Printf("{\"id\":1,\"result\":{}}\n{\"id\":2,\"result\":{\"_meta\":{\"antigravity\":{\"tier\":{\"id\":%q,\"name\":\"N\"}}}}}\n", m)
			time.Sleep(20 * time.Second) // 真的 acp 会一直开着
		}
		os.Exit(1)
	}
	if len(os.Args) > 1 && os.Args[1] == "usage" {
		if m := os.Getenv("FAKE_USAGE"); m != "" {
			fmt.Fprintln(os.Stderr, m)
			os.Exit(1)
		}
		fmt.Println(`{"response":"G\tW\t42%\t\nG\tH\t0%\t\n","command":{"data":{"groups":[{"name":"G","buckets":[{"name":"W","window":"weekly","remaining_fraction":0.42,"reset_time":"2027-01-01T03:58:58Z"},{"name":"H","window":"5h"}]}]}}}`)
		os.Exit(0)
	}
	if os.Getenv("BE_SLEEPY") != "" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func cred(email, tok string) string {
	b, _ := json.Marshal(map[string]any{"token": map[string]string{"refresh_token": strings.Repeat(tok, 100)}, "id_token_email": email})
	if runtime.GOOS == "windows" {
		return string(b)
	}
	return b64Prefix + base64.StdEncoding.EncodeToString(b)
}

func uni(email, tok string) string { // 新版登录的凭据
	b, _ := json.Marshal(map[string]any{"token": map[string]string{"refresh_token": strings.Repeat(tok, 100)}, "id_token_email": email, "unified": true})
	if runtime.GOOS == "windows" {
		return string(b)
	}
	return b64Prefix + base64.StdEncoding.EncodeToString(b)
}

func wantSlots(t *testing.T, legacy, unified string) {
	t.Helper()
	l, e1 := credGet(liveService, liveAccount)
	u, e2 := credGet(liveService, unifiedAccount)
	_, e3 := os.Stat(unifiedMarker())
	if e1 != nil || e2 != nil || l != legacy || u != unified || (e3 == nil) != (unified != "") {
		t.Fatal("两处登录信息不对", e1, e2, e3)
	}
}

func setup(t *testing.T) {
	id := fmt.Sprintf("agt-test-%d", os.Getpid())
	liveService, storeService, homeDir = id+"-live", id+"-store", t.TempDir()
	exe, _ := os.Executable()
	t.Setenv("AGT_LIVE_SERVICE", liveService)
	t.Setenv("AGT_AGY", exe)
	t.Setenv("AGT_MARKER", filepath.Join(homeDir, "gem", "marker"))
	findBusy = func() ([]Proc, error) { return nil, nil }
	checkNet = func() NetReport { return NetReport{Level: "ok"} }
	netLast = NetReport{}
	t.Cleanup(func() {
		for _, n := range []string{"a", "b", "c", "x", "工作号"} {
			_ = credDel(storeService, n)
		}
		_ = clearLive()
		findBusy = busyProcesses
	})
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func bad(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("应该报错")
	}
}
func putLive(t *testing.T, s string) { t.Helper(); ok(t, credSet(liveService, liveAccount, s)) }
func wantLive(t *testing.T, s string) {
	t.Helper()
	if g, err := credGet(liveService, liveAccount); err != nil || g != s {
		t.Fatalf("当前凭据不对 %v", err)
	}
}
func names() string {
	l, _ := loadIndex()
	return fmt.Sprint(l)
}

func TestSwitchKeepsRefreshed(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	t.Setenv("FAKE_CRED", cred("y@g.com", "t"))
	l, err := StartLogin("工作号")
	ok(t, err)
	if !strings.HasPrefix(l.URL, "https://accounts.google.com/") {
		t.Fatal(l.URL)
	}
	_, err = l.Finish(" good-code ")
	ok(t, err)
	putLive(t, cred("y@g.com", "n")) // agy 续期后变了
	ok(t, Use("a"))
	wantLive(t, cred("x@g.com", "t"))
	ok(t, Use("工作号"))
	wantLive(t, cred("y@g.com", "n"))
}

func TestLoginFailAndCancelRestore(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	l, err := StartLogin("b")
	ok(t, err)
	_, err = l.Finish("wrong-code")
	bad(t, err)
	if !strings.Contains(err.Error(), "invalid code") {
		t.Fatal(err)
	}
	wantLive(t, cred("x@g.com", "t"))
	l, err = StartLogin("b")
	ok(t, err)
	l.Cancel()
	l.Cancel()
	wantLive(t, cred("x@g.com", "t"))
	if names() != "[{x x@g.com}]" {
		t.Fatal(names())
	}
}

func TestSameAccountUpdates(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	t.Setenv("FAKE_CRED", cred("X@g.com", "n"))
	l, err := StartLogin("b")
	ok(t, err)
	n, err := l.Finish("good-code")
	ok(t, err)
	if n != "a" || names() != "[{a X@g.com}]" {
		t.Fatal(n, names())
	}
}

func TestBusyBlocks(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	putLive(t, cred("y@g.com", "t"))
	ok(t, Save("b"))
	findBusy = func() ([]Proc, error) { return []Proc{{PID: 999999, Desc: "x"}}, nil }
	bad(t, Use("a"))
	_, err := StartLogin("c")
	bad(t, err)
	wantLive(t, cred("y@g.com", "t"))
}

func TestRenameRemoveNames(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	ok(t, Save("b")) // 同一个号再存 = 改名
	putLive(t, cred("y@g.com", "t"))
	bad(t, Save("b"))
	ok(t, Save("c"))
	bad(t, Rename("c", "b"))
	bad(t, Save("b"))
	ok(t, Rename("c", "a"))
	ok(t, Use("b"))
	ok(t, Use("a"))
	ok(t, Remove("b"))
	if names() != "[{a y@g.com}]" {
		t.Fatal(names())
	}
	for _, n := range []string{"1", `a"b`, "a b", "", "a/b"} {
		bad(t, Save(n))
	}
	putLive(t, "garbage")
	bad(t, Use("a"))
	wantLive(t, "garbage")
}

func TestOldIndexAndProxy(t *testing.T) {
	setup(t)
	ok(t, os.WriteFile(indexPath(), []byte(`{"main":"x@g.com"}`), 0o600))
	if names() != "[{main x@g.com}]" {
		t.Fatal(names())
	}
	for in, want := range map[string]string{"": "", "127.0.0.1:7897": "http://127.0.0.1:7897",
		"http=a:1;https=b:2": "http://b:2", "socks=c:3": "socks5://c:3", "http://d:4": "http://d:4"} {
		if g := parseWinProxy(in); g != want {
			t.Fatal(in, g)
		}
	}
}

func TestBusyRealProcess(t *testing.T) {
	exe, _ := os.Executable()
	p := filepath.Join(t.TempDir(), "agy")
	if runtime.GOOS == "windows" {
		p += ".exe"
	}
	b, _ := os.ReadFile(exe)
	ok(t, os.WriteFile(p, b, 0o755))
	c := exec.Command(p)
	c.Env = append(os.Environ(), "BE_SLEEPY=1")
	ok(t, c.Start())
	defer func() { _ = c.Process.Kill() }()
	time.Sleep(300 * time.Millisecond)
	pid := c.Process.Pid
	go func() { _ = c.Wait() }()
	only := func() ([]Proc, error) { // 只看测试自己开的这个，别碰真的 agy
		l, err := busyProcesses()
		var m []Proc
		for _, x := range l {
			if x.PID == pid {
				m = append(m, x)
			}
		}
		return m, err
	}
	if l, err := only(); err != nil || len(l) != 0 {
		t.Fatal("自己启动的 agy 不该算", l, err)
	}
	defer func(p int) { selfPID = p }(selfPID)
	selfPID = -1 // 假装是别人开的
	l, err := only()
	ok(t, err)
	if len(l) != 1 || !strings.Contains(l[0].Desc, "打开") {
		t.Fatal("没认出 agy", l)
	}
	findBusy = only
	defer func() { findBusy = busyProcesses }()
	bad(t, needIdle(nil))
	bad(t, needIdle([]int{pid + 1}))
	if l, _ = only(); len(l) != 1 {
		t.Fatal("没确认就关了")
	}
	ok(t, needIdle([]int{pid}))
	if l, _ = only(); len(l) != 0 {
		t.Fatal("没关掉")
	}
}

func TestQuota(t *testing.T) {
	setup(t)
	putLive(t, cred("X@g.com", "t"))
	ok(t, Save("a"))
	ok(t, RefreshQuota())
	q := loadQuota()["x@g.com"]
	if len(q.Items) != 2 || q.Items[0].Left != 0.42 || q.Items[1].Left != 0 || q.Items[0].Window != "weekly" {
		t.Fatal(q)
	}
	for in, want := range map[string]string{"g1-ultra-tier": "Ultra", "g1-pro-tier": "Pro", "free-tier": "免费版", "new-tier": "N", "": "N"} {
		t.Setenv("FAKE_TIER", in) // 最后一种是旧版 agy 查不到，保留上次的
		if in == "" {
			q := loadQuota()
			q["x@g.com"] = Quota{Tier: "N"}
			ok(t, saveQuota(q))
		}
		ok(t, RefreshQuota())
		if g := loadQuota()["x@g.com"].Tier; g != want {
			t.Fatal(in, g)
		}
	}
	ok(t, Remove("a"))
	if len(loadQuota()) != 0 {
		t.Fatal("删号后额度还在")
	}
	if _, err := parseQuota([]byte("{}")); err == nil {
		t.Fatal("空结果应报错")
	}
}

func TestServer(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "SECRET"))
	s := &server{key: "k", quit: make(chan struct{})}
	h := httptest.NewServer(s)
	defer h.Close()
	s.host = strings.TrimPrefix(h.URL, "http://")
	req := func(method, path, origin, body string) (int, string) {
		r, _ := http.NewRequest(method, h.URL+path, strings.NewReader(body))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		x, err := http.DefaultTransport.(*http.Transport).Clone().RoundTrip(r)
		ok(t, err)
		b, _ := io.ReadAll(x.Body)
		x.Body.Close()
		return x.StatusCode, string(b)
	}
	if c, _ := req("GET", "/bad/state", "", ""); c != 404 {
		t.Fatal("口令不对也放行了")
	}
	if c, _ := req("POST", "/k/save", "http://evil.com", `{"name":"a"}`); c != 404 {
		t.Fatal("外站请求放行了")
	}
	if c, b := req("POST", "/k/save", h.URL, `{"name":"a"}`); c != 200 || !strings.Contains(b, `"name":"a"`) || strings.Contains(b, "SECRET") {
		t.Fatal(c, b)
	}
	if _, b := req("GET", "/k/running", "", ""); !strings.Contains(b, `"procs":[]`) {
		t.Fatal(b)
	}
	if g := shortGroup("Claude and GPT models") + shortGroup("Gemini Models") + shortGroup("X"); g != "Claude/GPTGeminiX" {
		t.Fatal(g)
	}
	t.Setenv("FAKE_CRED", cred("y@g.com", "t"))
	if _, b := req("POST", "/k/add", h.URL, `{"name":"b"}`); !strings.Contains(b, "accounts.google.com") {
		t.Fatal(b)
	}
	if _, b := req("POST", "/k/use", h.URL, `{"name":"a"}`); !strings.Contains(b, "正在添加新号") {
		t.Fatal(b)
	}
	if _, b := req("POST", "/k/finish", h.URL, `{"code":"good-code"}`); !strings.Contains(b, `"current":"y@g.com"`) {
		t.Fatal(b)
	}
}

func TestExplain(t *testing.T) {
	pre := "Open:\n\n  https://accounts.google.com/o/oauth2/auth?x=1\n\nPaste the code and press Enter:\n"
	for in, want := range map[string]string{
		`Error: token exchange failed: Post "https://oauth2.googleapis.com/token": EOF`: "网络没连上谷歌",
		`Error: token exchange failed: oauth2: "invalid_grant" "Bad Request"`:           "授权码不对",
		`Error: oauth callback state mismatch`:                                          "粘贴的网址不是",
		`Error: verify your account at https://accounts.google.com/signin/x`:            "verify your account at https://accounts.google.com/signin/x",
		``: "没有给出原因",
	} {
		if g := explain(pre + in + "\n"); !strings.Contains(g, want) {
			t.Fatal(in, g)
		}
	}
	if g := explain("Error: Account verification is required: https://accounts.google.com/signin/v4/abc?plt=AKg4/x&continue=y"); !strings.Contains(g, "/signin/v4/abc?plt=AKg4/x&continue=y") {
		t.Fatal("验证链接被改坏了", g)
	}
	if g := explain("Error: bad code=4/0Asecret 1//0secret ya29.secret"); strings.Contains(g, "secret") {
		t.Fatal(g)
	}
}

func TestUnifiedSlots(t *testing.T) {
	setup(t)
	old, nu := cred("x@g.com", "t"), uni("y@g.com", "t")
	putLive(t, old)
	ok(t, Save("a"))
	t.Setenv("FAKE_CRED", nu)
	l, err := StartLogin("b")
	ok(t, err)
	wantSlots(t, "", "")
	_, err = l.Finish("good-code")
	ok(t, err)
	wantSlots(t, "", nu)
	ok(t, Use("a"))
	wantSlots(t, old, "")
	ok(t, Use("b"))
	wantSlots(t, "", nu)
	l, err = StartLogin("c")
	ok(t, err)
	l.Cancel()
	wantSlots(t, "", nu)
}

func TestMarkerDecides(t *testing.T) {
	setup(t)
	ok(t, setLive(uni("y@g.com", "t")))
	putLive(t, cred("x@g.com", "t")) // 两处都有
	if _, e, _ := getLive(); e != "y@g.com" {
		t.Fatal(e)
	}
	ok(t, os.Remove(unifiedMarker()))
	if _, e, _ := getLive(); e != "x@g.com" {
		t.Fatal(e)
	}
}

func TestAppMustClose(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	putLive(t, cred("y@g.com", "t"))
	ok(t, Save("b"))
	defer func(a, b time.Duration) { quitWait, killWait = a, b }(quitWait, killWait)
	quitWait, killWait = 300*time.Millisecond, 300*time.Millisecond
	findBusy = func() ([]Proc, error) { return []Proc{{PID: 99999999, App: true, Desc: "Antigravity IDE"}}, nil }
	var b *BusyError
	if err := Use("a"); !errors.As(err, &b) || b.Note != "" {
		t.Fatal(err)
	}
	if err := Use("a", 99999999); !errors.As(err, &b) || !strings.Contains(b.Note, "没能关掉") {
		t.Fatal("IDE 没退出也继续了", err)
	}
	if _, err := StartLogin("c", 99999999); !errors.As(err, &b) {
		t.Fatal("IDE 没退出也去授权了", err)
	}
	wantLive(t, cred("y@g.com", "t"))
}

func TestIndexBackup(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	for _, bad := range []string{"", "[{\"name\":", "\x00\x00"} {
		ok(t, os.WriteFile(indexPath(), []byte(bad), 0o600))
		if names() != "[{a x@g.com}]" {
			t.Fatal("没用备份恢复", names())
		}
	}
	putLive(t, cred("y@g.com", "t"))
	ok(t, Save("b")) // 下一次保存把主文件修好，坏文件留底
	if l, err := readIndex(indexPath()); err != nil || len(l) != 2 {
		t.Fatal(l, err)
	}
	if _, err := os.Stat(indexPath() + ".bad"); err != nil {
		t.Fatal(err)
	}
	ok(t, os.Remove(indexPath()))
	if l, _ := loadIndex(); len(l) != 2 {
		t.Fatal("文件丢了没恢复")
	}
	ok(t, os.WriteFile(indexPath(), []byte("x"), 0o600))
	ok(t, os.WriteFile(backupPath(), []byte("x"), 0o600))
	if _, err := loadIndex(); err == nil {
		t.Fatal("都坏了应该报错，不能当成没有账号")
	}
}

func TestNet(t *testing.T) {
	us, us2 := Route{IP: "1.1.1.1", Loc: "US", Google: true}, Route{IP: "2.2.2.2", Loc: "US", Google: true}
	cn := Route{IP: "3.3.3.3", Loc: "CN", Google: true}
	for i, c := range []struct {
		a, b  Route
		level string
	}{{us, us, "ok"}, {us, us2, "warn"}, {us, cn, "warn"}, {us, Route{}, "warn"}, {cn, cn, "bad"},
		{Route{}, us, "bad"}, {Route{IP: "1.1.1.1", Loc: "US"}, us, "bad"}, {Route{Google: true}, us, "bad"}} {
		n := NetReport{Login: c.a, Term: c.b}
		if n.judge(); n.Level != c.level || (n.Tip == "") != (c.level == "ok") {
			t.Fatal(i, n)
		}
	}
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	putLive(t, cred("y@g.com", "t"))
	ok(t, Save("b"))
	checkNet = func() NetReport { return NetReport{Level: "bad", Tip: "不通"} }
	s := &server{}
	var ne *NetError
	if _, err := s.do("use", "a", "", "", nil, false); !errors.As(err, &ne) {
		t.Fatal(err)
	}
	if _, err := s.do("add", "c", "", "", nil, false); !errors.As(err, &ne) {
		t.Fatal(err)
	}
	wantLive(t, cred("y@g.com", "t"))
	if _, err := s.do("use", "a", "", "", nil, true); err != nil {
		t.Fatal(err)
	}
	wantLive(t, cred("x@g.com", "t"))
	// 代理是坏的：要判成连不上，而且密码不能显示出来
	t.Setenv("HTTPS_PROXY", "http://u:SECRET@127.0.0.1:1")
	if r := probe(loginProxy()); r.Google || r.IP != "" || r.Via != "127.0.0.1:1" {
		t.Fatal(r)
	}
}

func TestReplaceOld(t *testing.T) {
	setup(t)
	ver, quits, code := version, 0, 204
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/k/":
		case "/k/version":
			if ver == "" {
				w.WriteHeader(404)
			}
			fmt.Fprint(w, ver)
		case "/k/quit":
			quits++
			if code == 204 {
				_ = os.Remove(sessionPath())
			}
			w.WriteHeader(code)
		}
	}))
	defer h.Close()
	run := func() (string, string, error) {
		ok(t, os.WriteFile(sessionPath(), []byte(h.URL+"/k/"), 0o600))
		return replaceOld()
	}
	if u, _, err := run(); err != nil || u != h.URL+"/k/" || quits != 0 {
		t.Fatal("同版本应直接用", u, err)
	}
	ver = "" // 1.0
	if u, m, err := run(); err != nil || u != "" || !strings.Contains(m, "旧版") || quits != 0 {
		t.Fatal(u, m, err)
	}
	ver = "9.9"
	if u, _, err := run(); err != nil || u != "" || quits != 1 {
		t.Fatal(u, err)
	}
	code = 409
	_, _, err := run()
	bad(t, err)
}

func TestRelogin(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	putLive(t, cred("y@g.com", "t"))
	ok(t, Save("b"))
	bad(t, func() error { _, e := startLogin("没有", true, nil); return e }())
	// 登错号：a、b 都不能变
	t.Setenv("FAKE_CRED", cred("z@g.com", "n"))
	l, err := startLogin("a", true, nil)
	ok(t, err)
	if _, err = l.Finish("good-code"); err == nil || !strings.Contains(err.Error(), "z@g.com") {
		t.Fatal(err)
	}
	wantLive(t, cred("y@g.com", "t"))
	if names() != "[{a x@g.com} {b y@g.com}]" {
		t.Fatal(names())
	}
	// 登对了：换成新的凭据
	t.Setenv("FAKE_CRED", cred("X@g.com", "n"))
	l, err = startLogin("a", true, nil)
	ok(t, err)
	if n, err := l.Finish("good-code"); err != nil || n != "a" {
		t.Fatal(n, err)
	}
	if s, _ := credGet(storeService, "a"); s != cred("X@g.com", "n") {
		t.Fatal("没有更新凭据")
	}
}

func TestAddWithoutName(t *testing.T) {
	setup(t)
	t.Setenv("FAKE_CRED", cred("x@g.com", "t"))
	l, err := StartLogin("")
	ok(t, err)
	if n, err := l.Finish("good-code"); err != nil || n != "x" {
		t.Fatal(n, err)
	}
}

// 谷歌不认保存的登录时要提示重新授权；授权等太久 agy 退了也要告诉界面。
func TestExpiredAndEnded(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	s := &server{}
	t.Setenv("FAKE_USAGE", "Error: Please sign in to view account usage.")
	var x *ExpiredError
	if _, err := s.do("quota", "", "", "", nil, false); !errors.As(err, &x) || !s.expired["x@g.com"] {
		t.Fatal(err)
	}
	t.Setenv("FAKE_USAGE", "")
	if _, err := s.do("quota", "", "", "", nil, false); err != nil || s.expired["x@g.com"] {
		t.Fatal("恢复后还显示失效", err)
	}
	if _, err := s.do("add", "b", "", "", nil, false); err != nil {
		t.Fatal(err)
	}
	if s.login.Ended() {
		t.Fatal("还没结束")
	}
	_ = s.login.cmd.Process.Kill()
	<-s.login.exited
	w := httptest.NewRecorder()
	s.key, s.host = "k", "example.com"
	s.ServeHTTP(w, httptest.NewRequest("GET", "/k/state", nil))
	if b := w.Body.String(); !strings.Contains(b, "已经作废") || s.login != nil {
		t.Fatal(b)
	}
	wantLive(t, cred("x@g.com", "t"))
	ok(t, Save("a")) // 锁已经放开
	s.see([]Proc{{App: true, Desc: "Antigravity，1月1日", path: "/no/such.app"}})
	if _, err := s.do("open", "/bin/ls", "", "", nil, false); err == nil {
		t.Fatal("只能打开见过的客户端")
	}
	bad(t, func() error { _, e := s.do("open", "Antigravity", "", "", nil, false); return e }())
}

// 终端授权：不真的开终端，用一个睡着的假进程当 agy，登录信息由测试写入。
func fakeTerm(t *testing.T) *exec.Cmd {
	t.Helper()
	exe, _ := os.Executable()
	c := exec.Command(exe)
	c.Env = append(os.Environ(), "BE_SLEEPY=1")
	old := openTerm
	gone := make(chan struct{})
	openTerm = func(_, dir string) error {
		if err := c.Start(); err != nil {
			return err
		}
		go func() { _ = c.Wait(); close(gone) }()
		return os.WriteFile(filepath.Join(dir, "pid"), []byte(fmt.Sprintln(c.Process.Pid)), 0o600)
	}
	findBusy = func() ([]Proc, error) {
		p := []Proc{{PID: 99999998, Desc: "agy，用户自己开的"}}
		select {
		case <-gone:
			return p, nil
		default:
		}
		if c.Process == nil {
			return nil, nil
		}
		return append(p, Proc{PID: c.Process.Pid, Desc: "agy"}), nil
	}
	t.Cleanup(func() {
		openTerm = old
		if c.Process != nil {
			_ = c.Process.Kill()
		}
	})
	return c
}

func TestTermCancel(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	fakeTerm(t)
	l, err := StartTerm("b", false, nil)
	ok(t, err)
	wantLive(t, "")
	if l.Signed() || termPID() == 0 {
		t.Fatal("还没登录，终端应该开着")
	}
	bad(t, l.OpenTerm()) // 已经开着
	l.Cancel()
	wantLive(t, cred("x@g.com", "t"))
	if termPID() != 0 || l.kept != "" || names() != "[{x x@g.com}]" {
		t.Fatal("取消后应该关掉终端里的 agy", names())
	}
	ok(t, Rename("x", "a")) // 锁已经放开
}

func TestTermCancelAfterSignIn(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	fakeTerm(t)
	l, err := StartTerm("b", false, nil)
	ok(t, err)
	putLive(t, cred("y@g.com", "t"))
	l.Cancel() // 其实已经登录好：保存，不关终端
	wantLive(t, cred("y@g.com", "t"))
	if l.kept != "b" || termPID() == 0 || names() != "[{x x@g.com} {b y@g.com}]" {
		t.Fatal(l.kept, names())
	}
}

func TestTermOpenFails(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	old := openTerm
	defer func() { openTerm = old }()
	openTerm = func(string, string) error { return errors.New("x") }
	_, err := StartTerm("b", false, nil)
	bad(t, err)
	wantLive(t, cred("x@g.com", "t"))
	ok(t, Rename("x", "a"))
}

func TestTermServer(t *testing.T) {
	old := termPoll
	termPoll = 30 * time.Millisecond
	defer func() { termPoll = old }()
	for _, c := range []struct{ email, note, list string }{
		{"y@g.com", "已添加并切到「b」", "[{x x@g.com} {b y@g.com}]"},
		{"x@g.com", "已重新授权", "[{x x@g.com}]"},
		{"z@g.com", "还要重新授权", "[{x x@g.com} {z z@g.com}]"},
	} {
		t.Run(c.email, func(t *testing.T) {
			setup(t)
			putLive(t, cred("x@g.com", "t"))
			ok(t, Save("x"))
			fakeTerm(t)
			s := &server{}
			name, again := "x", true
			if c.email == "y@g.com" {
				name, again = "b", false
			}
			_, err := s.do("term", name, "", "", nil, false, again)
			ok(t, err)
			_, err = s.do("finish", "", "", "good-code", nil, false)
			bad(t, err)
			putLive(t, cred(c.email, "n"))
			for range 100 {
				s.mu.Lock()
				done := s.login == nil
				s.mu.Unlock()
				if done {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			s.mu.Lock()
			note, e, busy := s.note, s.noteErr, s.pending
			s.mu.Unlock()
			if e != nil || busy || !strings.Contains(note, c.note) || names() != c.list {
				t.Fatal(note, e, names())
			}
			wantLive(t, cred(c.email, "n"))
			_ = credDel(storeService, "z")
		})
	}
}

// 网页授权到一半改用终端：名字和要重新授权的号都带过去。
func TestWebToTerm(t *testing.T) {
	setup(t)
	putLive(t, cred("x@g.com", "t"))
	ok(t, Save("a"))
	s := &server{}
	_, err := s.do("relogin", "a", "", "", nil, false)
	ok(t, err)
	fakeTerm(t)
	_, err = s.do("term", "", "", "", nil, false)
	ok(t, err)
	if !s.login.Term || s.login.Want != "x@g.com" || s.login.Name != "a" {
		t.Fatal(s.login)
	}
	_, err = s.do("cancel", "", "", "", nil, false)
	ok(t, err)
	wantLive(t, cred("x@g.com", "t"))
}
