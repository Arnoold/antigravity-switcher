package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 和 agy 一样通过 /usr/bin/security 读写，这样条目的访问权限一致，不会弹窗。
func security(stdin string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "/usr/bin/security", args...)
	c.Stdin = strings.NewReader(stdin)
	var o, e bytes.Buffer
	c.Stdout, c.Stderr = &o, &e
	err := c.Run()
	if ctx.Err() != nil {
		return "", -1, errors.New("钥匙串没有响应，看看是不是弹了授权窗口或被锁住了")
	}
	var x *exec.ExitError
	if errors.As(err, &x) {
		return "", x.ExitCode(), errors.New(strings.TrimSpace(e.String()))
	}
	return strings.TrimRight(o.String(), "\n"), 0, err
}

const notFound = 44

func credGet(service, account string) (string, error) {
	s, rc, err := security("", "find-generic-password", "-s", service, "-a", account, "-w")
	if rc == notFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取钥匙串失败：%v", err)
	}
	return s, nil
}

var safeRe = regexp.MustCompile(`^[A-Za-z0-9+/=:_\-]+$`)

func credSet(service, account, secret string) error {
	// security -i 单行上限 4096，超了会被截断
	if !safeRe.MatchString(secret) || len(secret) > 3800 {
		return errors.New("凭据格式或长度不对，没有写入")
	}
	// 走标准输入，凭据不会出现在进程列表里
	_, _, err := security(fmt.Sprintf("add-generic-password -U -s \"%s\" -a \"%s\" -w \"%s\"\n",
		service, account, secret), "-i")
	if got, e := credGet(service, account); e != nil || got != secret {
		return fmt.Errorf("写入钥匙串失败：%v %v", err, e)
	}
	return nil
}

func credDel(service, account string) error {
	_, rc, err := security("", "delete-generic-password", "-s", service, "-a", account)
	if err != nil && rc != notFound {
		return fmt.Errorf("删除钥匙串条目失败：%v", err)
	}
	return nil
}

func ps(col string) (map[string][2]string, error) {
	out, err := exec.Command("/bin/ps", "-axo", "pid=,ppid=,"+col+"=").Output()
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile(`^\s*(\d+)\s+(\d+)\s+(.*?)\s*$`)
	m := map[string][2]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if f := re.FindStringSubmatch(l); f != nil {
			m[f[1]] = [2]string{f[2], f[3]}
		}
	}
	return m, nil
}

var appRe = regexp.MustCompile(`/(Antigravity(?: IDE)?)\.app/Contents/MacOS/[^/]+$`)

// busyProcesses 列出在跑的 Antigravity 程序和终端里的 agy。
// IDE 自己起的 agy 不单列，记在 IDE 的 kids 里。
func busyProcesses() ([]Proc, error) {
	comm, err := ps("comm")
	if err != nil {
		return nil, err
	}
	root := os.Getenv("AGT_TEST_ROOT") // 测试时只看这个目录下的程序，不碰真的
	var found []Proc
	for pid, v := range comm {
		if !strings.HasPrefix(v[1], root) {
			continue
		}
		n, _ := strconv.Atoi(pid)
		if m := appRe.FindStringSubmatch(v[1]); m != nil {
			found = append(found, Proc{PID: n, App: true, path: v[1][:strings.Index(v[1], ".app/")+4], Desc: m[1] + "，" + describe(pid, true)})
		}
	}
	for pid, v := range comm {
		if filepath.Base(v[1]) != "agy" || !strings.HasPrefix(v[1], root) {
			continue
		}
		if v[0] == strconv.Itoa(selfPID) {
			continue
		}
		n, _ := strconv.Atoi(pid)
		if !strings.Contains(comm[v[0]][1], "Antigravity") {
			found = append(found, Proc{PID: n, Desc: "agy，" + describe(pid, false)})
			continue
		}
		for up, k := v[0], 0; k < 10 && up != "1" && up != "0"; up, k = comm[up][0], k+1 {
			for i := range found {
				if found[i].App && strconv.Itoa(found[i].PID) == up {
					found[i].kids = append(found[i].kids, n)
				}
			}
		}
	}
	return found, nil
}

