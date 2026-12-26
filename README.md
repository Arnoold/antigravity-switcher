# Antigravity 换号台

在一台电脑上切换多个 Google Antigravity 账号。每个账号授权一次，以后点一下就换，不用反复登录。

终端版 `agy`、Antigravity 和 Antigravity IDE 共用同一个登录，切一次三个都换。

## 下载

到右侧的 **Releases** 下载 `antigravity-switcher-x.x.x.zip`，解压后：

- **Mac**（macOS 13 及以上）：打开 `Mac` 文件夹，双击蓝色图标。第一次提示“无法验证”时点“完成”，再到“系统设置 → 隐私与安全性”点“仍要打开”。
- **Windows**（10 / 11，64 位）：打开 `Windows` 文件夹，双击 `Antigravity换号台`。弹出“Windows 已保护你的电脑”时，点“更多信息 → 仍要运行”。

出现这些提示是因为程序没有买签名证书。电脑上要先装好 [Antigravity CLI](https://antigravity.google/docs/cli/install)。

详细用法见 [使用说明.txt](使用说明.txt)。

## 它做什么，不做什么

- 登录由官方的 `agy` 完成，登录凭据存在系统自带的凭据库里（Mac 钥匙串 / Windows 凭据管理器），不会发到别处。
- 只做切换：不转发请求，不做号池，不会自动换号，也不会换 IP。
- 会显示会员等级和剩余额度，都是通过 `agy` 查的。
- 检查网络时会访问 Cloudflare 和 Google，查看当前的出口 IP。

这是个人做的小工具，不是 Google 官方产品。

## 自己编译

需要 Mac 和 Go 1.27 以上：

```bash
go test .
./build.sh
```

结果在 `dist/`。
