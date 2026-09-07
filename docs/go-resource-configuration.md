# Go 资源配置与安装建议

`resources` 命令生成供核心和控制器共同读取的资源 YAML，并从同一份有效配置生成 Compose 资源覆盖文件。命令不打开博客数据库，不改既有配置，也不会启停服务。

先在部署主机上查看自动建议：

```sh
sedge resources generate
```

Linux 会取主机、当前 cgroup v2/v1 内存硬限、CPU quota 和 cpuset 的最小可见额度，并检查可见祖先组的限制。macOS 读取本机内存和逻辑 CPU 数。容器内运行时，建议受该容器额度限制；不会把宿主机总内存直接当作可分配资源。其他操作系统可手动选择预设。

有其他常驻服务时显式预留其资源：

```sh
sedge resources generate --reserve-memory 1GiB --reserve-cpus 1
```

`auto` 从能容纳的最高预设中选择；还会保留每个预设自带的主机内存余量。可见额度扣除声明的预留后仍不足以容纳最低预设时，命令失败，不降低处理质量或修改扫描策略。该判断是预算检查；具体内容规模是否能在该预算内构建，仍取决于实际工作量。

| 预设       |  实例内存 | 主机内存余量 | 核心／控制器 CPU | 任务 CPU 池 | 请求并发上限 |
| ---------- | --------: | -----------: | ---------------- | ----------: | -----------: |
| compact    |  1536 MiB |      512 MiB | 0.375／0.125     |         1.5 |           64 |
| standard   |  3072 MiB |     1024 MiB | 0.75／0.25       |           3 |          128 |
| balanced   |  6144 MiB |     2048 MiB | 0.75／0.25       |           3 |          256 |
| throughput | 12288 MiB |     4096 MiB | 0.75／0.25       |           7 |          512 |

`--reserve-memory` 叠加到输出的 `resources.hostReserve`；`--reserve-cpus` 用于自动选择和 `doctor` 的额度检查，记录在生成文件的安装建议注释中，不分配给博客容器。

## 保存并检查

所有输出默认写入标准输出。指定 `--output` 时只创建新文件，父目录必须已存在；已有文件和符号链接都不会被覆盖。

```sh
sedge resources generate --profile auto --output runtime.yaml
sedge resources check --source runtime.yaml
sedge resources doctor --source runtime.yaml
sedge resources compose --source runtime.yaml --output compose.resources.yml
```

生成的 YAML 展开全部有效默认值，固定为明确的 `profile`，并标注配置 `revision`。`check` 验证字段、单位、资源池和请求限额；`doctor` 还核对当前主机／cgroup 额度。若生成时声明了其他服务 CPU 预留，检查时使用相同值：

```sh
sedge resources doctor --source runtime.yaml --reserve-cpus 1
```

Compose 覆盖文件包含相同 `revision`，设置核心与控制器的内存硬限、CPU 硬限、Go 内存目标和有限资源环境变量。执行器共享池及每类任务限制仍由同一份 YAML 配置控制。将审核后的 `runtime.yaml` 保存到部署配置目录中的 `resources.yaml`，然后在已有部署文件之后合并覆盖文件：

```sh
docker compose -f compose.go.yml -f compose.resources.yml config
```

此命令仅展开并检查 Compose；启动、重建和部署按 [Go 容器部署说明](go-container-deployment.md) 操作。生成器不会改变镜像、挂载、网络许可、凭据或持久扫描策略。

## 手动预设与自定义限额

为另一台主机准备配置，或者需要人工决定预设时，可以显式选择：

```sh
sedge resources generate --profile standard --output runtime.yaml
```

手动模式验证配置内部一致性，不因运行生成器的本机资源大小否决目标预设。在目标主机运行 `doctor` 后再采用。可直接编辑审核副本中的字段，随后重新执行 `check` 与 `compose`；不要让核心和控制器读取不同副本。

核心请求和 CPU 限额示例：

```yaml
core:
  goMemoryTarget: 240MiB
  cpu: 0.75
  maxRequests: 128
  requestTimeout: 2m
  readHeaderTimeout: 10s
resources:
  controllerCpu: 0.25
```

`maxRequests` 是同时处理的请求数，范围为 1–65536。超出上限直接返回繁忙状态；请求超时通过上下文取消交给业务处理，不把流式上传或下载全部缓存在内存。`requestTimeout` 与 `readHeaderTimeout` 至少为 1ms，默认分别为 2 分钟和 10 秒。

有限环境覆盖保持“环境变量 > YAML > 预设”的顺序。包括 `SEDGE_CORE_CPU`、`SEDGE_CONTROLLER_CPU`、`SEDGE_CORE_MAX_REQUESTS`、`SEDGE_CORE_REQUEST_TIMEOUT`、`SEDGE_CORE_READ_HEADER_TIMEOUT`，以及原有内存和任务池变量。生成器会把最终值固定到输出中；修改资源环境覆盖后，应重新生成匹配的资源 YAML、Compose 覆盖和执行器配置引用。

如站点已启用病毒扫描，额外验证开启扫描时的任务容量：

```sh
sedge resources check --source runtime.yaml --check-scan
```

`--check-scan` 只校验资源可容纳扫描任务，不启用或关闭扫描。compact 默认任务池容纳不了完整的 2 GiB 扫描任务，此时检查失败；需要配置可容纳的本地资源或明确的远端扫描执行器。

## 运行中调整

控制器收到 `SIGHUP` 后，只允许更新执行器的 `maxConcurrent` 和 `idleTtl`。已有任务继续使用入队时固定的配置修订；降低并发只影响后续准入。控制器最多保留 128 个兼容资源修订，核心通过认证运行时描述核对兼容修订，历史媒体处理器继续使用其固定执行器摘要。

CPU／内存硬限、工作目录限额、线程数、连接池、镜像或挂载变更，需要重新生成对应部署配置并重启／重建相关进程。不要把这些变更伪装成仅并发或 idle TTL 的热更新。
