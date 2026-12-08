# SIA 第三方组件

SIA 将网络核心作为独立进程运行，通过配置文件与本地控制接口交互。订阅解析、统一规则格式和界面由本工程实现。

| 组件 | 版本 | 许可证与源码 |
| --- | --- | --- |
| Mihomo | v1.19.34 | GPL-3.0，使用官方发布二进制。[对应源码](https://github.com/MetaCubeX/mihomo/tree/v1.19.34) |
| sing-box | v1.14.8 | GPL-3.0。Windows、Linux、OpenWrt 使用官方发布文件。Android 使用同一版本源码构建。[对应源码](https://github.com/SagerNet/sing-box/tree/v1.14.8) |
| HEV Socks5 Tunnel | 2.20.0 | MIT，仅 Android 使用。[固定源码](https://github.com/heiher/hev-socks5-tunnel/tree/75dbc1e9ace6c70d3d1b94df7c283efe1de7effc) |
| yaml.v3 | v3.0.1 | MIT/Apache-2.0。用于订阅解析与配置生成。[源码](https://github.com/go-yaml/yaml/tree/v3.0.1) |
| golang.org/x/sys | v0.37.0 | BSD-3-Clause。Windows 使用。[源码](https://go.googlesource.com/sys/+/refs/tags/v0.37.0) |
| MetaCubeX 规则数据 | c553b50afc57bf5f5acac6d4ac5005bd01d8f506 | SIA 地域兜底规则的固定数据源。[仓库及数据来源](https://github.com/MetaCubeX/meta-rules-dat/tree/c553b50afc57bf5f5acac6d4ac5005bd01d8f506) |
| V2Fly Domain List Community | 9841dd80a8f23c0281e7c8f1d568037694b3b40c | MIT。内置目录中的 144 条补充规则选自该快照，筛选了域名并转换为 SIA 分流格式。[源规则库](https://github.com/v2fly/domain-list-community/tree/9841dd80a8f23c0281e7c8f1d568037694b3b40c) · [许可证](packaging/licenses/domain-list-community.txt) |

发布的引擎文件校验值在 build/assets.json。相应源码、Android 构建脚本和 HEV 子模块在工程及发布目录所附源代码包。Windows 的 libcronet.dll 随官方 sing-box Windows 压缩包提供，SIA 的订阅解析器未启用 NaiveProxy。
