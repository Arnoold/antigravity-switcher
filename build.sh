#!/bin/bash
# 在 Mac 上打包 Mac 版和 Windows 版，结果在 dist/。需要 Go 1.27+。
set -euo pipefail
cd "$(dirname "$0")"
V=$(sed -n 's/^const version = "\(.*\)".*/\1/p' core.go)
B=$(mktemp -d); trap 'rm -rf "$B"' EXIT
export CGO_ENABLED=0
rm -f *.syso; mkdir -p dist
go run ./tools/icon "$B/icon.png"

# 图标和版本信息编进 exe
( mkdir "$B/res"; for s in 16 32 48 256; do sips -z $s $s "$B/icon.png" --out "$B/res/$s.png" >/dev/null; done
  cat > "$B/res/winres.json" <<J
{"RT_GROUP_ICON":{"APP":{"0000":["256.png","48.png","32.png","16.png"]}},
 "RT_MANIFEST":{"#1":{"0409":{"identity":{"name":"agt","version":"$V.0"},"execution-level":"as invoker","dpi-awareness":"system"}}},
 "RT_VERSION":{"#1":{"0000":{"fixed":{"file_version":"$V.0","product_version":"$V.0"},"info":{"0804":{"FileDescription":"Antigravity 换号台","ProductName":"Antigravity 换号台","FileVersion":"$V","OriginalFilename":"Antigravity换号台.exe"}}}}}}
J
  W="$(go env GOPATH)/bin/go-winres"; [ -x "$W" ] || go install github.com/tc-hib/go-winres@v0.3.3  # 只在第一次联网下载
  "$W" make --in "$B/res/winres.json" --out rsrc --arch amd64 )
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o "$B/win.exe" . &
w=$!
GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o "$B/arm" . & a=$!
GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o "$B/x64" . & x=$!
wait $w; wait $a; wait $x
rm -f *.syso

A="$B/Antigravity换号台.app"; mkdir -p "$A/Contents/MacOS" "$A/Contents/Resources" "$B/i.iconset"
lipo -create "$B/arm" "$B/x64" -output "$A/Contents/MacOS/agt"
for s in 16 32 128 256 512; do
  sips -z $s $s "$B/icon.png" --out "$B/i.iconset/icon_${s}x$s.png" >/dev/null
  sips -z $((s*2)) $((s*2)) "$B/icon.png" --out "$B/i.iconset/icon_${s}x$s@2x.png" >/dev/null
done
iconutil -c icns "$B/i.iconset" -o "$A/Contents/Resources/icon.icns"
cat > "$A/Contents/Info.plist" <<P
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>agt</string><key>CFBundleIdentifier</key><string>local.agt.switcher</string>
<key>CFBundleName</key><string>Antigravity换号台</string><key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleIconFile</key><string>icon</string><key>CFBundleShortVersionString</key><string>$V</string>
<key>CFBundleVersion</key><string>$V</string><key>LSMinimumSystemVersion</key><string>13.0</string><key>LSUIElement</key><true/>
</dict></plist>
P
codesign --force -s - "$A"; codesign --verify --strict "$A"

rm -rf dist/Antigravity换号台.app dist/*.zip dist/*.exe
cp "$A/Contents/MacOS/agt" dist/agt; cp -R "$A" dist/; cp "$B/win.exe" dist/Antigravity换号台.exe
mkdir "$B/mac" "$B/winz"
cp -R "$A" 使用说明.txt "$B/mac/"; cp dist/Antigravity换号台.exe "$B/winz/"
# Windows 记事本要 BOM + CRLF；压缩包文件名要标 UTF-8，否则中文乱码
python3 - "$B/winz" 使用说明.txt "$B/unused.zip" <<'P'
import sys,zipfile,os
d,t,o=sys.argv[1:]
open(os.path.join(d,"使用说明.txt"),"w",encoding="utf-8-sig",newline="\r\n").write(open(t,encoding="utf-8").read())
with zipfile.ZipFile(o,"w",zipfile.ZIP_DEFLATED) as z:
    for f in sorted(os.listdir(d)): z.write(os.path.join(d,f),f)
P
# 合并包：Mac 和 Windows 放一起
python3 - "$A" "$B/winz" dist/Antigravity换号台.zip <<'P'
import sys,zipfile,os
app,win,o=sys.argv[1:]
with zipfile.ZipFile(o,"w",zipfile.ZIP_DEFLATED) as z:
    for r,_,fs in os.walk(app):
        for f in fs:
            p=os.path.join(r,f); z.write(p,"Mac/"+os.path.relpath(p,os.path.dirname(app)))
    z.write(os.path.join(win,"Antigravity换号台.exe"),"Windows/Antigravity换号台.exe")
    z.write(os.path.join(win,"使用说明.txt"),"使用说明.txt")
P
cp dist/Antigravity换号台.zip "dist/antigravity-switcher-$V.zip"  # GitHub 会去掉附件名里的中文
ls -lh dist
