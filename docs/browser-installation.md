# 浏览器安装与维护

在 Linux 服务器准备 Docker Engine、Docker Compose 插件、Python 3、Git、`util-linux` 和 `e2fsprogs`。最低资源档需要 2 GiB 可见内存和 2 个 CPU；构建镜像还需要额外磁盘空间。服务器上的其他服务也会占用这些资源，选择档位前请检查余量。

## 首次安装

先取得私有仓库的读取权限，拉取代码并进入仓库：

```sh
git clone git@github.com:Sorkai/SEdgeBlog.git
cd SEdgeBlog
```

默认通过 SSH 隧道访问，执行：

```sh
sudo python3 tools/install/install.py install /opt/sedgeblog
```

安装工具构建五种运行镜像，准备独立数据库、执行器和上传工作盘，然后启动安装页。`/opt/sedgeblog` 必须是新目录或本工具创建的同一实例目录。安装工具需要 root 来创建只用于上传的 1 GiB 文件系统、设置目录权限和连接 Docker；不会格式化服务器已有磁盘。所有部署文件和数据保存在这个目录中。

在自己的电脑建立隧道，保持终端连接：

```sh
ssh -L 3000:127.0.0.1:3000 用户名@服务器地址
```

浏览器打开 `http://localhost:3000/setup/`。在服务器终端读取一次性安装凭证，复制到页面：

```sh
sudo python3 -c 'import json; print(json.load(open("/opt/sedgeblog/console/setup-token.json"))["token"])'
```

按页面提示设置管理员和站点信息。安装凭证在建号成功后失效；首次安装期间若凭证过期，可在服务器显式重新签发：

```sh
sudo docker compose -f /opt/sedgeblog/compose.json \
  -f /opt/sedgeblog/compose.resources.yml exec core \
  sedge console-token --state-dir=/installation --purpose=setup
```

重新读取同一文件，使用新凭证继续。不要把安装凭证放在地址栏、聊天记录或公开日志中。

已有管理域名时，先配置 HTTPS 反向代理到 `127.0.0.1:3000`，安装时传入精确地址：

```sh
sudo python3 tools/install/install.py install /opt/sedgeblog \
  --origin https://admin.example.com --profile standard --enable-service
```

`--origin` 不带末尾斜杠。宿主端口默认只监听回环地址，使用 `--port 3100` 可以更换。`--enable-service` 另外安装并启用本实例的 systemd 服务，使重启后先恢复工作盘，再启动容器；不添加该选项时，需要在服务器重启后手工执行下面的 `start` 命令。

`--profile` 支持 `compact`、`standard`、`balanced`、`throughput`。安装时会检查可见资源，不足时停止；各档位预算见 [资源配置说明](go-resource-configuration.md)。首次页面沿用安装命令选择的档位，后续可以在维护页保存新的选择，再由宿主命令应用。

安装中断后，沿用原目录及原参数重跑命令。工具保留已构建镜像和已生成配置；遇到来源不明或内容冲突的文件时会停止，不会覆盖。命令报错时显示私有诊断文件的位置。

## 日常操作

安装成功后，日常写作入口为 `/admin/`，维护入口为 `/maintenance/`。静态前台未发布、后台页面资源缺失或业务进程启动失败时，可打开维护入口查看状态和处理配置。

存储位置可以在完整后台配置。默认没有授权任何云存储地址；随站存储可以先用于写作。启用 OSS、COS、S3 等远端存储时，除填写后台凭据外，还需在私有 `config/upload-policies.json` 中授权对应实例和精确目标主机，再重启控制器。填写方式见 [上传执行器说明](go-runner-uploads.md)。执行器会拒绝未授权的网络目标。

发布目标通过服务器的 `/opt/sedgeblog/config/targets.json` 配置，格式与项目身份核对步骤见 [静态发布与恢复](deployment.md)。将对应 `tokenEnv` 指定的密钥变量写入私有 `config/provider.env`，例如 `CLOUDFLARE_API_TOKEN` 或 `EDGEONE_PAGES_API_TOKEN`；这个文件仅注入核心容器。文件保持 `0600` 权限，编辑后重新执行 `start` 更新核心容器。后台使用已配置的目标发起发布，目前没有编辑目标身份的界面。

停止、启动或查看容器：

