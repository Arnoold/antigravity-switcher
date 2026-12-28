package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	advapi     = syscall.NewLazyDLL("advapi32.dll")
	credReadW  = advapi.NewProc("CredReadW")
	credWriteW = advapi.NewProc("CredWriteW")
	credDelW   = advapi.NewProc("CredDeleteW")
	credFree   = advapi.NewProc("CredFree")
	kernel     = syscall.NewLazyDLL("kernel32.dll")
	createMtx  = kernel.NewProc("CreateMutexW")
	msgBox     = syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")
)

type credential struct {
	Flags, Type         uint32
	TargetName, Comment *uint16
	LastWritten         syscall.Filetime
	BlobSize            uint32
	Blob                *byte
	Persist, AttrCount  uint32
	Attributes          uintptr
	TargetAlias, User   *uint16
}

const errNotFound = syscall.Errno(1168)

func utf16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

// agy 用的条目名是 "服务:账号"，内容是原始字节。
func credGet(service, account string) (string, error) {
	var c *credential
	r, _, err := credReadW.Call(uintptr(unsafe.Pointer(utf16(service+":"+account))), 1, 0, uintptr(unsafe.Pointer(&c)))
	if r == 0 {
		if err == errNotFound {
			return "", nil
		}
		return "", fmt.Errorf("读取 Windows 凭据失败：%v", err)
	}
	defer credFree.Call(uintptr(unsafe.Pointer(c)))
	return string(unsafe.Slice(c.Blob, c.BlobSize)), nil
}

func credSet(service, account, secret string) error {
	if secret == "" || len(secret) > 2560 {
		return errors.New("凭据长度不对，没有写入")
	}
	b := []byte(secret)
	c := credential{Type: 1, TargetName: utf16(service + ":" + account), User: utf16(account),
		BlobSize: uint32(len(b)), Blob: &b[0], Persist: 2}
	if r, _, err := credWriteW.Call(uintptr(unsafe.Pointer(&c)), 0); r == 0 {
		return fmt.Errorf("写入 Windows 凭据失败：%v", err)
	}
	if got, err := credGet(service, account); err != nil || got != secret {
		return fmt.Errorf("写入 Windows 凭据后回读不一致：%v", err)
	}
	return nil
}

func credDel(service, account string) error {
	r, _, err := credDelW.Call(uintptr(unsafe.Pointer(utf16(service+":"+account))), 1, 0)
	if r == 0 && err != errNotFound {
		return fmt.Errorf("删除 Windows 凭据失败：%v", err)
	}
	return nil
}

func busyProcesses() ([]Proc, error) {
	h, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(h)
	names, parent := map[uint32]string{}, map[uint32]uint32{}
	e := syscall.ProcessEntry32{}
	e.Size = uint32(unsafe.Sizeof(e))
	for err = syscall.Process32First(h, &e); err == nil; err = syscall.Process32Next(h, &e) {
		names[e.ProcessID] = strings.ToLower(syscall.UTF16ToString(e.ExeFile[:]))
		parent[e.ProcessID] = e.ParentProcessID
	}
	// 只认官方程序名：换号台自己的 exe 名字里也有 Antigravity
	apps := map[string]string{"antigravity.exe": "Antigravity", "antigravity ide.exe": "Antigravity IDE",
		"antigravity-ide.exe": "Antigravity IDE", "antigravity_ide.exe": "Antigravity IDE", "antigravityide.exe": "Antigravity IDE"}
	var found []Proc
	for pid, n := range names {
		if apps[n] != "" && names[parent[pid]] != n { // 同名子进程是它的辅助进程
			found = append(found, Proc{PID: int(pid), App: true, path: exePath(pid), Desc: apps[n] + "，" + describe(pid)})
		}
	}
	for pid, n := range names {
		if n != "agy.exe" || int(parent[pid]) == selfPID {
			continue
		}
		if apps[names[parent[pid]]] == "" {
			found = append(found, Proc{PID: int(pid), Desc: "agy，" + describe(pid)})
			continue
		}
		for up, k := parent[pid], 0; k < 10 && up != 0; up, k = parent[up], k+1 {
			for i := range found {
				if found[i].App && found[i].PID == int(up) {
					found[i].kids = append(found[i].kids, int(pid))
				}
			}
		}
	}
	return found, nil
}

// quitApp 请程序正常关闭（不带 /F，等于点窗口的关闭按钮）：有没保存的文件它会先问。
func quitApp(pid int) error {
	c := exec.Command("taskkill", "/PID", fmt.Sprint(pid))
	hideWindow(c)
	return c.Run()
}

