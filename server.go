package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

//go:embed index.html
var page []byte

type server struct {
	key     string // 随机口令，防止别的网页或程序调用本机接口
	host    string
	mu      sync.Mutex
	login   *Login
	pending bool
	clients int
	idle    time.Time         // 最后一个窗口关掉的时间
	hello   string            // 打开时提示一次
	apps    map[string]string // 见过的客户端 → 位置，切换后可以重新打开
	expired map[string]bool   // 登录已失效的号（小写邮箱）
	once    sync.Once
	quit    chan struct{}
}

func sessionPath() string { return filepath.Join(homeDir, "session") }

func (s *server) stop() { s.once.Do(func() { close(s.quit) }) }

// replaceOld 处理已经开着的实例：同版本返回它的地址；别的版本让它退出，由新的接替。
func replaceOld() (u, hello string, err error) {
	if u = runningURL(); u == "" {
		return "", "", nil
	}
	c := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}
	r, err := c.Get(u + "version")
	if err != nil {
		return "", "", nil
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 100))
	r.Body.Close()
	if r.StatusCode != 200 { // 1.0 版没有这个接口，也没法让它退出
		return "", "这是新版。旧版的窗口还开着，请把它关掉。", nil
	}
	if string(b) == version {
		return u, "", nil
	}
	r, err = c.Post(u+"quit", "application/json", strings.NewReader("{}"))
	if err != nil {
		return "", "", err
	}
	r.Body.Close()
	if r.StatusCode != 204 {
		return "", "", errors.New("另一个版本的换号台正在添加新号，请先在它的窗口里完成或取消，再打开这个版本")
	}
	for range 50 {
		if _, e := os.Stat(sessionPath()); e != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", "已换成这个版本（" + version + "），原来的窗口可以关掉了。", nil
}

// runningURL 返回已经开着的那个实例的地址，没有则为空。
func runningURL() string {
	b, err := os.ReadFile(sessionPath())
	if err != nil {
		return ""
	}
	u := strings.TrimSpace(string(b))
	c := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	r, err := c.Get(u)
	if err != nil {
		return ""
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		return ""
	}
	return u
}

func serve(hello string) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	k := make([]byte, 24)
	_, _ = rand.Read(k)
	s := &server{key: hex.EncodeToString(k), host: ln.Addr().String(), quit: make(chan struct{}), hello: hello,
		idle: time.Now().Add(45 * time.Second)} // 刚启动多等一会儿浏览器
	url := "http://" + s.host + "/" + s.key + "/"
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(sessionPath(), []byte(url), 0o600); err != nil {
		return err
	}
	h := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go s.watch()
	go func() {
		select {
		case <-s.quit:
		case <-interrupted():
		}
		if b, _ := os.ReadFile(sessionPath()); string(b) == url { // 别删掉新实例的
			_ = os.Remove(sessionPath())
		}
		// 等手上的切换、授权收尾，别停在半路。
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			s.cancelLogin()
			if opMu.TryLock() {
				break
			}
		}
		ctx, c := context.WithTimeout(context.Background(), time.Second)
		defer c()
		_ = h.Shutdown(ctx)
		_ = h.Close()
	}()
	if os.Getenv("AGT_NO_WINDOW") == "" {
		if err := openWindow(url); err != nil {
			return err
		}
	}
	if err := h.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	return nil
}

// watch：窗口都关了就退出，不在后台常驻。
func (s *server) watch() {
	for range time.Tick(time.Second) {
		s.mu.Lock()
		grace := 10 * time.Second
		if s.login != nil {
			grace = time.Minute
		}
		done := s.clients == 0 && time.Since(s.idle) > grace
		s.mu.Unlock()
		if done {
			s.stop()
			return
		}
	}
}

