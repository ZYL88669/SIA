# PassWall 2 与 OpenClash 源码学习记录

SIA 使用自己的中文界面、订阅解析和跨平台服务。可以在控制台导入订阅、选核心和启动连接。

## PassWall 2

已取得提交 07d5968bea8a984a79bb744b8d1540ce3bfafbc1。源码内的订阅层负责识别节点协议、按节点类型归一化，再更新 UCI。防火墙脚本单独处理来源设备、IPv4 和 IPv6、端口及转发链。SIA 采用订阅解析与规则生成分开的结构，为两个核心分别生成配置。路由器接入采用按 LAN 设备启用，并在停止服务时删除 SIA 自己的 nftables 表。[订阅源码](https://github.com/Openwrt-Passwall/openwrt-passwall2/blob/07d5968bea8a984a79bb744b8d1540ce3bfafbc1/luci-app-passwall2/root/usr/share/passwall2/subscribe.lua) · [防火墙源码](https://github.com/Openwrt-Passwall/openwrt-passwall2/blob/07d5968bea8a984a79bb744b8d1540ce3bfafbc1/luci-app-passwall2/root/usr/share/passwall2/nftables.sh)

## OpenClash

已取得提交 e553e82e01c697aefbe1555261a503f425e00ccd。启动脚本管理核心入口和配置，配置处理脚本在运行前准备 Clash 配置，LuCI 提供操作入口。SIA 的管理服务读取并校验候选配置，然后切换核心进程。LuCI 提供登录、ACL 和面板入口。Windows、Linux 和 Android 使用相同的界面资源。[启动脚本](https://github.com/vernesong/OpenClash/blob/e553e82e01c697aefbe1555261a503f425e00ccd/luci-app-openclash/root/etc/init.d/openclash) · [配置脚本](https://github.com/vernesong/OpenClash/blob/e553e82e01c697aefbe1555261a503f425e00ccd/luci-app-openclash/root/usr/share/openclash/yml_change.sh)

## 规则数据

导入工具把域名、关键词和 CIDR 规则按原顺序转换为由设备读取的本地文档。地域兜底由固定版本 MetaCubeX 数据分别编译为 Mihomo MRS 与 sing-box 二进制规则集。