// openApp 打开切换前关掉的客户端。
func openApp(path string) error { return exec.Command(path).Start() }

func exePath(pid uint32) string {
	h, err := syscall.OpenProcess(0x1000, false, pid)
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(h)
	b := make([]uint16, 1024)
	n := uint32(len(b))
	if ok, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("QueryFullProcessImageNameW").Call(uintptr(h), 0,
		uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(&n))); ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(b[:n])
}

// killApp 强制结束客户端和它的全部子进程。
func killApp(pid int) error {
	c := exec.Command("taskkill", "/PID", fmt.Sprint(pid), "/T", "/F")
	hideWindow(c)
	return c.Run()
}

func describe(pid uint32) string {
	h, err := syscall.OpenProcess(0x1000, false, pid) // PROCESS_QUERY_LIMITED_INFORMATION
	if err != nil {
		return "打开时间未知"
	}
	defer syscall.CloseHandle(h)
	var c, e, k, u syscall.Filetime
	if syscall.GetProcessTimes(h, &c, &e, &k, &u) != nil {
		return "打开时间未知"
	}
	return time.Unix(0, c.Nanoseconds()).Format("1月2日 15:04") + " 打开"
}

// Windows 没有温和结束控制台程序的通用办法，直接结束。
func terminate(pid int, _ bool) error {
	h, err := syscall.OpenProcess(syscall.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	return syscall.TerminateProcess(h, 1)
}

func systemProxy() string {
	var k syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER,
		utf16(`Software\Microsoft\Windows\CurrentVersion\Internet Settings`), 0, syscall.KEY_READ, &k) != nil {
		return ""
	}
	defer syscall.RegCloseKey(k)
	var typ, on uint32
	n := uint32(4)
	if syscall.RegQueryValueEx(k, utf16("ProxyEnable"), nil, &typ, (*byte)(unsafe.Pointer(&on)), &n) != nil || on == 0 {
		return ""
	}
	buf := make([]uint16, 1024)
	n = uint32(len(buf) * 2)
	if syscall.RegQueryValueEx(k, utf16("ProxyServer"), nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &n) != nil {
		return ""
	}
	return parseWinProxy(syscall.UTF16ToString(buf))
}

func fileLock() (func(), error) {
	h, _, err := createMtx.Call(0, 0, uintptr(unsafe.Pointer(utf16(`Local\agt-operation-`+storeService))))
	if h == 0 {
		return nil, err
	}
	if err == syscall.ERROR_ALREADY_EXISTS {
		syscall.CloseHandle(syscall.Handle(h))
		return nil, errors.New("另一个 agt 正在操作，请稍后再试")
	}
	return func() { syscall.CloseHandle(syscall.Handle(h)) }, nil
}

// openTerminal 用 start 开一个新的命令行窗口运行 agy。
func openTerminal(agy, dir string) error {
	if os.Getenv("AGT_NO_WINDOW") != "" {
		return nil
	}
	c := exec.Command("cmd.exe")
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000,
		CmdLine: `cmd.exe /s /c "start "Antigravity" /D "` + dir + `" "` + agy + `""`}
	if err := c.Run(); err != nil {
		return err
	}
	// 打开前确认过没有别的 agy，现在这个就是刚开的。
	p, err := findBusy()
	for _, x := range p {
		if !x.App {
			return os.WriteFile(filepath.Join(dir, "pid"), []byte(fmt.Sprint(x.PID)), 0o600)
		}
	}
	return err
}

// closeTerm 关掉登录用的 agy 和它的子进程。
func closeTerm(pid int, _ bool) error { return killApp(pid) }

func hideWindow(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

func detach(c *exec.Cmd) { hideWindow(c) }

func openWindow(url string) error {
	for _, v := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		for _, p := range []string{`Microsoft\Edge\Application\msedge.exe`, `Google\Chrome\Application\chrome.exe`} {
			exe := filepath.Join(os.Getenv(v), p)
			if _, err := os.Stat(exe); err == nil && os.Getenv(v) != "" {
				if exec.Command(exe, "--app="+url, "--window-size=920,780").Start() == nil {
					return nil
				}
			}
		}
	}
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

func alert(msg string) {
	msgBox.Call(0, uintptr(unsafe.Pointer(utf16(msg))), uintptr(unsafe.Pointer(utf16("Antigravity 换号台"))), 0x10)
}
