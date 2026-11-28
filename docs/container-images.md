# 容器镜像：从 CNB 制品库拉取部署

服务器只 `docker pull`，不在服务器上构建。镜像由 CNB 在每次推送到 `main` 时构建并推送到本仓库的 Docker 制品库，配置在 [`.cnb.yml`](../.cnb.yml) 的 `image-*` 流水线，实际命令在 [`tools/ci/build-image.sh`](../tools/ci/build-image.sh)。

在服务器上现构建的问题不是慢，而是**产物不可复现**：构建机器的 Node/Go/DejaVu 依赖不同，出来的镜像摘要就不同，而这条路线里执行器与主题运行时都按摘要冻结（见[Go 容器运行](go-container-deployment.md)）。所以镜像统一在这里产出。

## 有哪些镜像

| 制品名     | 来源                  | 用途                                                               |
| ---------- | --------------------- | ------------------------------------------------------------------ |
| `core`     | `Dockerfile.core`     | Go 核心：HTTP、管理 API、任务调度                                  |
| `runner`   | `Dockerfile.runner`   | 控制器：持有 docker socket，按模板起一次性执行器                   |
| `executor` | `Dockerfile.executor` | `render` / `build` 执行器（渲染与静态站点构建）                    |
| `media`    | `Dockerfile.media`    | 原生图片处理（libvips）与 `inspect`                                |
| `upload`   | `Dockerfile.upload`   | 上传执行器，经 Unix 桥接写工作盘                                   |
| `node`     | `Dockerfile`          | 兼容/回退用的 Node + tsx 核心，即[操作手册](operations.md)那条路线 |

前五个就是发行工作流构建的同一套五镜像，缺一个 `compose.go.yml` 都起不来；`node` 是另一条路线，两套核心不能同时写同一个数据库。

## 标签

| 标签         | 何时出现         | 用途                                             |
| ------------ | ---------------- | ------------------------------------------------ |
| `sha-<8 位>` | 每次 `main` 推送 | **部署用这个**，能精确对应提交                   |
| `latest`     | 每次 `main` 推送 | 最新一次构建的指针，滚动更新用                   |
| `<tag 名>`   | 推送 `v*` 标签时 | 人工发版的版本号，镜像内 `releaseVersion` 也是它 |

`latest` 只代表「最新构建」，不代表「最新通过检查」：镜像流水线与 `validate` 并行，两者互不等待。要按「这一版通过了全部检查」部署，就取 `sha-<8 位>`，并在构建历史里确认同一个 sha 的 `validate` 是绿的。

非 tag 构建烧进二进制的 `releaseVersion` 是 `development`、`commit` 是完整 SHA，不伪造成 semver。tag 构建会先剥掉前导 `v`（`v1.2.3` 记成 `1.2.3`）：执行器的 `--describe` 只接受 `development` 或 `X.Y.Z` / `X.Y.Z-rc.N`，带 `v` 会被判 `EXECUTOR_RELEASE_INVALID`；tag 名不是版本号时退回 `development` 并在构建日志里告警。这些镜像不是签名发行路径上的制品，在线更新接管只认签名发行，见[启用条件](online-update-guide.md)。

## 在服务器上拉取

```sh
# prepare-hosted.sh 以 root 运行，凭据必须落在 root 的 HOME 下，否则它拉镜像时仍是匿名
sudo docker login docker.cnb.cool -u <令牌所属账号> -p <访问令牌>
docker pull docker.cnb.cool/sorkai/sedgeblog/sedge-core:sha-1a2b3c4d
```

仓库是私有的，所以拉取也要令牌：在 CNB 的访问令牌页面建一个只勾**制品库读**的令牌给服务器用，不要复用带代码写权限的令牌。流水线里用的是平台注入的临时令牌（`cnb` + `CNB_TOKEN`），构建结束即销毁，与服务器这份无关。

**`docker login` 可能报 `unauthorized`，但凭据本身是对的。** CNB 的令牌端点在请求里没有 `scope` 时返回空响应体，而 `docker login` 的 `/v2/` 探测恰好不带 `scope`；`docker pull` 一定带，所以同一份令牌能拉取、不能登录。遇到这种情形直接写凭据文件，效果完全相同：

```sh
sudo install -d -m 700 /root/.docker
printf '{"auths":{"docker.cnb.cool":{"auth":"%s"}}}' \
  "$(printf '%s:%s' <令牌所属账号> <访问令牌> | base64 -w0)" | sudo tee /root/.docker/config.json >/dev/null
sudo chmod 600 /root/.docker/config.json
```


