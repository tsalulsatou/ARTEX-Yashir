# 代理模块：mihomo + Tor（已实现）

面板内置 mihomo 与 Tor，支持 Clash 订阅导入、四种链路拓扑、mihomo 多跳，取代系统设置里的"全局代理"，
同时保留手动填地址。

---

## 1. 一句话结构

模块在面板宿主上拉起 mihomo / Tor 子进程，最后只对外暴露**一个**本地代理地址，写进原有的
`global_proxy` 设置。下游全部零改动 —— 它们只认这个字符串。

```
                    ┌──────────── panel ────────────┐
  MITM 上游 ────────┤                               │
  WebFetch ─────────┤  global_proxy = socks5://…    │
  浏览器 MCP ───────┤         │                     │
  custom HTTP ──────┤         ▼                     │
                    │   mihomo  ◄── 订阅 / relay     │
                    │      │                        │
                    │      ▼                        │
                    │    tor                        │
                    └──────┬────────────────────────┘
                           │  host.docker.internal:7890
                    ┌──────▼────────┐
  沙箱 bash ────────┤ egress proxy  │── 策略检查（scope + pin）──► 目标
                    └───────────────┘
```

沙箱那条是这次补上的：`ExecRequest.UpstreamProxy` → runner → 容器内
`ARTEX_EGRESS_UPSTREAM` → egress proxy 用 SOCKS5/HTTP CONNECT 出站。**策略仍然先跑**：
先解析、先按 scope 校验、先 pin 住地址，然后才把 `IP:port` 交给上游，所以 pin 不会被上游绕过。

## 2. 四种拓扑

| 模式 | 拓扑 | 入口 | 实现 |
| --- | --- | --- | --- |
| `off` | 直连 | — | 停引擎；若 `global_proxy` 指向自己的端口则清空 |
| `manual` | 用户自填 | — | 原样保留，模块不碰 |
| `mihomo` | client → mihomo → 目标 | 7890 | 订阅节点，`selector` 或首节点 |
| `tor` | client → tor → 目标 | 9050 | 全流量进 Tor |
| `mihomo_tor` | client → arti → (Tor 电路经 mihomo 节点链) → Tor → 目标 | 9050 | arti 的 `channel.outbound_proxy` 指向 mihomo，节点链在 Tor 之下；**链路生效** |
| `tor_mihomo` | client → mihomo → arti → 节点 → 目标 | 7890 | arti 是 mihomo 的第一跳，节点链接在它后面（可多跳） |

多跳（mihomo 内）：`type: relay` 组，`proxies: [A, B, C]`，按顺序穿。上限 4 跳。
`mihomo_tor` 时 relay 的最后一跳就是那个合成的 tor 节点，所以"mihomo → 节点A → tor"也成立。

## 3. 引擎：源码接入，不是二进制

两个引擎都是**编译进面板的库**，没有任何外部二进制、没有解压步骤、没有子进程。

| 引擎 | 来源 | 接入方式 |
| --- | --- | --- |
| mihomo | `github.com/metacubex/mihomo` v1.19.34 | Go 模块直接 import：`config.UnmarshalRawConfig` → `config.ParseRawConfig` → `executor.ApplyConfig`；`executor.Shutdown()` 关闭 |
| Tor | `arti-client` 0.49 + `tor-rtcompat`（async-std） | `proxymod/artishim/` 的 Rust cdylib，cgo 调用；导出 `artex_arti_start(port, state_dir, outbound)` |

arti shim 自带一个最小 SOCKS5 服务（CONNECT，无认证），所以面板其余部分把它当普通
SOCKS 端点，拓扑代码不需要知道 Tor 是进程内的。

### 构建

```
cd proxymod/artishim && cargo build --release   # 产出 libartex_arti.so
go build ./...
```

`arti.go` 的 cgo 链接同时带 `$ORIGIN` 和构建目录两个 rpath：部署时把
`libartex_arti.so` 放在二进制旁边即可，`go test` 直接跑也不用设 `LD_LIBRARY_PATH`。

