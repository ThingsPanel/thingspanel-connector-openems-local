# ThingsPanel OpenEMS / FENECON 本地 REST 采集插件

TP-819-v2 P033，免费只读。基于官方 Connector Kit `service-go`、SDK Go v1.1.0。每台站点依照 grid / pv / battery / all 四种预设，从固定的多个 OpenEMS REST channel 端点合并数值到一个 ThingsPanel 逻辑设备，保持一致的发现和绑定身份；不支持任意 URI、远程控制、写入、JSON-RPC。

**当前交付：代码完成、模拟测试通过；尚未跑真实 v1.4.10 平台验收、真机和正式发布。** 所有测试数据均为合成样本，不是现场设备记录。

## 部署前提及配置

- OpenEMS Edge 启用 REST ReadOnly Controller，REST 默认端口 8084；FENECON FEMS Read Access 标准供货含此接口，常用端口 80。站点所有者应确认启用并授权只读账号，实际固件/配置可能不同。插件不会设置设备、安装 FEMS App 或访问未授权设备。
- 插件使用单向 **GET** `/rest/channel/_sum/<固定通道>`，HTTP Basic 通过 Header 传输。不要在 URI 或仓库写密码。HTTPS 优先；若设备只提供本地 HTTP，需隔离且获授权的本地网络，禁止公网明文传输凭据。
- 托管模式必须由运维设置 `OPENEMS_ALLOWED_CIDRS` 精确目标地址 /32（或授权网段，不允许全网 /0）；禁用代理和跳转、标准 TLS 校验、DNS 解析地址全部检查后固定拨号，拒绝 link-local/multicast/unspecified。默认独立 demo 仅自环。此进程级允许名单不是租户隔离，在实际生产环境须为租户设隔离出口、回调和设备网段，禁止给不受信任租户通用共享出口。
- 真实 ThingsPanel 需受管实例标识、runtime 身份 token、后端 URL、内部 MQTT Broker。SDK 查询接入列表，使用每个设备获授权的 MQTT 用户凭据上报。SDK discovery GET 的 voucher 参数可能包含密码，限制路由只在平台内网可见且代理日志不得记录查询参数。
- 选择服务接入 `openems-local`，填写表单：
  - `base_url` 仅 origin，例如 `http://192.0.2.10:8084`，不填 /rest。
  - `site_id` 用户指定稳定站点 ID（1..64 安全字符，不改）；`profile` 从 grid/pv/battery/all 选择一个。不同 profile 对应不同逻辑设备。
  - `username` 默认为 x，`password` 必填，使用授权只读账号，不用默认密码访问他人设备。
  - `interval_seconds` 10..86400, 默认 30；`timeout_seconds` 1..30, 默认 8，为本轮所有通道共享总时间上限。
- 正常采样后发现一个设备。设备号 hash 根据 origin、账号名和站点+profile 稳定生成；密码轮换不变，配置/凭据不同的轮询缓存隔离。protocol_config 只含 `remote_id` 和 **原始** `device_number`，用于 v1.4.10 后端的 namespace 设备绑定匹配；不把平台生成的 svc-... 设备号当成外部号。

## 固定字段映射

| profile | _sum 通道 | 物模型遥测 key | 单位/处理 |
|---|---|---|---|
| grid | GridActivePower | grid_power | W，保留源符号 |
| grid | GridBuyActiveEnergy | grid_import_energy | Wh × 0.001 = kWh |
| pv | ProductionActivePower | pv_power | W |
| pv | ProductionActiveEnergy | pv_energy | Wh × 0.001 = kWh |
| battery | EssDischargePower | battery_power | W，保留源符号 |
| battery | EssSoc | battery_soc | %，0–100 |
| all | 上述 6 个通道 | 上述 6 个 key | 同上 |