## 接到 Node 兼容路线上

`compose.yaml` 里 `image:` 写死为 `sedgeblog:local`。用 override 文件改指向，不要改原文件：

```yaml
# compose.images.yml —— 部署目录里自备，不入库
services:
  core:
    image: docker.cnb.cool/sorkai/sedgeblog/sedge-node:sha-1a2b3c4d
    pull_policy: always
```

```sh
docker compose -f compose.yaml -f compose.images.yml pull core
docker compose -f compose.yaml -f compose.images.yml up -d --no-build
```

`--no-build` 是必须的：服务定义里同时有 `build:`，漏掉就会就地重建成 `sedgeblog:local`，静默丢掉刚拉的镜像。

## 接到 Go 路线上

核心与控制器读环境变量，按 `compose.env` 覆盖即可，无需改 YAML。`SEDGE_ROOT` 是唯一必填的路径项，其余目录都从它派生：

```sh
SEDGE_ROOT=/opt/sedgeblog
SEDGE_CORE_IMAGE=docker.cnb.cool/sorkai/sedgeblog/sedge-core:sha-1a2b3c4d
SEDGE_RUNNER_IMAGE=docker.cnb.cool/sorkai/sedgeblog/sedge-runner:sha-1a2b3c4d
```

`$SEDGE_ROOT` 下的 `config`、`data`、`credentials`、`runner-state`、`runner-socket`、`bridges` 六个目录要先建好并交给 `1000:1000`，Docker 遇到不存在的绑定源会以 root 建空目录。`tools/deploy/prepare-hosted.sh` 会一次做完这件事，不必手写 `install -d`。

```sh
docker compose --env-file .local/deploy-go/compose.env -f compose.go.yml pull core controller
docker compose --env-file .local/deploy-go/compose.env -f compose.go.yml up -d --no-build
```

执行器（`executor` / `media` / `upload`）不写在这里：控制器按 `templates.json` 里的**镜像 ID** 起一次性容器。拉下来之后必须把标签换成本地 ID，否则「标签被覆盖」会连带改变已冻结任务的绑定：

```sh
docker pull docker.cnb.cool/sorkai/sedgeblog/sedge-media:sha-1a2b3c4d
docker image inspect --format '{{.Id}}' \
  docker.cnb.cool/sorkai/sedgeblog/sedge-media:sha-1a2b3c4d
# → sha256:...，填进 templates.json 的 media.image
```

`media` 还要顺手更新 `SEDGE_IMAGE_PROCESSOR_VERSION`，它由镜像自己报告，不能凭标签推断：

```sh
docker run --rm --network=none \
  docker.cnb.cool/sorkai/sedgeblog/sedge-media:sha-1a2b3c4d --version
```

其余字段（`executorDigest`、限额、任务模板）的填法见 [Go 容器运行](go-container-deployment.md) 与 `deploy/go/templates.example.json`，本页不重复。

上面这些手工步骤可以用脚本一次做完（在服务器上的仓库目录里执行）：

```sh
bash tools/deploy/pull-images.sh sha-1a2b3c4d
```

它拉取五个镜像，直接打印 `SEDGE_CORE_IMAGE` / `SEDGE_RUNNER_IMAGE`、三个执行器的 `sha256:` ID、`SEDGE_IMAGE_PROCESSOR_VERSION` 和 `sedge-executor --describe` 的 JSON。脚本只输出值，不改任何配置文件——写进哪份配置、什么时候切，仍由操作者决定。

## 用 1Panel 编排托管

服务器上不需要仓库源码、不需要构建工具，也不需要手抄配置：镜像全部来自 CNB，编排文件用 [`deploy/go/compose.hosted.yml`](../deploy/go/compose.hosted.yml)，私有配置由 `tools/deploy/prepare-hosted.sh` 从镜像自身推导。

`compose.hosted.yml` 是 `compose.go.yml` 删掉每个服务 `build:` 的部署版，另外把两个镜像变量从「有本地默认值」改成「缺失即报错」——否则漏配 `SEDGE_CORE_IMAGE` 时会退回去找服务器上并不存在的 `sedge-core:migration-v2`。除这两处外必须逐行一致，`tests/deploy-compose.test.ts` 守着这条约束；改了 `compose.go.yml` 要同步这个文件，只改一边会失败。