// quitApp 请程序正常退出，等于 Cmd+Q：有没保存的文件它会先问。
func quitApp(pid int) error {
	return exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-e",
		fmt.Sprintf(`ObjC.import("AppKit"); $.NSRunningApplication.runningApplicationWithProcessIdentifier(%d).terminate`, pid)).Run()
}

// openApp 打开切换前关掉的客户端。
func openApp(path string) error { return exec.Command("/usr/bin/open", path).Run() }

// killApp 强制结束客户端，它的辅助进程会跟着退出。
func killApp(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }

func describe(pid string, app bool) string {
	var d []string
	out, _ := exec.Command("/bin/ps", "-o", "tty=,lstart=", "-p", pid).Output()
	if f := strings.Fields(string(out)); len(f) >= 5 {
		if app {
		} else if f[0] == "??" {
			d = append(d, "后台运行")
		} else {
			d = append(d, "终端 "+f[0])
		}
		if t, err := time.ParseInLocation("Jan 2 15:04:05 2006", strings.Join(f[len(f)-4:], " "), time.Local); err == nil {
			d = append(d, t.Format("1月2日 15:04")+" 打开")
		}
	}
	if app {
		return strings.Join(d, "，")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, _ = exec.CommandContext(ctx, "/usr/sbin/lsof", "-a", "-d", "cwd", "-p", pid, "-Fn").Output()
	for _, l := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(l, "n/"); ok {
			d = append(d, "文件夹 "+strings.Replace("/"+p, userHome(), "~", 1))
		}
	}
	if len(d) == 0 {
		return "刚退出"
	}
	return strings.Join(d, "，")
}

func terminate(pid int, force bool) error {
	if force {
		return syscall.Kill(pid, syscall.SIGKILL)
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}

func systemProxy() string {
	out, _ := exec.Command("/usr/sbin/scutil", "--proxy").Output()
	get := func(k string) string {
		m := regexp.MustCompile(`(?m)^\s*` + k + ` : (.+)$`).FindSubmatch(out)
		if m == nil {
			return ""
		}
		return string(m[1])
	}
	if get("HTTPSEnable") == "1" && get("HTTPSProxy") != "" {
		return "http://" + get("HTTPSProxy") + ":" + get("HTTPSPort")
	}
	if get("SOCKSEnable") == "1" && get("SOCKSProxy") != "" {
		return "socks5://" + get("SOCKSProxy") + ":" + get("SOCKSPort")
	}
	return ""
}

func fileLock() (func(), error) {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(homeDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, errors.New("另一个 agt 正在操作，请稍后再试")
	}
	return func() { f.Close() }, nil
}

// openTerminal 打开系统终端运行 agy。用 .command 文件，不需要自动化权限，也会用用户设的默认终端。
func openTerminal(agy, dir string) error {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	f := filepath.Join(dir, termScript)
	s := "#!/bin/zsh\ncd " + q(dir) + "\nclear\n" +
		"print '在下面登录要添加的谷歌号。看到输入框和你的邮箱就是登录好了，换号台会自动保存。\\n'\necho $$ > pid\nexec " + q(agy) + "\n"
	if err := os.WriteFile(f, []byte(s), 0o700); err != nil {
		return err
	}
	if os.Getenv("AGT_NO_WINDOW") != "" {
		return nil
	}
	return exec.Command("/usr/bin/open", f).Run()
}

// closeTerm 关掉登录用的 agy。
func closeTerm(pid int, force bool) error { return terminate(pid, force) }

func hideWindow(*exec.Cmd) {}

func detach(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

// openWindow 优先用 Chrome / Edge 的独立窗口，没有就用默认浏览器。
func openWindow(url string) error {
	for _, app := range []string{"Google Chrome", "Microsoft Edge"} {
		if _, err := os.Stat("/Applications/" + app + ".app"); err == nil {
			if exec.Command("/usr/bin/open", "-na", app, "--args", "--app="+url, "--window-size=920,780").Run() == nil {
				return nil
			}
		}
	}
	return exec.Command("/usr/bin/open", url).Run()
}

func alert(msg string) {
	_ = exec.Command("/usr/bin/osascript", "-e", "on run a", "-e",
		`display alert "Antigravity 换号台" message (item 1 of a)`, "-e", "end run", msg).Run()
}