```sh
sudo python3 /opt/sedgeblog/manage.py stop /opt/sedgeblog
sudo python3 /opt/sedgeblog/manage.py start /opt/sedgeblog
sudo python3 /opt/sedgeblog/manage.py status /opt/sedgeblog
```

以后启用开机启动：

```sh
sudo python3 /opt/sedgeblog/manage.py enable-service /opt/sedgeblog
```

资源档位变化后，在维护页保存，再在服务器执行：

```sh
sudo python3 /opt/sedgeblog/manage.py apply-resources /opt/sedgeblog
```

该操作会短暂停止服务，同时更新核心、控制器和执行器的资源配置，并重新创建容器。旧部署配置自动保留在 `resource-backup-*` 目录；应用失败会恢复旧部署配置，页面保留待应用设置。数据库不随资源回退而恢复到旧版本。

正常维护使用管理员登录。无法通过正常登录恢复时，由服务器操作者签发短期恢复凭证：

```sh
sudo docker compose -f /opt/sedgeblog/compose.json \
  -f /opt/sedgeblog/compose.resources.yml exec core \
  sedge console-token --state-dir=/installation --purpose=recovery
```

根据命令提示读取私有凭证文件，再进入维护页。它用于恢复配置和业务进程，不会重建损坏的数据库或绕过数据库恢复检查。

## 启用系统与主题在线更新

首次建号后，按[系统与主题更新](online-update-guide.md)准备受信发行、宿主更新器及独立进度代理，再执行 `enable-updates`。源码构建的五类镜像不能直接当作某个已签名发行；接管时必须核对当前镜像身份。

启用后继续使用 `manage.py start/stop/status/apply-resources`：工具会读取当前活动世代并检查部署归属。不要再用本指南前面的固定 `compose.json` 命令启动旧世代。签发维护凭据或检查容器时，先在服务器读取当前路径和 Compose 项目名（仅显示部署位置，不读取凭据）：

```sh
sudo python3 - <<'PYCODE'
import json
from pathlib import Path
root = Path('/opt/sedgeblog')
active = json.loads((root / 'updates/active.json').read_text())
registration = json.loads((root / 'updates/registration.json').read_text())
print('project:', registration['project'])
print('compose:', active['compose'])
print('configDirectory:', active['configDirectory'])
PYCODE
```

将查到的值设置为 `SEDGE_COMPOSE_PROJECT` 和 `SEDGE_ACTIVE_COMPOSE`，再针对当前核心签发凭据：

```sh
sudo docker compose --project-name "$SEDGE_COMPOSE_PROJECT" \
  -f "$SEDGE_ACTIVE_COMPOSE" -f /opt/sedgeblog/compose.resources.yml \
  exec core sedge console-token --state-dir=/installation --purpose=recovery
```

更新后的 `targets.json`、`provider.env`、`upload-policies.json` 等应从查到的 `configDirectory` 定位，不假定仍在初装 `config/` 下。仅在没有更新事务时处理配置；不要改写 `active.json`、世代摘要或旧恢复目录。更新卡住时先按[更新恢复](online-update-guide.md)查询原操作。

## 迁移与排错

本入口只准备新的独立实例。已有 Node/Go 实例、生产文章和旧站地址应按备份恢复与迁移流程处理，不要把旧数据库直接放入新安装目录。

- **上传工作盘挂载失败**：停止本实例，检查 `upload.ext4`、`upload-slot/` 和诊断日志。工具不会清除挂载目录中的未知文件。安装在格式化中断时可能保留 `upload.ext4.new`，先核对文件归属和状态，再决定是否移走后重试。
- **控制器提示 socket 已存在**：先停止本实例并核对没有其他进程持有 socket，再按 [Go 容器运行说明](go-container-deployment.md) 处理遗留 socket；不要删除整个运行目录。
- **镜像或磁盘空间不足**：保留安装目录，修复容量后重跑。不要批量清理旧镜像；持久任务可能仍引用它们。
- **仅想查看将执行的操作**：在安装命令后加 `--plan`，该模式不写文件、不调用 Docker，也不检查当前服务器是否具备安装条件。

备份应覆盖数据库、素材、密钥及安装配置；活动数据库使用后台备份功能取得一致快照。服务器安装完成后，分别验证登录、图片上传、主题预览和发布；生产域名切换与旧站下线另行安排。
