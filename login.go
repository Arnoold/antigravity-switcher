package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Login 是一次进行中的“添加新号”。
type Login struct {
	Want  string // 重新授权时必须是这个邮箱
	Known bool   // 登录的号以前存过
	Name  string
	URL   string
	Term  bool // 在终端里授权，没有链接和授权码

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	exited chan struct{}
	prev   string // 登录前的凭据，失败时写回
	agy    string
	seen   string // 上次看到的登录信息
	kept   string // 取消时发现已经登录好，存下来的名字
	unlock func()
	mu     sync.Mutex
	out    strings.Builder
	once   sync.Once
}

func (l *Login) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(p)
}

func (l *Login) output() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.String()
}

var authURL = regexp.MustCompile(`https://\S+\s`)

func withProxy(e []string) []string {
	for _, kv := range e {
		k, v, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, "HTTPS_PROXY") && v != "" {
			return e
		}
	}
	if p := systemProxy(); p != "" {
		e = append(e, "HTTPS_PROXY="+p, "HTTP_PROXY="+p)
	}
	return e
}

func StartLogin(name string, closePIDs ...int) (*Login, error) {
	return startLogin(name, false, closePIDs)
}

// startLogin 备份并移开当前登录，启动 agy login，返回授权链接。
// 成功后必须以 Finish 或 Cancel 收尾，期间一直占着操作锁。
// name 为空时登录后用邮箱起名；again 表示给已有的号重新授权。
func startLogin(name string, again bool, closePIDs []int) (*Login, error) {
	l, agy, err := prepare(name, again, closePIDs)
	if err != nil {
		return nil, err
	}
	l.cmd = exec.Command(agy, "login", "--no-browser")
	l.cmd.Env = withProxy(os.Environ())
	l.cmd.Stdout, l.cmd.Stderr = l, l
	hideWindow(l.cmd)
	if l.stdin, err = l.cmd.StdinPipe(); err == nil {
		err = l.cmd.Start()
	}
	if err != nil {
		l.cmd = nil
		return nil, l.fail(fmt.Errorf("启动 agy 失败：%v", err))
	}
	go func() { _ = l.cmd.Wait(); close(l.exited) }()

	deadline := time.After(30 * time.Second)
	for {
		if u := authURL.FindString(l.output()); u != "" {
			l.URL = strings.TrimSpace(u)
			return l, nil
		}
		select {
		case <-l.exited:
			return nil, l.fail(errors.New("agy 没有给出授权链接：" + l.reason()))
		case <-deadline:
			return nil, l.fail(errors.New("等了 30 秒，agy 还没给出授权链接"))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// prepare 关掉用户确认过的程序，保存并移开当前登录。成功后占着操作锁。
func prepare(name string, again bool, closePIDs []int) (l *Login, agy string, err error) {
	if name != "" || again {
		if err := checkName(name); err != nil {
			return nil, "", err
		}
	}
	agy, err = findAgy()
	if err != nil {
		return nil, "", err
	}
	opMu.Lock()
	fu, err := fileLock()
	if err != nil {
		opMu.Unlock()
		return nil, "", err
	}
	l = &Login{Name: name, exited: make(chan struct{}), unlock: func() { fu(); opMu.Unlock() }}
	list, err := loadIndex()
	if err == nil {
		switch i := byName(list, name); {
		case again && i < 0:
			err = fmt.Errorf("没有「%s」这个号", name)
		case again:
			l.Want = list[i].Email
		case i >= 0:
			err = fmt.Errorf("已经有叫「%s」的号了，换个名字", name)
		}
	}
	if err == nil {
		err = needIdle(closePIDs)
	}
	if err == nil {
		_, l.prev, err = keepLive(list)
	}
	if err != nil {
		l.unlock()
		return nil, "", err
	}
	// 只删本机这一条，不用 agy logout，避免旧号的凭据被一起作废。
	if err := clearLive(); err != nil {
		return nil, "", l.fail(err)
	}
	return l, agy, nil
}

var secretRe = regexp.MustCompile(`(\bya29\.|\b1//|\b4/)[A-Za-z0-9_.\-]+|((?:code|state|code_challenge|access_token|refresh_token|id_token)=)[^&\s"]+`)

func (l *Login) reason() string { return explain(l.output()) }

// explain 从 agy 的输出里取出失败原因：常见情况给中文说明，原文始终附上（去掉凭据）。
func explain(out string) string {
	if _, after, ok := strings.Cut(out, "press Enter:"); ok {
		out = after
	}
	var last string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "https://accounts.google.com/o/oauth2/") {
			continue
		}
		last = line
		if strings.HasPrefix(line, "Error:") {
			break
		}
	}
	if last == "" {
		return "agy 没有给出原因，请重试一次"
	}
	raw := secretRe.ReplaceAllString(strings.TrimSpace(strings.TrimPrefix(last, "Error:")), "$2***")
	low, tip := strings.ToLower(raw), ""
	switch {
	case strings.Contains(low, "invalid_grant"):
		tip = "授权码不对、过期了或已经用过，请重新添加，用新链接授权"
	case strings.Contains(low, "state mismatch"):
		tip = "粘贴的网址不是这次链接跳转出来的，请重新添加，用新链接授权"
	case strings.Contains(low, "verification is required"):
		tip = "谷歌要求先验证这个号。点“在终端里授权”重新登录，它要你验证时打开链接，当场验证完就能用"
	case strings.Contains(low, "no authorization code"):
		tip = "粘贴的内容里没有授权码"
	case regexp.MustCompile(`proxyconnect|dial tcp|timeout|connection re|eof|no such host|deadline`).MatchString(low):
		tip = "网络没连上谷歌，请检查代理软件后重新添加"
	}
	if tip == "" {
		return raw
	}
	return tip + "。原始报错：" + raw
}

// Ended：agy 自己退出了（比如等太久），这次授权已经不能用。
func (l *Login) Ended() bool {
	select {
	case <-l.exited:
		return true
	default:
		return false
	}
}

func (l *Login) stop() {
	if l.cmd != nil {
		_ = l.cmd.Process.Kill()
		<-l.exited
	}
}

// fail 结束登录并把原来的号写回去。
func (l *Login) fail(cause error) error {
	l.once.Do(func() {
		l.stop()
		if l.Term {
			if l.kept = l.cancelTerm(); l.kept != "" {
				l.unlock()
				return
			}
		}
		if l.prev != "" {
			if err := setLive(l.prev); err != nil {
				cause = fmt.Errorf("%v；而且没能恢复原来的号（%v），请在列表里点它的「切换」", cause, err)
			}
		}
		l.unlock()
	})
	return cause
}

func (l *Login) Cancel() { _ = l.fail(errors.New("已取消")) }

// Finish 提交授权码（或整条回调网址）并保存新号，返回实际存的名字。
func (l *Login) Finish(code string) (string, error) {
	code = strings.TrimSpace(code)
	if code == "" || strings.ContainsAny(code, "\r\n") {
		return "", errors.New("请粘贴授权码，或授权后跳转到的整条网址")
	}
	if _, err := io.WriteString(l.stdin, code+"\n"); err != nil {
		return "", l.fail(errors.New("登录没成功：" + l.reason()))
	}
	select {
	case <-l.exited:
	case <-time.After(90 * time.Second):
		return "", l.fail(errors.New("登录超时，多半是网络连不上谷歌，请检查代理后重试"))
	}
	secret, email, err := getLive()
	if err != nil {
		return "", l.fail(err)
	}
	if secret == "" {
		return "", l.fail(errors.New("登录没成功：" + l.reason()))
	}
	if l.other(email) {
		_ = clearLive()
		return "", l.fail(fmt.Errorf("刚才登录的是 %s，不是「%s」的 %s，没有改动。请重新授权，在谷歌页面选对账号", email, l.Name, l.Want))
	}
	name, err := l.keep(secret, email)
	if err != nil {
		return "", l.fail(err)
	}
	l.once.Do(l.unlock)
	return name, nil
}

// keep 把刚登录的号存进列表，返回实际的名字。
func (l *Login) keep(secret, email string) (string, error) {
	list, err := loadIndex()
	if err != nil {
		return "", err
	}
	name := l.Name
	if i := byEmail(list, email); i >= 0 {
		name, l.Known = list[i].Name, true // 这个号以前存过，更新它
	} else if name == "" || l.other(email) || byName(list, name) >= 0 {
		name = autoName(list, email)
	}
	_, err = put(list, name, secret, email)
	return name, err
}
