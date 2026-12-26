package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"time"
)

// fetchTier 用 agy 官方的程序接口（agy acp）问当前号的会员等级，不建对话、不发消息。
// 只在 agy usage 成功之后调用：没登录时它可能会弹浏览器。旧版 agy 不支持就返回空。
func fetchTier(agy string) (id, name string) {
	c := exec.Command(agy, "acp")
	c.Env, c.Dir = withProxy(os.Environ()), os.TempDir()
	hideWindow(c)
	in, err := c.StdinPipe()
	if err != nil {
		return
	}
	out, err := c.StdoutPipe()
	if err != nil || c.Start() != nil {
		return
	}
	t := time.AfterFunc(12*time.Second, func() { _ = c.Process.Kill() })
	defer func() { t.Stop(); _ = in.Close(); _ = c.Process.Kill(); _ = c.Wait() }()
	_, _ = in.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{},"clientInfo":{"name":"agt","version":"` + version + `"}}}
{"jsonrpc":"2.0","id":2,"method":"authenticate","params":{"methodId":"oauth-personal"}}
`))
	r := bufio.NewScanner(out)
	r.Buffer(nil, 1<<20)
	for r.Scan() {
		var m struct {
			ID     any `json:"id"`
			Result struct {
				Meta struct {
					Antigravity struct {
						Tier struct{ ID, Name string } `json:"tier"`
					} `json:"antigravity"`
				} `json:"_meta"`
			} `json:"result"`
		}
		if json.Unmarshal(r.Bytes(), &m) == nil && m.ID == float64(2) {
			x := m.Result.Meta.Antigravity.Tier
			return x.ID, x.Name
		}
	}
	return
}

// tierLabel 是界面上显示的等级；没见过的等级照原名显示。
func tierLabel(id, name string) string {
	switch {
	case strings.Contains(id, "ultra"):
		return "Ultra"
	case strings.Contains(id, "g1-pro"):
		return "Pro"
	case strings.Contains(id, "g1-plus"):
		return "Plus"
	case id == "free-tier":
		return "免费版"
	case name != "":
		return name
	}
	return id
}
