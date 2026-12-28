# Markdown 文件链接自定义 Scheme 跳转说明

MindFS 默认会在网页内打开 Markdown 中的 `file://` 和本地文件链接。如需点击后改由本机应用或自定义脚本打开，可在前端配置自定义 URL Scheme（仅保存在当前浏览器 `localStorage`，不会同步到后端）。

## 1. 前端配置方式

打开左侧边栏右上角菜单 → **项目与文件** → **文件链接**：

1. 切换为 **自定义 Scheme**。
2. 填写 **URL 模板**（例如：`mindfs-open://open?project={projectPath}&file={filePathWithLineCol}`）。
3. 点击下方变量按钮可在光标处插入占位符，保存后即时生效。

### 预定义变量（均为纯完整路径，不带 `file://` 前缀）

| 按钮 | 占位符 | 说明 | 示例（Windows / macOS） |
| --- | --- | --- | --- |
| 项目路径 | `{projectPath}` | 当前项目完整路径 | `D:/mindfs` · `/Users/alice/mindfs` |
| 文件路径 | `{filePath}` | 目标文件完整路径（相对路径会自动拼接项目路径） | `D:/mindfs/web/src/App.tsx` |
| 路径:行 | `{filePathWithLine}` | 文件完整路径带行数（无行数默认 `:1`） | `D:/mindfs/web/src/App.tsx:42` |
| 路径:行:列 | `{filePathWithLineCol}` | 文件完整路径带行数列数（无行列默认 `:1:1`，仅有行默认 `:line:1`） | `D:/mindfs/web/src/App.tsx:42:5` |

### 路径与特殊字符处理

- Windows 反斜杠 `\` 会统一规范为 `/`。
- 保留 `/` 与 `:` 不转义，避免路径型 Scheme 被破坏；空格、`%`、`#`、`?`（以及 query 参数中的 `&`、`=`、`+`）会自动做 percent-encoding。
- 原 `file://` 链接中已编码的 `%20` 会先解码再统一编码，不会产生双重转义。
- 在路径段（非 query）里拼接 POSIX 绝对路径时会自动折叠多余的 `//`（例如 `myscheme://file/{filePath}` 展开为 `myscheme://file/Users/...`）。
- 仅拦截 Markdown 中的文件链接；侧栏文件树、关联文件、Git Diff 及内嵌图片仍保持网页内打开。

---

## 2. 本机注册自定义 Scheme（不弹终端/黑窗口）

仓库内提供了三端即用注册脚本（默认注册 `mindfs-open://`，可通过参数自定义名称，且重复执行不会覆盖你改过的处理脚本）：

| 平台 | 脚本 | 静默机制（无黑窗） |
| --- | --- | --- |
| Windows | [`scripts/file-link-scheme/register-windows.ps1`](../scripts/file-link-scheme/register-windows.ps1) | `HKCU\Software\Classes\<scheme>` → `wscript.exe`（GUI 子系统，窗口样式 `0`）→ `handler.ps1` |
| macOS | [`scripts/file-link-scheme/register-macos.sh`](../scripts/file-link-scheme/register-macos.sh) | `osacompile` 编译无界面 `.app`（`LSUIElement=true`）接收 Apple Event → 后台执行 `~/.local/bin/<scheme>.sh` |
| Linux | [`scripts/file-link-scheme/register-linux.sh`](../scripts/file-link-scheme/register-linux.sh) | `~/.local/share/applications/<scheme>.desktop`（`Terminal=false`、`NoDisplay=true`）+ `xdg-mime` → `~/.local/bin/<scheme>.sh` |

### Windows（PowerShell，无需管理员权限）

```powershell
# 注册（默认协议 mindfs-open://，弹窗显示名默认 MindFS Open，脚本生成在 $HOME\mindfs-open\）
powershell -ExecutionPolicy Bypass -File scripts\file-link-scheme\register-windows.ps1

# 自定义协议名与浏览器弹窗显示名
powershell -ExecutionPolicy Bypass -File scripts\file-link-scheme\register-windows.ps1 -Scheme my-open -DisplayName "我的编辑器"

# 卸载注册表项
powershell -ExecutionPolicy Bypass -File scripts\file-link-scheme\register-windows.ps1 -Uninstall
```

