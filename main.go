package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const usage = `agt - Antigravity 换号台 ` + version + `

  agt                 列出所有号和上次查到的额度（* 是当前在用的）
  agt ui              打开界面
  agt add 名字        登录一个新号并存下来（只需授权这一次）
  agt relogin 名字    给已有的号重新授权（登录失效时用）
  agt use 名字或序号  切换到这个号
  agt save 名字       把当前登录的号存下来（已存过就是改名）
  agt rename 旧名 新名
  agt rm 名字或序号   删掉存的这一份（不影响谷歌账号本身）
  agt check           查当前号的额度
  agt ps              看哪些 Antigravity 程序还开着
  agt doctor          网络体检

add、relogin、use 可以加：
  --kill              强制关闭还开着的 Antigravity 和 agy（没保存的文件可能丢）
  --force             网络检查没通过也继续`

func interrupted() <-chan os.Signal {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	return c
}

// openUI 启动后台服务后自己立刻退出，这样再次双击总能打开窗口。
func openUI() error {
	u, hello, err := replaceOld()
	if err != nil {
		return err
	}
	if u != "" {
		return openWindow(u)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	c := exec.Command(exe, "--serve", hello)
	detach(c)
	return c.Start()
}

func pick(key string) (string, error) {
	list, err := loadIndex()
	if err != nil {
		return "", err
	}
	if byName(list, key) >= 0 {
		return key, nil
	}
	if n, e := strconv.Atoi(key); e == nil && n >= 1 && n <= len(list) {
		return list[n-1].Name, nil
	}
	return "", fmt.Errorf("没有「%s」这个号，运行 agt 看列表", key)
}

func show() error {
	list, err := loadIndex()
	if err != nil {
		return err
	}
	_, cur, err := getLive()
	if err != nil {
		return err
	}
	quota := loadQuota()
	for i, a := range list {
		m := " "
		if strings.EqualFold(a.Email, cur) {
			m = "*"
		}
		q, ok := quota[strings.ToLower(a.Email)]
		fmt.Println(strings.TrimRight(fmt.Sprintf("%s %d. %s  %s  %s", m, i+1, a.Name, a.Email, q.Tier), " "))
		if ok {
			fmt.Printf("     %s（%s 查询）\n", q, q.At.Local().Format("1月2日 15:04"))
		}
	}
	if cur == "" {
		fmt.Println("agy 当前没有登录。")
	} else if byEmail(list, cur) < 0 {
		fmt.Printf("当前登录的是 %s，还没存。运行 agt save 名字\n", cur)
	}
	return nil
}

// closing 执行 f；带了 --kill 就关掉还开着的程序再来一次。
func closing(kill bool, f func(pids ...int) error) error {
	err := f()
	var b *BusyError
	if !errors.As(err, &b) {
		return err
	}
	if !kill {
		return fmt.Errorf("%w\n请关掉后重试，或加 --kill 强制关闭", err)
	}
	var pids []int
	for _, p := range b.Procs {
		fmt.Println("正在关闭：" + p.Desc)
		pids = append(pids, p.PID)
	}
	return f(pids...)
}

func add(name string, again, kill bool) error {
	var l *Login
	err := closing(kill, func(pids ...int) (e error) { l, e = startLogin(name, again, pids); return })
	if err != nil {
		return err
	}
	go func() {
		<-interrupted()
		l.Cancel()
		fmt.Println("\n已取消，仍是原来的号。")
		os.Exit(130)
	}()
	fmt.Printf("在浏览器打开下面的链接，登录新的谷歌号：\n\n%s\n\n授权后，把授权码或跳转到的整条网址粘贴到这里，回车：\n", l.URL)
	code, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.TrimSpace(code) == "" {
		l.Cancel()
		return fmt.Errorf("没有输入，已取消，仍是原来的号")
	}
	got, err := l.Finish(code)
	if err == nil {
		fmt.Printf("已存并切到「%s」\n", got)
	}
	return err
}

func checkNetCLI(force bool) error {
	if err := needNet(force); err != nil {
		return fmt.Errorf("%w。确认没问题可以加 --force 继续", err)
	}
	return nil
}

func cli(a []string) error {
	signal.Ignore(syscall.SIGHUP) // --kill 可能连自己所在的 IDE 终端一起关掉，也要把切换做完
	has := func(f string) bool {
		n := len(a)
		a = slices.DeleteFunc(a, func(s string) bool { return s == f })
		return len(a) < n
	}
	kill, force := has("--kill"), has("--force")
	switch {
	case len(a) == 1 && a[0] == "ps":
		l, err := findBusy()
		for _, p := range l {
			fmt.Printf("%s（进程 %d）\n", p.Desc, p.PID)
		}
		if err == nil && len(l) == 0 {
			fmt.Println("都关了，可以切换。")
		}
		return err
	case len(a) == 1 && a[0] == "doctor":
		n := netReport(0)
		fmt.Printf("换号台授权、查额度：%s\n没设代理的终端：    %s\n", n.Login, n.Term)
		if n.Tip == "" {
			n.Tip = "两边出口一致，网络正常"
		}
		fmt.Println("结论：" + n.Tip + "。")
		return nil
	case len(a) == 1 && a[0] == "check":
		if err := RefreshQuota(); err != nil {
			return err
		}
		return show()
	case len(a) == 3 && a[0] == "rename":
		n, err := pick(a[1])
		if err == nil {
			err = Rename(n, a[2])
		}
		if err != nil {
			return err
		}
		return show()
	case len(a) == 0 || (len(a) == 1 && a[0] == "list"):
		return show()
	case len(a) == 1 && a[0] == "ui":
		return openUI()
	case len(a) == 2 && (a[0] == "add" || a[0] == "relogin"):
		n, again := a[1], a[0] == "relogin"
		if again {
			var err error
			if n, err = pick(n); err != nil {
				return err
			}
		}
		if err := checkNetCLI(force); err != nil {
			return err
		}
		return add(n, again, kill)
	case len(a) == 2 && a[0] == "save":
		if err := Save(a[1]); err != nil {
			return err
		}
		return show()
	case len(a) == 2 && (a[0] == "use" || a[0] == "rm"):
		n, err := pick(a[1])
		if err != nil {
			return err
		}
		if a[0] == "use" {
			if err = checkNetCLI(force); err == nil {
				err = closing(kill, func(pids ...int) error { return Use(n, pids...) })
			}
		} else {
			err = Remove(n)
		}
		if err != nil {
			return err
		}
		return show()
	}
	fmt.Println(usage)
	return nil
}

func main() {
	a := os.Args[1:]
	exe, _ := os.Executable()
	gui := runtime.GOOS == "windows" || strings.Contains(exe, ".app/")
	var err error
	switch {
	case len(a) > 0 && a[0] == "--serve":
		gui, err = true, serve(strings.Join(a[1:], " "))
	case gui && len(a) == 0:
		err = openUI()
	default:
		gui, err = false, cli(a)
	}
	if err != nil {
		if gui {
			alert(err.Error())
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