编排里只有 `core` 和 `controller`：三个执行器镜像由控制器按 `templates.json` 里的镜像 ID 自己起一次性容器，不写进编排。

### 四步

```sh
# 1. 拉镜像、推导配置、写 .env 与目录权限（需要 root，幂等）
sudo bash tools/deploy/prepare-hosted.sh --tag sha-<8 位> --origin https://admin.example.com

# 2. 面板「容器 → 编排 → 创建编排」：名称填 sedgeblog-go，
#    内容粘贴 /opt/sedgeblog/compose.hosted.yml，环境变量按上一步打印的内容填。

# 3. 启动之前先建号
docker compose --env-file /opt/sedgeblog/.env -f /opt/sedgeblog/compose.hosted.yml run --rm --no-deps -T core \
  setup --username=admin --password-file=/run/config/initial-password.txt

# 4. 启动编排后自检
sudo bash tools/deploy/verify-hosted.sh --root /opt/sedgeblog
```

第 3 步必须早于第 4 步，顺序不能反：`sedge serve` 在整个进程生命周期持 `blog.sqlite.core.lock`（`LOCK_EX`），核心起来之后任何 `sedge setup`——包括 `docker exec` 进 core 容器执行——都会被拒（`another core or CLI owns this database`）。用 `compose run` 而不是手搓 `docker run`，是因为它按服务定义继承环境变量与 `/data`、`/run/config` 挂载；`sedge setup` 之前会走 `config.Load`，漏掉 `SEDGE_AUTH_ORIGINS` 这类变量时报的是配置错误，不是缺参数，很难对上原因。`-T` 表示不申请 TTY：`compose run` 默认按终端自动判断，在面板的一次性任务、`cron` 或脚本里执行时会报 `the input device is not a TTY`，而 `setup` 不接受交互输入。`prepare-hosted.sh` 已把编排文件放到 `/opt/sedgeblog/compose.hosted.yml`，并生成 32 字符随机密码到 `config/initial-password.txt`（`0600`、`1000:1000`），建号成功后删掉。已有管理员时这一步报 `administrator already exists`，属预期。

第 1 步做的正是原先要手抄的那些：拉五个镜像、把三个执行器的 `sha256` ID 填进 `templates.json`、用 `--describe` 读主题运行时摘要、用 `--version` 读 libvips 版本、`resources generate` 出资源档并把 `mem_limit` 回填进 `.env`、`runner --check` 拿 `resourceRevision`、在 `$SEDGE_ROOT/data` 上 `instance init` 或 `instance inspect` 取 `instanceId`、生成九份配置、建目录设 `1000:1000`、算 `SEDGE_DOCKER_GID`。它对**已存在的文件一律不动**，所以重跑只补缺失项，不会冲掉在跑实例的配置。

`instanceId` 那条有个例外值得知道：实例已经在跑时，第 9 步会跳过读取。因为读它要用 `instance inspect`，而它和核心抢同一把写锁；`runner-tokens.json` 已经存在时 `instanceId` 也没有别的用途，所以「改 `.env` → 重跑 `prepare`」在运行中能正常完成，这正是升级流程依赖的行为。

人只需要给三件事：`--tag`、`--origin`、`--root`。字段清单与含义见 [`deploy/go/compose.env.example`](../deploy/go/compose.env.example)。

**不要**再跑[浏览器安装入口](browser-installation.md)：那套会生成自己的 `/opt/sedgeblog/compose.json` 并管理独立项目，两套不能指向同一个数据库或配置目录。

### 数据目录

四个命名卷已经改成 `SEDGE_ROOT` 下的绑定目录，理由有三条：面板备份不覆盖 Docker 卷，改成目录后常规文件备份就能覆盖；`prepare-hosted.sh` 需要预建数据库才能拿到 `instanceId`，命名卷在宿主上看不见；与安装工具生成的数据布局保持一致，两条路线的迁移方式因此相同。

| 路径                      | 内容                                     |
| ------------------------- | ---------------------------------------- |
| `$SEDGE_ROOT/config`      | 私有配置，只读挂进核心，控制器按文件单挂 |
| `$SEDGE_ROOT/data`        | 数据库与素材                             |
| `$SEDGE_ROOT/credentials` | 对象存储凭据                             |
| `$SEDGE_ROOT/runner-state` | 控制器状态与资源租约                    |
| `$SEDGE_ROOT/runner-socket` | 核心与控制器之间的 Unix socket          |
| `$SEDGE_ROOT/bridges`     | 上传执行器的写盘桥接，必须在 Docker data-root 之外 |
| `$SEDGE_ROOT/.env`        | 编排的环境变量，`0600`                   |
| `$SEDGE_ROOT/compose.hosted.yml` | 编排文件副本，面板粘贴与 `compose run` 建号都用它 |

