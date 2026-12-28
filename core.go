// agt：Antigravity 终端版（agy）切号工具。
//
// agy 把当前登录的号存在系统凭据库的 gemini/antigravity（新版登录是 antigravity-unified）里
// （Mac 是钥匙串，Windows 是凭据管理器）。agt 给每个号另存一份，切换时原样写回。
// 凭据只进系统凭据库：不落文件、不显示、不发送。
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// AGT_* 环境变量只给测试用。
var (
	liveService  = env("AGT_LIVE_SERVICE", "gemini")
	storeService = env("AGT_STORE_SERVICE", "agt")
	homeDir      = env("AGT_HOME", filepath.Join(userHome(), ".config", "agt"))
	findBusy     = busyProcesses
	selfPID      = os.Getpid() // 自己启动的 agy（查额度、授权）不算「还开着」
)

const version = "1.2.0" // build.sh 也从这里取

const liveAccount = "antigravity"

func userHome() string { h, _ := os.UserHomeDir(); return h }

type Account struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// ---- 账号列表（只有名字和邮箱，没有凭据） ----

func indexPath() string { return filepath.Join(homeDir, "accounts.json") }

// loadIndex 读账号列表；文件丢了或坏了就用备份。
func loadIndex() ([]Account, error) {
	list, err := readIndex(indexPath())
	if err == nil {
		return list, nil
	}
	if bak, e := readIndex(backupPath()); e == nil {
		return bak, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return nil, err
}

func backupPath() string { return indexPath() + ".bak" }

func readIndex(path string) ([]Account, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var list []Account
	if json.Unmarshal(b, &list) == nil {
		return list, nil
	}
	// 早期命令行版存的是 {名字: 邮箱}
	var old map[string]string
	if json.Unmarshal(b, &old) != nil {
		return nil, fmt.Errorf("账号列表文件损坏：%s", path)
	}
	for n, e := range old {
		list = append(list, Account{n, e})
	}
	return list, nil
}

func saveIndex(list []Account) error {
	if list == nil {
		list = []Account{}
	}
	b, _ := json.MarshalIndent(list, "", "  ")
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return err
	}
	if _, err := readIndex(indexPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = os.Rename(indexPath(), indexPath()+".bad") // 坏文件留着，方便查原因
	}
	if err := writeFile(indexPath(), b); err != nil {
		return err
	}
	_ = writeFile(backupPath(), b)
	return nil
}

