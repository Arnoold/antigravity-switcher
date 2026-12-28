package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 终端授权：打开系统终端运行官方的 agy，在里面登录，换号台只等着登录信息出现再保存。
// agy login 命令遇到“账号需要验证”会直接算失败；agy 自己的登录画面可以当场验证完继续。

var openTerm = openTerminal

const termScript = "agy-login.command" // 只有 Mac 用

// StartTerm 备份并移开当前登录，然后打开终端。和 startLogin 一样，要以 FinishTerm 或 Cancel 收尾。
func StartTerm(name string, again bool, closePIDs []int) (*Login, error) {
	l, agy, err := prepare(name, again, closePIDs)
	if err != nil {
		return nil, err
	}
	l.Term, l.agy = true, agy
	if err := l.OpenTerm(); err != nil {
		return nil, l.fail(err)
	}
	return l, nil
}

// OpenTerm 打开终端窗口；用户不小心关掉了可以再开一次。
func (l *Login) OpenTerm() error {
	if termPID() != 0 {
		return errors.New("登录用的终端还开着，找一下那个窗口。想重来就先关掉它，再点重新打开")
	}
	dir := termDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(dir, "pid"))
	if err := openTerm(l.agy, dir); err != nil {
		return errors.New("没能打开终端：" + err.Error())
	}
	return nil
}

// termDir 是空文件夹，agy 问要不要信任时没有顾虑。
func termDir() string { return filepath.Join(homeDir, "login") }

// termPID 是换号台自己打开、现在还在跑的那个 agy；没有就是 0。用户自己开的不算，不能替他关。
func termPID() int {
	b, _ := os.ReadFile(filepath.Join(termDir(), "pid"))
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	p, err := findBusy()
	if err == nil && n > 0 {
		for _, x := range p {
			if !x.App && x.PID == n {
				return n
			}
		}
	}
	return 0
}

// Signed 报告终端里是不是已经登录好。连续两次看到同样的登录信息才算，避免读到写了一半的。
func (l *Login) Signed() bool {
	s, _, err := getLive()
	if err != nil {
		s = ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	same := s != "" && s == l.seen
	l.seen = s
	return same
}

// FinishTerm 保存终端里登录的号。agy 留着不关，用户可能还要在里面验证。
func (l *Login) FinishTerm() (string, error) {
	s, email, err := getLive()
	if err == nil && s == "" {
		err = errors.New("登录信息又不见了，请重新授权")
	}
	var name string
	if err == nil {
		name, err = l.keep(s, email)
	}
	if err != nil {
		return "", l.fail(err)
	}
	l.once.Do(l.unlock)
	return name, nil
}

// cancelTerm 关掉还停在登录画面的 agy。登录其实已经完成时不关，把新号存下来并返回它的名字。
func (l *Login) cancelTerm() string {
	save := func() string {
		if s, email, err := getLive(); err == nil && s != "" {
			if name, err := l.keep(s, email); err == nil {
				return name
			}
		}
		return ""
	}
	if n := save(); n != "" {
		return n
	}
	_ = os.Remove(filepath.Join(termDir(), termScript)) // 终端还没来得及开的话，别再开了
	for i := range 60 {
		pid := termPID()
		if pid == 0 {
			break
		}
		if i == 0 || i == 30 {
			_ = closeTerm(pid, i == 30)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return save() // 关的那一下可能刚好登录完
}

// other 说明终端里登录的不是要重新授权的那个号。
func (l *Login) other(email string) bool { return l.Want != "" && !strings.EqualFold(email, l.Want) }