按厂家与 evcc 固定版本的读取接口映射。电网/储能功率保留后端原始符号；现场正负方向须对照设备和实测功率确认，未自行反转。储能控制路径、watchdog、写入授权不在本任务范围；FENECON 写 App 须另外商业许可。每个 profile 必选字段缺失、null、不合法数值、单位不符、通道 ID 不符（若返回 address）、API 错误或总超时则整轮不产遥测、不把缺失转 0；正确零值保留。所有通道顺序采集，时间 `observed_at` 为本轮起始 UTC，并非设备统一硬件采样时间。各 profile 不保证跨设备硬件同时测量。

状态缓存按照配置+认证键、间隔和退避隔离；429/503 Retry-After、连续错误退避；新成功采样恢复。SDK 通知触发绑定对账，默认 60s 周期同步；绑定移除/更新/轮换结束旧会话，旧 generation 丢弃。认证拒绝清空绑定并停止对账。MQTT QoS1 发送 `devices/telemetry`、`devices/status/<平台 ID>`，1/0 在线/错误。

`examples/profile-*.json` 是插件内置预设字段说明，不重复计为独立设备模板，也不是未经验证的正式导入文档。

## 本地模拟

```bash
go test -v ./...
go test -race ./...
go vet ./...
go build ./...
# 终端 A: 只读本地合成 API
MOCK_LISTEN_ADDR=127.0.0.1:18081 go run ./cmd/mock-service
# 终端 B：无真正平台连接
CONNECTOR_SERVICE_IDENTIFIER=openems-local CONNECTOR_INSTANCE_ID=local-demo \
CONNECTOR_LISTEN_ADDR=127.0.0.1:19001 OPENEMS_ALLOWED_CIDRS=127.0.0.1/32 go run .
# 终端 C
curl -fsS http://127.0.0.1:19001/health
curl -fsS --get http://127.0.0.1:19001/api/v1/plugin/device/list \
   --data-urlencode "voucher@examples/site-all-voucher.json" \
   --data-urlencode "page=1" --data-urlencode "page_size=10"
```

依赖本地 loopback mosquitto 的 wire test 如缺少 mosquitto 会显式 Skip；本次实际执行通过。SDK HTTP、fake-platform reconcile 和 wire MQTT 不是实际平台验收。

## 安装与验收

`device-connector.yaml` 与 `plugin-catalog-entry.example.json` 是候选安装配置，镜像占位地址和 digest 不是正式发布。真实隔离环境使用官方签名 catalog、本地生成镜像 ID，运维设置目标 CIDR、受控 MQTT ACL。平台验收必须验证官方 v1.4.10 install -> enabled -> 发现 -> bind -> current/history -> online -> unbind，以及错误与恢复、认证和租户隔离。详见 [验收记录](docs/acceptance.md)。无物理 OpenEMS/FEMS 真机及固件验证，不能标为真机通过。

依赖与溯源见 [source-dedup](docs/source-dedup.md)。继承 P001 的 Apache-2.0 代码许可证和 notices 保留；新增 P033 第一方免费基础代码由权利人明确授予 Apache-2.0；SDK v1.1.0 精确版本许可由 SDK 权利人声明，已收录 PR #1 的 LICENSE_SCOPE 与原文许可证（PR 仍 open，未变更 tag），具体许可范围见 [LICENSE_SCOPE.md](LICENSE_SCOPE.md)，不推定第三方或收费功能的权利。

### 许可证及验收记录
第一方 Apache-2.0 授权见 [LICENSE_SCOPE.md](LICENSE_SCOPE.md)。此前官方 v1.4.10 Linux 合成设备平台验收：[52160318389](https://github.com/ThingsPanel/thingspanel-connector-openems-local/actions/runs/52160318389)，源提交 `222bf1ac6eb4edf2617c6b2b58847e7e88a753f5`；本次授权后镜像和平台需独立复核。物理设备和资源中心批准未完成。

## 1.0.1 stock compatibility test-only candidate
Approved 1.0.0 source 97e51f07e9a2faa925c9386fde22712e28110b6f; no functional Go source changes. Image runs UID:GID 65534:65534 for stock v1.4.10 archive metadata. Required operator-approved OPENEMS_ALLOWED_CIDRS has no fixed/default value; exact target network only, /0 rejected. Test branch only, no published marketplace listing, old image tag or production signing changed.
