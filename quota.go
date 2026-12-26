package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// QuotaItem 是一条额度。Left 为剩余比例 0–1，-1 表示不知道。
type QuotaItem struct {
	Group  string  `json:"group"`
	Window string  `json:"window"`
	Left   float64 `json:"left"`
	Reset  string  `json:"reset"`
}

type Quota struct {
	At    time.Time   `json:"at"`
	Items []QuotaItem `json:"items"`
	Tier  string      `json:"tier"` // 会员等级，空 = 没查到
}

func (q Quota) String() string {
	var l []string
	for _, i := range q.Items {
		w := map[string]string{"weekly": "每周", "5h": "5 小时", "daily": "每日"}[i.Window]
		if w == "" {
			w = i.Window
		}
		s := shortGroup(i.Group) + " " + w + "剩余未知"
		if t, err := time.Parse(time.RFC3339, i.Reset); err == nil && t.Before(time.Now()) {
			s = strings.TrimSuffix(s, "剩余未知") + "已重置"
		} else if i.Left >= 0 {
			s = strings.TrimSuffix(s, "剩余未知") + "剩 " + strconv.Itoa(int(i.Left*100+1e-6)) + "%"
		}
		l = append(l, s)
	}
	return strings.Join(l, "，")
}

// shortGroup："Claude and GPT models" → "Claude/GPT"
func shortGroup(g string) string {
	if n := len(g) - len(" models"); n > 0 && strings.EqualFold(g[n:], " models") {
		g = g[:n]
	}
	return strings.Replace(g, " and ", "/", 1)
}

func quotaPath() string { return filepath.Join(homeDir, "quota.json") }

// loadQuota 读各号上次查到的额度（按小写邮箱）。只是缓存，坏了就当没有。
func loadQuota() map[string]Quota {
	m := map[string]Quota{}
	if b, err := os.ReadFile(quotaPath()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func saveQuota(m map[string]Quota) error {
	b, _ := json.Marshal(m)
	return writeFile(quotaPath(), b)
}

func parseQuota(out []byte) ([]QuotaItem, error) {
	var d struct {
		Status   string `json:"status"`
		Response string `json:"response"`
		Command  struct {
			Data struct {
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						Name   string   `json:"name"`
						Window string   `json:"window"`
						Left   *float64 `json:"remaining_fraction"`
						Reset  string   `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if json.Unmarshal(out, &d) != nil {
		return nil, errors.New("看不懂 agy 返回的额度信息")
	}
	var items []QuotaItem
	for _, g := range d.Command.Data.Groups {
		for _, b := range g.Buckets {
			q := QuotaItem{Group: g.Name, Window: b.Window, Left: -1, Reset: b.Reset}
			if q.Window == "" {
				q.Window = b.Name
			}
			if b.Left != nil {
				q.Left = *b.Left
			} else { // 用完时比例可能被省略，从文字版里取
				re := regexp.MustCompile(regexp.QuoteMeta(g.Name+"\t"+b.Name+"\t") + `(\d+)%`)
				if m := re.FindStringSubmatch(d.Response); m != nil {
					n, _ := strconv.Atoi(m[1])
					q.Left = float64(n) / 100
				}
			}
			items = append(items, q)
		}
	}
	if len(items) == 0 {
		return nil, errors.New("agy 没有返回额度")
	}
	return items, nil
}

// ExpiredError 表示谷歌不再认这个号保存的登录，要重新授权。
type ExpiredError struct{ Email string }

func (e *ExpiredError) Error() string { return "这个号的登录已经失效，需要重新授权" }

var expiredRe = regexp.MustCompile(`(?i)please sign in|not signed in|sign in again|invalid_grant|token has been expired or revoked`)

// RefreshQuota 查当前号的额度。别的操作正在进行时直接跳过。
// 全程占着操作锁：agy 查额度时可能续期并写回凭据，不能和切换同时发生。
func RefreshQuota() error {
	if !opMu.TryLock() {
		return nil
	}
	defer opMu.Unlock()
	unlock, err := fileLock()
	if err != nil {
		return nil
	}
	defer unlock()
	_, email, err := getLive()
	if err != nil || email == "" {
		return err
	}
	agy, err := findAgy()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, agy, "usage", "--json")
	c.Env = withProxy(os.Environ())
	hideWindow(c)
	var out, errOut strings.Builder
	c.Stdout, c.Stderr = &out, &errOut
	c.WaitDelay = 2 * time.Second
	err = c.Run()
	if ctx.Err() != nil {
		return errors.New("查询超时，可能是网络没连上谷歌")
	}
	if err != nil {
		raw := explain(errOut.String() + "\n" + out.String())
		if expiredRe.MatchString(raw) {
			return &ExpiredError{email}
		}
		return errors.New(raw)
	}
	items, err := parseQuota([]byte(out.String()))
	if err != nil {
		return err
	}
	if _, now, e := getLive(); e != nil || !strings.EqualFold(now, email) {
		return nil // 查询期间换了号，结果不能算在谁头上
	}
	m := loadQuota()
	key := strings.ToLower(email)
	q := Quota{time.Now(), items, m[key].Tier}
	if t := tierLabel(fetchTier(agy)); t != "" {
		q.Tier = t
	}
	m[key] = q
	return saveQuota(m)
}