需要 `libsqlite3-dev`（arti 的目录缓存）与 `pkg-config`。

### 对 arti 的补丁

`proxymod/artishim/third_party/` 是 `arti-client` 与 `tor-chanmgr` 的 0.49.0 源码副本，
各改一处，用 `[patch.crates-io]` 挂进来：

- `tor-chanmgr`：`ChannelConfig::set_outbound_proxy`（上游字段是 `pub(crate)`，只能读不能写）
- `arti-client`：`TorClientConfig::set_channel_outbound_proxy_url`

原因见 `third_party/README.md`：上游只能表达"我的隧道走 Tor"，表达不了"Tor 走我的隧道"，
而后者正是 `mihomo_tor` 需要的。

## 5. 订阅

- `POST /api/proxy/subscription/fetch`：直连拉取（不走模块自己，避免自环），上限 8MB，解析 Clash YAML。
- 接受三种形态：完整 config、裸 `proxies:` 列表、以及 `proxy-providers`（provider 名会上报，不展开）。
- 缓存到 `<data>/proxy/subscription.yaml`；解析失败保留上一份。
- 生成配置时**重写 rules**：订阅自带的 `DIRECT` 规则不会绕过代理，只留 `MATCH,ARTEX-OUT`。
- 节点对象原样保留 —— `ws-opts`、`reality-opts` 这类本包没建模的字段不会丢。

## 6. 设置与存储

| key | 含义 |
| --- | --- |
| `proxy_module` | JSON：mode / 端口 / chain / selector / 二进制路径 |
| `proxy_subscription` | 订阅 URL，**封存**（加入 `secretSettingKeys`，AAD `settings.proxy_subscription`） |
| `proxy_module_bind` | `loopback`（默认）/ `any`；`ARTEX_PROXY_MODULE_BIND` 是部署默认 |
| `proxy_module_advertise` | 任务容器看到的模块主机名，默认 `host.docker.internal` |
| `global_proxy` | 不变：模块把入口地址写进去，manual 模式由用户写 |

`proxy_module_bind=any` 是容器化部署必需的：容器内监听 0.0.0.0，宿主只发布到
`127.0.0.1:7890/9050`，外面仍拿不到。

## 7. API

```
GET    /api/proxy                     状态 + 拓扑 + 订阅摘要（URL 掩码）
PUT    /api/proxy                     保存并 apply
POST   /api/proxy/apply               按已存配置 reconcile
POST   /api/proxy/stop                停引擎（不动 manual 地址）
POST   /api/proxy/subscription/fetch  拉取解析并缓存
```

## 8. 前端

`/system/proxy`（侧边栏"系统"组，图标 Network）：
拓扑下拉 + 端口 + 保存/应用/停止/测试；订阅地址 + 导入；节点按钮列表（点击顺序 = 跳数顺序，
再点取消）；两个进程的状态卡（灯、端口、PID、日志尾）。

## 9. 验证

- `go build ./...`、`go vet ./...` 干净。
- 干净库上 `go test ./...` 全绿（server / sandbox / proxymod / agent / db …）。
- `proxymod` 有实测用例：真起 mihomo、真起 tor、切换拓扑会停掉不用的引擎、停止后端口释放。
- `tsc --noEmit`、`biome check`、`check-i18n`（34 个新键 × 5 语言）通过。

## 10. 已知边界

- **Kubernetes 后端**的上游来自 runner 自己的 `ARTEX_EGRESS_UPSTREAM` 环境变量，不走 per-exec
  传递（Docker 才按任务传）。
- **`proxy_module_bind=any` 的副作用**：容器网络里的其它容器也能用这个代理。宿主只发布到
  loopback，所以外部网络进不来。
- **订阅拉取不走模块**：第一次导入时代理可能还没起来，这是有意的。
- **Tor 的 `Socks5Proxy` 不支持认证**：所以 tor_mihomo 依赖本地 mihomo 监听无认证。