生成后编辑 `$HOME\mindfs-open\handler.ps1`，将末尾命令替换为你要启动的程序即可（注意 Windows PowerShell 5.1 的 `Start-Process -ArgumentList` 不会自动给含空格的参数加引号，路径参数建议用 `` "`"$filePath`"" `` 包裹，例如：`Start-Process -FilePath "code.cmd" -ArgumentList @("--goto", "`"${filePath}:${line}:${col}`"") -WindowStyle Hidden`）。

### macOS（Shell）

```bash
# 注册（默认协议 mindfs-open://，弹窗显示名默认 MindFS Open，脚本生成在 ~/.local/bin/mindfs-open.sh）
bash scripts/file-link-scheme/register-macos.sh

# 自定义协议名与浏览器弹窗显示名
bash scripts/file-link-scheme/register-macos.sh --scheme my-open --display-name "我的编辑器"

# 卸载 .app 注册
bash scripts/file-link-scheme/register-macos.sh --uninstall
```

生成后编辑 `~/.local/bin/mindfs-open.sh`，将末尾命令替换为你的目标打开命令（例如 `nohup code --goto "${FILE_PATH}:${LINE}:${COL}" >/dev/null 2>&1 &`）。

### Linux（Shell）

```bash
# 注册（默认协议 mindfs-open://，弹窗显示名默认 MindFS Open，脚本生成在 ~/.local/bin/mindfs-open.sh）
bash scripts/file-link-scheme/register-linux.sh

# 自定义协议名与浏览器弹窗显示名
bash scripts/file-link-scheme/register-linux.sh --scheme my-open --display-name "我的编辑器"

# 卸载 .desktop 注册
bash scripts/file-link-scheme/register-linux.sh --uninstall
```

生成后编辑 `~/.local/bin/mindfs-open.sh`，将末尾命令替换为你的目标打开命令。

---

## 3. 注册原理速览

- **Windows**：写入当前用户注册表 `HKCU\Software\Classes\<scheme>`，包含空字符串值 `URL Protocol = ""`、`Application\ApplicationName`（浏览器弹窗显示名），并在 `shell\open\command` 默认值里传入 `"%1"`。
- **macOS**：`.app/Contents/Info.plist` 中声明 `CFBundleURLTypes` / `CFBundleURLSchemes`、`CFBundleDisplayName` / `CFBundleName`（浏览器弹窗显示名）与 `LSUIElement = true`，并通过 LaunchServices 的 `lsregister -f` 注册；系统通过 Apple Event（`open location`）把 URL 传给 `.app`。
- **Linux**：在 `~/.local/share/applications/<scheme>.desktop` 中声明 `Name=`（浏览器弹窗显示名）、`MimeType=x-scheme-handler/<scheme>;` 与 `Exec=<handler> %u`，执行 `xdg-mime default` 绑定默认处理器。

> 浏览器首次点击自定义 Scheme 时会弹一次「是否允许打开外部应用」，勾选「始终允许」后后续即可直接静默触发。

## 4. 快速测试

在 MindFS 填入 `mindfs-open://open?project={projectPath}&file={filePathWithLineCol}`，或直接在终端验证系统注册是否生效：

- **Windows**：`Start-Process "mindfs-open://open?project=D:/my%20repo&file=D:/my%20repo/src/index.ts:12:4"`
- **macOS**：`open "mindfs-open://open?project=/Users/alice/my%20repo&file=/Users/alice/my%20repo/src/index.ts:12:4"`
- **Linux**：`xdg-open "mindfs-open://open?project=/home/alice/my%20repo&file=/home/alice/my%20repo/src/index.ts:12:4"`
