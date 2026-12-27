# TP-819-v2 P033 验收记录

| 阶段 | 状态 | 证据 |
|---|---|---|
| 代码/配置/使用说明/候选安装 | 完成 | 本仓源、README、manifest/catalog example、profile examples |
| 本地模拟 | 通过 | 7 Go tests，包括实际 SDK HTTP 路由、fake platform SDK POST reconcile、实际 loopback mosquitto |
| isolate official v1.4.10 平台 | 待验 | 尚未复现真实 install/enable、tenant 绑定/读回/ACL |
| OpenEMS/FENECON 真机 | 待验 | 合成 fixtures 不是设备实抓包 |
| registry / 资源中心 | 未发布 | 镜像/清单为候选，无提交 ID，无审批、无虚构 digest |

## 模拟验收内容

- 四种 profile 四次独立模拟，所有六个字段及 Wh→kWh，真实零、负方向保留；空值、单位不符、未知 address、SOC 超范围、HTTP 503/429 整轮失败，恢复后正常。
- SDK 路由健康和表单、发现分页、读写命令拒绝；外部 device_number 保持原始非平台 svc-...；防止 protocol_config 覆盖租户凭据。
- mock 管理 API 确认 SDK v1.1.0 使用 Bearer 身份 + POST /api/v1/plugin/service/access/list，创建/更新/解绑；generation 保护，MQTT token 轮换、故障状态、恢复。
- HTTP 网络 allowlist 拒绝未允许地址、0/0、link-local、URI 密钥、redirect，缓存及 Retry-After，密码轮换不改变外部设备号。
- mosquitto 只在随机 loopback 端口，实际订阅校验 QoS1 遥测 `pv_power:0`、observed_at 与 status=1。不接触任何生产平台或设备。

## 真平台验收门槛（不得标为已通过）

官方 1.4.10 原 Agent，固定版本/签名、镜像 ID/架构/非 root、1024+ broker ACL 边界；在独立 CI/lab 模拟服务运行上述六个通道；分别创建 grid, pv, battery, all 接入点及绑定 Thing Model；在真实 tenant API 校验 discovery is_bind、current/history 的每个正确字段、online、unbind 后 is_bind=false。另测凭据隔离、错误恢复。禁止用 mock status/health 冒充平台验收。不做生产接入、正式市场提交或写控制。