func (s *server) cancelLogin() {
	s.mu.Lock()
	l := s.login
	s.login = nil
	s.mu.Unlock()
	if l != nil {
		l.Cancel()
	}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	origin := r.Header.Get("Origin")
	if r.Host != s.host || len(parts) != 2 || subtle.ConstantTimeCompare([]byte(parts[0]), []byte(s.key)) != 1 ||
		(origin != "" && origin != "http://"+s.host) {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; connect-src 'self'; base-uri 'none'; form-action 'none'")
	switch {
	case r.Method == "GET" && parts[1] == "":
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	case r.Method == "GET" && parts[1] == "alive":
		s.alive(w, r)
	case r.Method == "GET" && parts[1] == "state":
		s.mu.Lock()
		m := s.hello
		s.hello = ""
		l := s.login
		if l != nil && !s.pending && l.Ended() { // agy 等太久自己退了
			s.login = nil
		} else {
			l = nil
		}
		s.mu.Unlock()
		var err error
		if l != nil {
			err = l.fail(errors.New("这次授权等太久，已经作废，仍是原来的号。请重新开始"))
		}
		s.reply(w, m, err, false)
	case r.Method == "GET" && parts[1] == "version":
		_, _ = io.WriteString(w, version)
	case r.Method == "GET" && parts[1] == "running":
		l, err := findBusy()
		if err != nil {
			http.Error(w, "unknown", 500)
			return
		}
		s.see(l)
		s.mu.Lock()
		ended := s.login != nil && !s.pending && s.login.Ended()
		s.mu.Unlock()
		h.Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"procs": append([]Proc{}, l...), "ended": ended})
	case r.Method == "GET" && parts[1] == "net":
		h.Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(netReport(0))
	case r.Method == "POST" && parts[1] == "quit":
		s.mu.Lock()
		busy := s.login != nil || s.pending
		s.mu.Unlock()
		if busy {
			http.Error(w, "busy", 409)
			return
		}
		w.WriteHeader(204)
		s.stop()
	case r.Method == "POST":
		var in struct {
			Name, To, Code string
			Close          []int
			Net            bool // 网络不对也继续（用户确认过）
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) != nil {
			http.Error(w, "bad request", 400)
			return
		}
		msg, err := s.do(parts[1], in.Name, in.To, in.Code, in.Close, in.Net)
		s.reply(w, msg, err, err == nil && (parts[1] == "use" || parts[1] == "finish"))
	default:
		http.NotFound(w, r)
	}
}

func (s *server) alive(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.clients++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.clients--
		s.idle = time.Now()
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte(": ok\n\n"))
	w.(http.Flusher).Flush()
	select {
	case <-r.Context().Done():
	case <-s.quit:
	}
}

// see 记下开着的客户端。
func (s *server) see(l []Proc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range apps(l) {
		if s.apps == nil {
			s.apps = map[string]string{}
		}
		if n, _, _ := strings.Cut(p.Desc, "，"); p.path != "" {
			s.apps[n] = p.path
		}
	}
}

func (s *server) setExpired(email string, v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.expired == nil {
		s.expired = map[string]bool{}
	}
	s.expired[strings.ToLower(email)] = v
}