目录要**先建好再启动**，顺序不能反：Docker 遇到不存在的绑定源会以 root 建空目录，之后容器以 `1000:1000` 读写会失败。`prepare-hosted.sh` 已按这个顺序建好，`verify-hosted.sh` 会检查属主。手建时注意 `install -d` 只把最后一级设成 `700`，`$SEDGE_ROOT` 本身要留 `755`——容器里的 UID 1000 靠这层才穿得进路径，把父目录改成 `700 root` 会让绑定挂载在启动时直接报权限不足。
- 面板上「重建」一类按钮对此无意义：文件里没有 `build:`，换镜像只能靠下面的拉取步骤。

### 配置目录里有什么

下面这些由 `prepare-hosted.sh` 生成，正常部署不需要手改：

| 文件                                                                                                | 内容                                                                        |
| --------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------- |
| `resources.yaml`                                                                                    | 资源档位；改档位要重跑 `resources generate` 并同步 `.env` 的三个内存变量    |
| `runner-tokens.json`                                                                                | `{ "instanceId": "本实例 token" }`，键必须与数据库 `ops_settings.instance_id` 一致 |
| `templates.json`                                                                                    | 五类执行器的镜像 **ID**（`sha256:...`）；标签会被覆盖，不能替代 ID          |
| `executors.json`、`core-token.txt`                                                                  | 控制器 socket、token 路径与每类执行器的摘要限额；`core-token.txt` 至少 32 字符 |
| `security-keyring.json`                                                                             | 两步验证密钥；缺失时核心仍启动，但 TOTP 登录返回 503                        |
| `targets.json`、`disk-slots.json`、`upload-policies.json`                                           | 未启用时分别是 `[]`、`[]`、`{}`。`disk-slots.json` 为空时 prepare 不注册 `upload` 执行器——上传执行器声明了 disk pool，注册了却没有可用槽位会让控制器启动即退出 |
| `initial-password.txt`                                                                              | 建号用的一次性密码（32 字符随机值）；`sedge setup` 成功后删除               |

`security-keyring.json` 以前没有任何工具能生成：手工路线上不自己拼一份 32 字节 base64，两步验证就会在运行期静默失败（`SECURITY_KEY_UNAVAILABLE` 返回 503，并不阻止启动，只在用户去开它时才暴露）。`prepare-hosted.sh` 现在生成它，`verify-hosted.sh` 会验证它能解码为 32 字节。

### 反向代理

核心只绑 `127.0.0.1:${SEDGE_PORT}`，用面板的「网站」建反向代理即可；不经反代不对外。

### 更新

```sh
sudo bash tools/deploy/prepare-hosted.sh --tag sha-<新 8 位> --origin <同一地址>
```

实例运行中可以重跑：核心持着数据库写锁，但 `runner-tokens.json` 已存在时脚本不再去读 `instanceId`，所以不会被「another core or CLI owns this database」挡住。

它拉新镜像并补上缺失的文件，但**不覆盖已存在的 `.env`**：两个镜像变量要手改，然后在面板里重启编排。执行器不同——`templates.json` 里三个镜像 ID 必须一起改并重启控制器（它只在启动时读这些文件），否则已冻结的任务仍按旧 ID 起容器。脚本发现模板里的 ID 与新拉取的镜像不一致时会打一条警告，但它不改文件。改完跑一次 `verify-hosted.sh`。

### 从命名卷迁移

如果这套实例早先用命名卷跑过（`docker volume ls | grep core_data`，名字通常是 `<项目名>_core_data`），新编排不会再挂它。顺序必须是这样，反过来会得到一个「能启动、但渲染和构建全 401」的实例：

