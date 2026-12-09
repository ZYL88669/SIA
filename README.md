# SIA

SIA 是面向 Windows、OpenWrt 和 Android 的订阅与分流管理工具。导入订阅后，可以管理节点、设置自动切换，并在 Mihomo 与 sing-box 之间选择。

- **Windows** · 托盘管理与本地浏览器控制台。
- **OpenWrt** · LuCI 控制台，支持所有局域网设备或指定 IPv4 地址分流。
- **Android** · 手机端管理界面与 VPN 连接。
- **分流** · 内置 456 条规则，支持自定义规则和中国域名及 IP 地域库。
- **更新** · Mihomo、sing-box、规则库和 SIA 程序分别按需更新。

[GitHub Releases](https://github.com/ZYL88669/SIA/releases) · [第三方组件](THIRD-PARTY.md)

## 安装

- Windows x64 和 NanoPi R28S 可从 [v0.1.22 下载](https://github.com/ZYL88669/SIA/releases/tag/v0.1.22)。
- Android 可从 [v0.1.23 下载](https://github.com/ZYL88669/SIA/releases/tag/v0.1.23)。

| 设备 | 安装包 | 要求 |
| --- | --- | --- |
| NanoPi R28S | SIA-0.1.22-OpenWrt-NanoPi-R28S-aarch64_generic.apk | FriendlyWrt/OpenWrt 25.12 系列，apk-tools 3.x，软件包架构为 aarch64_generic，已启用 LuCI |
| Windows | SIA-0.1.22-Windows-x64-Setup.exe 或 SIA-0.1.22-Windows-x64-Portable.zip | Windows 10/11 x64 |
| Android | SIA-0.1.23-Android-arm64-v8a.apk | Android 8.0（API 26）及以上，arm64-v8a |

本地构建产物位于 `dist/`。使用同版本的 SHA256SUMS 文件核对哈希。Windows 安装器未做 Authenticode 签名。

### NanoPi R28S

1. 在路由器运行 `cat /etc/apk/arch`，应能看到 `aarch64_generic`。用 `df -h /overlay /tmp` 查看可用空间。包安装大小约 146 MiB，建议 overlay 至少预留 180 MiB，并为上传包在 /tmp 预留相应空间。
2. 在 Windows 上打开保存两个文件的目录，通过 PowerShell 上传 OpenWrt 包和公钥。将 `router-address` 替换为路由器的局域网地址。

   ```powershell
   scp .\SIA-0.1.22-OpenWrt-NanoPi-R28S-aarch64_generic.apk .\SIA-OpenWrt-signing.pem.pub root@router-address:/tmp/
   ssh root@router-address
   ```

3. 在路由器的 SSH 终端运行下列命令。SIA 公钥仅用于此次安装的临时密钥目录。

   ```sh
   mkdir -p /tmp/sia-keys
   cp /etc/apk/keys/* /tmp/sia-keys/
   cp /tmp/SIA-OpenWrt-signing.pem.pub /tmp/sia-keys/
   apk --keys-dir /tmp/sia-keys add /tmp/SIA-0.1.22-OpenWrt-NanoPi-R28S-aarch64_generic.apk
   /etc/init.d/sia enable
   /etc/init.d/sia start
   /etc/init.d/rpcd restart
   ```

4. 重新登录 LuCI，打开「服务 → SIA」。导入订阅，选择节点，再启动代理。
5. 如要托管局域网设备，先停用同一路由器上的其他透明转发，再启用「局域网 IPv4 TCP 与 DNS」。范围可选「所有设备」或「指定 IP」。

`apk del sia` 卸载 SIA。卸载时停止 SIA 服务并撤去 SIA 防火墙表。设置保存在 `/etc/sia`，可用于重装。

### Windows

1. 运行安装版 EXE，从开始菜单打开 SIA。使用便携版时，完整解压后运行 `SIA\sia.exe`。
2. 左键点击任务栏通知区域的 SIA 图标，在默认浏览器中打开管理页面并添加订阅。图标折叠时，先点击任务栏的「^」。
3. 右键点击图标可开启或关闭代理。勾选「Windows 系统代理」后，跟随系统代理的应用会在 SIA 运行时使用它。独立配置代理的应用可填写 `127.0.0.1:17689`，支持 HTTP 和 SOCKS5。
4. 关闭浏览器网页后，SIA 保持运行。右键点击「退出 SIA」可结束程序并恢复由 SIA 接管前的系统代理设置。
5. 右键点击托盘图标并勾选「开机自启」，SIA 会在当前用户登录 Windows 时启动托盘。
6. 两种版本的订阅和规则都保存在当前用户的 `%APPDATA%\SIA`。安装版可从 Windows 的「已安装的应用」卸载。

### Android

Android 安装包支持 Android 8.0（API 26）及以上版本的 arm64-v8a 设备。

1. 安装 Android 专用 APK，打开 SIA 后导入订阅。
2. 选节点并启动代理，按系统提示授权 VPN。已启动代理时也可用「连接 VPN」重新发起授权。
3. 在 SIA 停止代理会同时断开 VPN。也可通过 VPN 通知断开，再回到 SIA 点击「连接 VPN」。
4. 在「节点」可切换默认排序和延迟排序，或开启自动切换。支持指定候选节点和按设定间隔测速择优。

### Linux

以下步骤适用于从源码构建的 Debian 或 Ubuntu 桌面安装包，支持 amd64 和 arm64。安装时使用你的构建产物文件名，以下以 amd64 为例。

```sh
sudo apt install ./SIA-0.1.3-Linux-amd64.deb
sia launch
```

也可以从桌面应用菜单启动。将需要代理的应用指向 `127.0.0.1:17689`。终止后台面板可运行 `sia shutdown`。用户设置保存于 `~/.config/SIA` 或 XDG_CONFIG_HOME 下的 SIA 目录。

### 订阅和分流

- 粘贴订阅链接后，SIA 按内容识别 Clash/Mihomo YAML 或 JSON、明文节点链接和 Base64。首选响应只有回环地址或空节点时，SIA 会尝试获取通用格式。支持 Shadowsocks、VMess、VLESS、Trojan、AnyTLS、HTTP 和 SOCKS5 的常见节点配置，WebSocket、gRPC 和 REALITY 按对应协议支持。无法转换的条目显示在订阅跳过计数中。
- 更新时可留空沿用保存的链接。下载或校验失败保留原配置。服务运行中应用设置时会短暂重启核心。
- 9 个节点选择分类为「节点选择、常用国外网站、谷歌服务、游戏平台、社交媒体、Telegram、流媒体、AI 服务、微软服务」。可用本地规则把流量指向这些分类，并为各组选择出口。
- 规则模式按自定义规则、设备本地规则、内置规则、地域规则的顺序匹配。其余中国域名与中国目的 IP 使用直连，其他连接走「节点选择」。全局模式采用「节点选择」，直连模式使用直接出口。
- Windows 和 OpenWrt 自带 456 条分流规则，可在「订阅 → 管理规则」查看。前 312 条沿用原规则和顺序，后 144 条补充常用服务。本地已有同类型、同值的规则会优先匹配。
- 测速需要启动核心。单个测速和批量测速均通过实际节点发出请求。
- Windows、OpenWrt 和 Android 的节点列表可切换「默认排序」和「延迟排序」。选择延迟排序会启动一次批量测速，完成后按延迟从低到高排列。无响应的节点显示在末尾。

### 更新管理

在「当前设备 → 更新管理」打开弹窗，SIA 自动查询各项最新版本。选择某一项的「更新」开始下载。

- **Mihomo、sing-box** · Windows 和 OpenWrt 使用各自 GitHub 仓库的稳定版。Android 查询新版 SIA 安装包中的核心版本，通过覆盖安装完成更新。
- **规则库** · 更新中国域名和 IP 数据，校验通过后应用到两种核心。失败时恢复原库。
- **SIA 软件** · 通过 SIA 的 GitHub Releases 获取当前设备的安装包。Android 下载后点击「安装」并确认系统提示。Windows 打开安装向导。OpenWrt 校验签名并在升级后恢复代理运行状态，升级失败时恢复上一个已发布的版本。

### 本地配置

OpenWrt 的订阅地址、节点、已选出口、转发设置和界面中保存的规则位于 `/etc/sia/profile.json`。请将该文件的备份保存在公开仓库以外。

可在 `/etc/sia/rules.local.json` 放入单独维护的规则目录。服务启动时读取，修改文件后可通过 `/etc/init.d/sia restart` 应用。文件支持 4096 条规则，最多 1 MiB。新装用户可以留空本地目录并使用通用地域分流。下面是一条本地规则示例。

```json
{"rules":[{"type":"domain_suffix","value":"example.test","outbound":"DIRECT"}]}
```

Windows 启动时读取 `%APPDATA%\SIA\rules.local.json`。使用独立配置目录启动时，将规则文件放在该目录中。

本地已有规则导出时，使用 `python build/import-rules.py rules-export.txt --output /path/outside/repo/rules.local.json` 生成本地文件。从内嵌个人规则的旧安装升级时，先把个人规则目录复制到新路径，再更新安装包。

### 运行日志

OpenWrt 和 Windows 默认显示「启停」。选择「运行」可看日常操作，选择「详细」可看连接记录。下滑后可继续浏览当前日志，回到顶部或点击「查看最新」恢复刷新。日志保留最近的有限记录，高频核心日志会限速。

## 构建

在 x86-64 Ubuntu 24.04 或同版本 WSL 的项目目录内运行 `bash build/rebuild.sh openwrt`，或在准备好工具和核心后运行 `bash build/package.sh openwrt`。构建使用 `.build/` 缓存、Go 模块校验和固定发行文件校验值。签名材料默认存放于 `~/.local/share/sia/signing`，可通过 `SIA_SIGNING_DIR` 指定本地签名目录。

准备好 Go、NSIS 和 Windows 核心资源后，运行 `bash build/package.sh windows`。运行 `python3 build/release.py --windows` 生成源码归档和 SHA-256 清单。

准备好 Android SDK、NDK 和核心资源后，运行 `bash build/android.sh`。运行 `bash build/verify-release.sh --android` 检查 APK，运行 `python3 build/release.py --android` 生成 SHA-256 清单和 `SIA-<version>-Android-versions.json`。GitHub Release 同时上传 APK 和对应的版本文件，供 Android 查询内核更新。

发布构建可分别运行 `bash build/verify-openwrt.sh` 和 `bash build/verify-release.sh`。前者使用 OpenWrt SDK 的 apk-tools 验签、检查架构并解包核对文件；后者检查 Android 签名和 ARM64 ELF、Debian 架构、Windows 安装器内容，并运行 Linux 双核心回环回归。

- `core/` Supervisor、订阅解析、规则转换与操作系统接入。
- `web/` 共用中文管理界面。
- `packaging/` Windows、Linux 和 LuCI 打包定义。
- `android/` Android 应用和 VPN 连接。
- [源码学习记录](docs/source-study.md) · [组件来源](THIRD-PARTY.md)