func (s *server) do(op, name, to, code string, closePIDs []int, anyNet bool) (string, error) {
	s.mu.Lock()
	l, pending := s.login, s.pending
	s.mu.Unlock()
	if pending {
		return "", errors.New("上一步还没做完，请稍等")
	}
	if l != nil && op != "finish" && op != "cancel" {
		return "", errors.New("正在添加新号，请先完成或取消")
	}
	switch op {
	case "use":
		if err := needNet(anyNet); err != nil {
			return "", err
		}
		return "已切到「" + name + "」，现在可以打开 agy 或 Antigravity 了", Use(name, closePIDs...)
	case "quota":
		_, email, _ := getLive()
		err := RefreshQuota()
		var x *ExpiredError
		if errors.As(err, &x) {
			s.setExpired(x.Email, true)
		} else if q := loadQuota()[strings.ToLower(email)]; err == nil && time.Since(q.At) < 5*time.Second { // 真的查到了才算
			s.setExpired(email, false)
		}
		return "", err
	case "open":
		s.mu.Lock()
		p := s.apps[name]
		s.mu.Unlock()
		if p == "" {
			return "", errors.New("不知道「" + name + "」装在哪，请自己打开它")
		}
		if err := openApp(p); err != nil {
			return "", errors.New("没能打开「" + name + "」，请自己打开它")
		}
		return "正在打开 " + name, nil
	case "save":
		return "已保存「" + name + "」", Save(name)
	case "rename":
		return "已改名为「" + to + "」", Rename(name, to)
	case "remove":
		return "已删除「" + name + "」", Remove(name)
	case "cancel":
		s.cancelLogin()
		return "已取消，仍是原来的号", nil
	case "add", "relogin":
		s.setPending(true)
		defer s.setPending(false)
		if err := needNet(anyNet); err != nil {
			return "", err
		}
		l, err := startLogin(name, op == "relogin", closePIDs)
		if err != nil {
			return "", err
		}
		s.mu.Lock()
		s.login = l
		s.mu.Unlock()
		return "", nil
	case "finish":
		if l == nil {
			return "", errors.New("没有进行中的登录，请重新添加")
		}
		if strings.TrimSpace(code) == "" {
			return "", errors.New("请粘贴授权码，或授权后跳转到的整条网址")
		}
		s.setPending(true)
		defer s.setPending(false)
		got, err := l.Finish(code)
		s.mu.Lock()
		s.login = nil
		s.mu.Unlock()
		if err != nil {
			return "", err
		}
		if _, email, e := getLive(); e == nil {
			s.setExpired(email, false)
		}
		if l.Want != "" {
			return "「" + got + "」已重新授权", nil
		}
		if l.Known {
			return "这个号之前存过，叫「" + got + "」，已更新并切到它", nil
		}
		return "已添加并切到「" + got + "」", nil
	}
	return "", errors.New("未知操作")
}

func (s *server) setPending(v bool) { s.mu.Lock(); s.pending = v; s.mu.Unlock() }

func (s *server) reply(w http.ResponseWriter, msg string, err error, done bool) {
	type login struct {
		Name string `json:"name"`
		URL  string `json:"url"`
		Want string `json:"want"`
	}
	type account struct {
		Account
		Quota   *Quota `json:"quota"`
		Expired bool   `json:"expired"`
	}
	out := struct {
		Accounts []account `json:"accounts"`
		Busy     []Proc    `json:"busy"`
		Current  string    `json:"current"`
		Login    *login    `json:"login"`
		Warn     string    `json:"warn"`
		Msg      string    `json:"msg"`
		Error    string    `json:"error"`
		NeedNet  string    `json:"needNet"`
		Reopen   []string  `json:"reopen"` // 切换前关掉的客户端
		Version  string    `json:"version"`
	}{Accounts: []account{}, Msg: msg, Version: version}
	if err != nil {
		out.Msg, out.Error = "", err.Error()
		var b *BusyError
		if errors.As(err, &b) {
			out.Busy, out.Error = b.Procs, b.Note
			s.see(b.Procs)
		}
		var n *NetError
		if errors.As(err, &n) {
			out.NeedNet, out.Error = n.Tip, ""
		}
	}
	if list, e := loadIndex(); e != nil {
		out.Warn = e.Error()
	} else {
		quota := loadQuota()
		for _, a := range list {
			s.mu.Lock()
			v := account{Account: a, Expired: s.expired[strings.ToLower(a.Email)]}
			s.mu.Unlock()
			if q, ok := quota[strings.ToLower(a.Email)]; ok {
				v.Quota = &q
			}
			out.Accounts = append(out.Accounts, v)
		}
	}
	s.mu.Lock()
	if done {
		for n := range s.apps {
			out.Reopen = append(out.Reopen, n)
		}
		slices.Sort(out.Reopen)
	}
	if s.login != nil {
		out.Login = &login{s.login.Name, s.login.URL, s.login.Want}
	}
	s.mu.Unlock()
	if out.Login == nil {
		var e error
		if _, out.Current, e = getLive(); e != nil {
			out.Warn = e.Error()
		}
	}
	if _, e := findAgy(); e != nil {
		out.Warn = e.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