1. 停容器，确认旧卷还在，用一次性容器把它整卷拷到宿主目录：`docker run --rm -v <旧卷名>:/from:ro -v /opt/sedgeblog/data:/to alpine cp -a /from/. /to/`，然后 `chown -R 1000:1000 /opt/sedgeblog/data`（否则 `prepare` 的 `instance inspect` 连读都读不到）。
2. 删掉 `/opt/sedgeblog/.env`（旧版只有 `SEDGE_GO_CONFIG_DIR`，没有 `SEDGE_ROOT`；`prepare` 不覆盖已存在的 `.env`，留着会直接报 `required variable SEDGE_ROOT is missing`）。
3. **现在**才跑 `prepare-hosted.sh`——它用拷来的**旧库**读 `instanceId`，`runner-tokens.json` 的键因此和旧库的 `ops_settings.instance_id` 对得上。
4. 建号（旧库已有管理员时跳过）→ 启动 → `verify-hosted.sh`。

反过来先跑 `prepare`（用新建的空库拿到一个新的 `instanceId`）再拷旧库，控制器会按 `X-Sedge-Instance` 把每一次执行器调用判成 401，而错误只在真正渲染或构建时出现。脚本在 `data/blog.sqlite.installation.json` 存在时会比对两边的 `instanceId`，对不上直接失败——但迁移过来的库通常没有这个标记文件，所以别指望它兜底。

拷贝时不要连 `-wal` / `-shm` 一起带到旧主库旁边：那次运行如果是异常结束的，残留日志会和旧主库混成不一致的状态。需要带走就把三个文件一起拷，且只在该库没有任何进程打开时进行。

### 与面板共管同一个 Docker 时的纪律

三条必须记住，其余大多无害：

- **镜像清理只清「悬空镜像」那档。** 三个执行器镜像平时没有容器持有，被「清理所有未使用镜像」扫掉之后 `templates.json` 里的 ID 就失效，渲染与构建全部报错。`verify-hosted.sh` 会检查这三个 ID 是否还在本地。
- **`sedge-v2-*` / `sedge-warm-*` 是在跑的任务。** 这是控制器起的一次性执行器，别在面板里停止或删除它们；「清理已停止容器」一般无害。
- **备份覆盖 `$SEDGE_ROOT` 整个目录。** 数据现在是绑定目录，常规文件备份即可覆盖；要一致快照仍用[操作手册](operations.md)里的 `tools/manage.ts backup`。

另外两条不算纪律、但容易被当成故障：**仓库凭据两套**（面板「镜像」页用面板自己存的仓库配置，命令行 `docker login` 写的是 `/root/.docker/config.json`；面板编排启动时走 CLI，登录过就能拉）；**在线更新不接管手工编排的实例**（签名发行接管只认安装工具生成的实例，见[启用条件](online-update-guide.md)）。

## 已知限制

- **单架构**。镜像在构建节点上原生构建，探针与产物日志会打出 `architecture: linux/amd64` 或 `linux/arm64`。服务器架构不同就得换一台同架构的构建节点，或改成 buildx 多架构构建——目前没做，不要假设能跨架构拉。
- **没有启动冒烟**。CNB 的 `docker` 服务是 rootless 边车，发布端口在任务容器里不可达（[依据](evidence/cnb-ci-2026-10-29.md)），镜像流水线只证明「构建并推送成功」。启动与 HTTP 验收仍在服务器或本机做（`node tools/docker-smoke.mjs`、`npm run test:go:stack`）。
- **没有构建缓存，而且在这个环境里做不成。** 2026-11-28 试过两条路，都撞在平台上：
  - 默认 buildx 用的是 docker 驱动的内嵌 buildkit：它不支持 cache export（日志是 `skipping cache export for empty result`），而 `--push` 会在取令牌时 TLS 失败（`x509: certificate signed by unknown authority`）。dockerd 装了制品库的证书，buildkit 有自己独立的信任链，不读 dockerd 那份。
  - 自建 `moby/buildkit:rootless` 容器再用 `--driver remote` 连它：容器能起来，但 rootlesskit 建 UID/GID 映射时被拒（`newuidmap: Could not set caps`）——构建本身已经跑在一个 rootless user namespace 里，嵌套的第二层起不来。改加 `--privileged` 更差，rootless docker 的 runc 直接拒绝创建容器。

  结论：要么等 CNB 在 docker 服务里给出带制品库 CA 的 builder，要么换一台有真实 docker socket 的构建机。在那之前镜像就是冷构建，靠 apt 与 npm 走同区域镜像把单次成本压住（见 [CI 状态](ci-cnb-status.md) 的镜像源一节）。别再从脚本侧重试这条路，`newuidmap` 这条不是配置能绕过的。
- **`latest` 会跟着失败的提交前移**。见上文「标签」一节；部署请钉 `sha-<8 位>`。