// writeFile 先写临时文件并落盘再改名，断电也不会留下半截文件。
func writeFile(path string, b []byte) error {
	f, err := os.OpenFile(path+".tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if e := f.Sync(); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func byName(list []Account, name string) int {
	for i, a := range list {
		if a.Name == name {
			return i
		}
	}
	return -1
}

func byEmail(list []Account, email string) int {
	for i, a := range list {
		if strings.EqualFold(a.Email, email) {
			return i
		}
	}
	return -1
}

var (
	nameRe   = regexp.MustCompile(`^[\p{L}\p{N}_.\-]{1,40}$`)
	digitsRe = regexp.MustCompile(`^[0-9]+$`)
	badRe    = regexp.MustCompile(`[^\p{L}\p{N}_.\-]`)
)

func checkName(n string) error {
	if !nameRe.MatchString(n) || digitsRe.MatchString(n) {
		return errors.New("名字只能用中英文、数字、点、横线、下划线，且不能是纯数字")
	}
	return nil
}

// ---- 凭据 ----

const b64Prefix = "go-keyring-base64:"

type payload struct {
	Token struct {
		Refresh string `json:"refresh_token"`
	} `json:"token"`
	Email   string `json:"id_token_email"`
	Unified bool   `json:"unified"`
}

// parse 解析凭据，顺便确认它是完整的。
func parse(secret string) (payload, error) {
	raw := []byte(secret)
	if s, ok := strings.CutPrefix(secret, b64Prefix); ok {
		raw, _ = base64.StdEncoding.DecodeString(s)
	}
	var d payload
	if json.Unmarshal(raw, &d) != nil || d.Token.Refresh == "" || d.Email == "" {
		return d, errors.New("看不懂 agy 的登录信息，可能是 agy 升级后改了格式。没有做任何改动")
	}
	return d, nil
}

func emailOf(secret string) (string, error) {
	d, err := parse(secret)
	return d.Email, err
}

// agy 有两处登录信息，同一时间只该有一处：
//   - 旧版登录：gemini/antigravity
//   - 新版登录（登录后选方案）：gemini/antigravity-unified，外加一个空的标记文件
//
// 凭据里的 unified 字段说明它属于哪一处，所以存档时不用另外记。
const unifiedAccount = "antigravity-unified"

func unifiedMarker() string {
	return env("AGT_MARKER", filepath.Join(userHome(), ".gemini", "antigravity-unified-session"))
}

// getLive 返回当前登录的凭据和邮箱；没登录时两者都为空。
// 两处都有时和 agy 一致（实测）：有标记文件用新版，没有用旧版。
func getLive() (string, string, error) {
	slots := []string{liveAccount, unifiedAccount}
	if _, err := os.Stat(unifiedMarker()); err == nil {
		slots = []string{unifiedAccount, liveAccount}
	}
	for _, slot := range slots {
		s, err := credGet(liveService, slot)
		if err != nil {
			return "", "", err
		}
		if s != "" {
			e, err := emailOf(s)
			return s, e, err
		}
	}
	return "", "", nil
}

// clearLive 移开本机的登录（两处都清）。
func clearLive() error {
	for _, slot := range []string{unifiedAccount, liveAccount} {
		if err := credDel(liveService, slot); err != nil {
			return err
		}
	}
	if err := os.Remove(unifiedMarker()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// setLive 把凭据放到它该在的那一处，并清掉另一处。
func setLive(secret string) error {
	d, err := parse(secret)
	if err != nil {
		return err
	}
	if d.Unified {
		if err := credSet(liveService, unifiedAccount, secret); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(unifiedMarker()), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(unifiedMarker(), os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		f.Close()
		return credDel(liveService, liveAccount)
	}
	if err := credSet(liveService, liveAccount, secret); err != nil {
		return err
	}
	if err := credDel(liveService, unifiedAccount); err != nil {
		return err
	}
	if err := os.Remove(unifiedMarker()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func put(list []Account, name, secret, email string) ([]Account, error) {
	if err := credSet(storeService, name, secret); err != nil {
		return list, err
	}
	if i := byName(list, name); i >= 0 {
		list[i].Email = email
	} else {
		list = append(list, Account{name, email})
	}
	return list, saveIndex(list)
}

// keepLive 在动当前登录之前先存一份最新的，保证不会丢号。
func keepLive(list []Account) ([]Account, string, error) {
	s, email, err := getLive()
	if err != nil || s == "" {
		return list, "", err
	}
	if i := byEmail(list, email); i >= 0 {
		list, err = put(list, list[i].Name, s, email)
		return list, s, err
	}
	list, err = put(list, autoName(list, email), s, email)
	return list, s, err
}

// autoName 用邮箱前半段起一个没用过的名字。
func autoName(list []Account, email string) string {
	base := badRe.ReplaceAllString(strings.Split(email, "@")[0], "_")
	if len(base) > 30 {
		base = base[:30]
	}
	if digitsRe.MatchString(base) {
		base = "g" + base
	}
	name := base
	for i := 2; byName(list, name) >= 0; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// Proc 是一个会用到登录信息的程序：终端里的 agy，或 Antigravity / Antigravity IDE（App 为真）。
type Proc struct {
	PID  int    `json:"pid"`
	App  bool   `json:"app"`
	Desc string `json:"desc"` // 帮用户认出是哪个窗口
	path string // 客户端程序的位置，切换后可以重新打开
	kids []int  // IDE 自己起的 agy，IDE 退出后应跟着退出
}

// BusyError 表示还有程序没关，附上清单供用户确认关闭。Note 是需要额外说明的情况。
type BusyError struct {
	Procs []Proc
	Note  string
}

func (e *BusyError) Error() string {
	var l []string
	for _, p := range e.Procs {
		l = append(l, fmt.Sprintf("%s（进程 %d）", p.Desc, p.PID))
	}
	return e.Note + "Antigravity 和 agy 共用同一个登录，要全部关闭才能继续。还开着：" + strings.Join(l, "、")
}

var quitWait, killWait = 5 * time.Second, 8 * time.Second // 先等客户端自己退出，再等强制结束生效

func apps(l []Proc) (a []Proc) {
	for _, p := range l {
		if p.App {
			a = append(a, p)
		}
	}
	return a
}

// needIdle 确认 IDE 和 agy 都已关闭。closePIDs 是用户已确认可以关闭的；
// 清单之外的不会关，照样报 BusyError 让用户再确认。客户端先请它正常退出，过了 quitWait 还在就强制结束。
func needIdle(closePIDs []int) error {
	p, err := findBusy()
	if err != nil {
		return fmt.Errorf("查不了 Antigravity 有没有在运行：%v", err)
	}
	if len(p) == 0 {
		return nil
	}
	allowed := slices.Clone(closePIDs)
	for _, x := range p {
		if !slices.Contains(closePIDs, x.PID) {
			return &BusyError{Procs: p}
		}
		allowed = append(allowed, x.kids...)
	}
	if a := apps(p); len(a) > 0 {
		for _, x := range a {
			_ = quitApp(x.PID)
		}
		forced := false
		for end := time.Now().Add(quitWait); ; time.Sleep(300 * time.Millisecond) {
			if p, err = findBusy(); err != nil {
				return err
			}
			if len(apps(p)) == 0 {
				break
			}
			if !time.Now().After(end) {
				continue
			}
			if forced {
				return &BusyError{p, "有客户端没能关掉，请手动退出后再检测。"}
			}
			for _, x := range apps(p) {
				if !slices.Contains(allowed, x.PID) { // 等的时候又新开的，没确认过
					return &BusyError{Procs: p}
				}
				_ = killApp(x.PID)
			}
			forced, end = true, time.Now().Add(killWait)
		}
	}
	for i := 0; i < 80; i++ {
		if p, err = findBusy(); err != nil {
			return err
		}
		if len(p) == 0 {
			time.Sleep(300 * time.Millisecond) // 让它可能还在写的凭据落定
			return nil
		}
		for _, x := range p {
			if x.App || !slices.Contains(allowed, x.PID) {
				return &BusyError{Procs: p}
			}
			if i == 0 || i == 40 { // 4 秒还没退，强制结束（只对 agy）
				_ = terminate(x.PID, i == 40)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return &BusyError{p, "有 agy 没能关掉，请手动退出后再检测。"}
}

// ---- 操作 ----

var opMu sync.Mutex

func locked(f func() error) error {
	opMu.Lock()
	defer opMu.Unlock()
	unlock, err := fileLock()
	if err != nil {
		return err
	}
	defer unlock()
	return f()
}

// Save 把当前登录的号存成 name；这个号已存过就是改名。
func Save(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	return locked(func() error {
		list, err := loadIndex()
		if err != nil {
			return err
		}
		s, email, err := getLive()
		if err != nil {
			return err
		}
		if s == "" {
			return errors.New("agy 当前没有登录，没东西可存")
		}
		if i := byEmail(list, email); i >= 0 && list[i].Name != name {
			return rename(list, i, name)
		}
		if i := byName(list, name); i >= 0 && !strings.EqualFold(list[i].Email, email) {
			return fmt.Errorf("「%s」已经是 %s 了，换个名字", name, list[i].Email)
		}
		_, err = put(list, name, s, email)
		return err
	})
}

func rename(list []Account, i int, to string) error {
	if byName(list, to) >= 0 {
		return fmt.Errorf("已经有叫「%s」的号了，换个名字", to)
	}
	from := list[i].Name
	s, err := credGet(storeService, from)
	if err != nil {
		return err
	}
	if s != "" {
		if err := credSet(storeService, to, s); err != nil {
			return err
		}
	}
	list[i].Name = to
	if err := saveIndex(list); err != nil {
		return err
	}
	return credDel(storeService, from)
}

func Rename(from, to string) error {
	if err := checkName(to); err != nil {
		return err
	}
	return locked(func() error {
		list, err := loadIndex()
		if err != nil {
			return err
		}
		i := byName(list, from)
		if i < 0 {
			return fmt.Errorf("没有「%s」这个号", from)
		}
		if from == to {
			return nil
		}
		return rename(list, i, to)
	})
}

func Use(name string, closePIDs ...int) error {
	return locked(func() error {
		list, err := loadIndex()
		if err != nil {
			return err
		}
		i := byName(list, name)
		if i < 0 {
			return fmt.Errorf("没有「%s」这个号", name)
		}
		want := list[i].Email
		_, cur, err := getLive()
		if err != nil {
			return err
		}
		if strings.EqualFold(cur, want) {
			return nil
		}
		if err := needIdle(closePIDs); err != nil {
			return err
		}
		target, err := credGet(storeService, name)
		if err != nil {
			return err
		}
		if target == "" {
			return fmt.Errorf("系统里找不到「%s」的登录凭据，请点它的“⋯ → 重新授权”", name)
		}
		if e, err := emailOf(target); err != nil {
			return err
		} else if !strings.EqualFold(e, want) {
			return fmt.Errorf("「%s」存的凭据和邮箱对不上，没有切换", name)
		}
		_, live, err := keepLive(list)
		if err != nil {
			return err
		}
		if err := setLive(target); err != nil {
			if live != "" {
				_ = setLive(live)
			}
			return err
		}
		return nil
	})
}

func Remove(name string) error {
	return locked(func() error {
		list, err := loadIndex()
		if err != nil {
			return err
		}
		i := byName(list, name)
		if i < 0 {
			return fmt.Errorf("没有「%s」这个号", name)
		}
		if err := credDel(storeService, name); err != nil {
			return err
		}
		if q := loadQuota(); len(q) > 0 {
			delete(q, strings.ToLower(list[i].Email))
			_ = saveQuota(q)
		}
		return saveIndex(append(list[:i], list[i+1:]...))
	})
}

// ---- 找 agy ----

func findAgy() (string, error) {
	if p := os.Getenv("AGT_AGY"); p != "" {
		return p, nil
	}
	if p, err := exec.LookPath("agy"); err == nil {
		return p, nil
	}
	h := userHome()
	var c []string
	if runtime.GOOS == "windows" {
		c = []string{filepath.Join(os.Getenv("LOCALAPPDATA"), "agy", "bin", "agy.exe"),
			filepath.Join(h, ".gemini", "bin", "agy.exe")}
	} else {
		c = []string{filepath.Join(h, ".local", "bin", "agy"), "/opt/homebrew/bin/agy",
			"/usr/local/bin/agy", filepath.Join(h, ".gemini", "bin", "agy")}
	}
	for _, p := range c {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("这台电脑上没找到 agy，请先安装 Antigravity 终端版")
}
