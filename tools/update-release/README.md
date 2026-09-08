# 更新制品与镜像工具

这些命令供发行维护者与隔离测试使用。下载客户端不需要在安装时编译源码，也不需要访问在线验签服务。

## 导出本机镜像

先构建带目标版本与确切提交的五类镜像，再导出固定字节。工具不会拉取或推送镜像。

```sh
python3 tools/update-release/export_images.py \
  --image core=sedgeblog-core:online-update-review \
  --image runner=sedgeblog-runner:online-update-review \
  --image executor=sedgeblog-executor:online-update-review \
  --image media=sedgeblog-media:online-update-review \
  --image upload=sedgeblog-upload:online-update-review \
  --output .local/update-fixture/images --inspect-runtime
```

`images.json` 保留本地 Docker image ID 和各平台的 OCI index、manifest、config 映射。`--inspect-runtime` 在禁网只读容器内读取 executor、media 与 upload 的 `--describe`。数据库 schema 与指纹另用目标 core 的 `update-inspect --db` 检查实际隔离数据库。

每个 role 目录是 OCI layout。若分别在两种架构的宿主构建，可合并且保留 config/layer 原字节：

```sh
python3 tools/update-release/merge_layouts.py \
  --input .local/amd64/images --input .local/arm64/images \
  --output .local/release/images
```

## 生成隔离测试源

测试源含临时私钥，只能用于本地隔离实例。生成器固定 publisher 为 `sedge-local-test`、repository ID 为 `1`、repository 为 `sedge-test/fixture`。不要把这套根写入生产安装包或发布目录。

准备完整 manifest。下面的占位内容必须替换为实际 `update-inspect`、执行器描述与本次测试的版本范围；不要将占位值作为兼容证据。

```json
{
  "schemaVersion": 1,
  "releaseId": "local-system-0.1.0-rc.1",
  "kind": "system",
  "version": "0.1.0-rc.1",
  "channel": "prerelease",
  "publisherId": "sedge-local-test",
  "repositoryId": "1",
  "changes": ["隔离实例更新测试"],
  "platforms": ["linux/arm64"],
  "fromVersions": ["0.1.0-rc.0"],
  "schemaMin": 12,
  "schemaMax": 12,
  "targetSchema": 12,
  "revoked": false,
  "migration": false,
  "minUpdaterVersion": "0.1.0",
  "artifacts": [],
  "images": [],
  "runtimeDigest": "REPLACE_WITH_OBSERVED_RUNTIME",
  "executorDigest": "REPLACE_WITH_OBSERVED_EXECUTOR",
  "databaseMigration": {
    "from": 12, "to": 12,
    "fromFingerprint": "REPLACE_WITH_64_HEX_SCHEMA_FINGERPRINT",
    "toFingerprint": "REPLACE_WITH_64_HEX_SCHEMA_FINGERPRINT"
  },
  "configurationMigration": {
    "from": 1, "to": 1,
    "fromFingerprint": "REPLACE_WITH_64_HEX_CONFIG_FINGERPRINT",
    "toFingerprint": "REPLACE_WITH_64_HEX_CONFIG_FINGERPRINT"
  },
  "rollbackVersions": ["0.1.0-rc.0"],
  "runtimeBindings": {
    "linux/arm64": {
      "protocolVersion": "2",
      "runtimeDigest": "REPLACE_WITH_OBSERVED_RUNTIME",
      "executorDigest": "REPLACE_WITH_OBSERVED_EXECUTOR",
      "themeSdkVersion": "REPLACE_WITH_OBSERVED_SDK"
    }
  },
  "requirements": {
    "minDockerVersion": "28.0.0", "minComposeVersion": "2.0.0",
    "memoryBytes": 2147483648, "diskBytes": 10737418240, "inodes": 10000
  }
}
```

`images` 由导出的摘要映射填入；资源要求按实际测试环境设定。多个版本用同一配置一次生成，旧版和目标版必须分别来自相应的内嵌版本：

```json
{
  "manifests": [
    {"manifestFile": "/absolute/test/baseline.json", "imagesDirectory": "/absolute/test/baseline-images"},
    {"manifestFile": "/absolute/test/target.json", "imagesDirectory": "/absolute/test/target-images"}
  ],
  "outputDirectory": "/absolute/test/signed-source"
}
```

```sh
python3 tools/update-release/release.py fixture .local/update-fixture/config.json
python3 tools/update-release/release.py verify .local/update-fixture/signed-source/feed .local/update-fixture/signed-source/test-trusted-root.json
```

输出中的 `feed/` 是 HTTPS 静态服务根。它包含 TUF 快照、按摘要寻址的附件与 `/v2/` 下的所有镜像对象。只有这个目录可交给测试静态服务；私钥目录和输入文件留在服务根外。

测试客户端已经信任这套根后，用 `previousFixtureDirectory` 追加新版本。配置只列新增 manifest，输出使用新的目录；生成器复用旧根与签名密钥，递增 TUF 元数据版本，并保留旧快照和制品。不要重新生成一套根来模拟同一发行源更新。

```json
{
  "previousFixtureDirectory": "/absolute/test/signed-source",
  "manifests": [
    {"manifestFile": "/absolute/test/rc2.json", "imagesDirectory": "/absolute/test/rc2-images"},
    {"manifestFile": "/absolute/test/theme.json", "artifactFile": "/absolute/test/theme.zip"}
  ],
  "outputDirectory": "/absolute/test/signed-source-next"
}
```

主题 manifest 仍需填写实际主题身份、兼容范围及主题包检查得到的 `packageDigest`；生成器对 `artifactFile` 的 ZIP 原始字节计算附件摘要并签名，不用 ZIP 文件摘要代替包内容摘要。主题条目不需要 `imagesDirectory`。

若先前隔离测试目录误收录了某个发行，可在增量配置添加 `"omitReleaseIds": ["错误的测试发行ID"]`。该选项只影响新快照目录，保留旧签名快照、根和制品，并在后续增量生成中继续保持排除。它不重置客户端高水位，也不允许重写已有的 kind/themeId/version；更正内容必须使用新的版本。此选项仅属于 fixture 工具，不是生产发行撤回或信任重置接口。

宿主构造测试 `updatefeed.Config` 时，`Root` 为独立读取的 `test-trusted-root.json`，`TrustDir` 为业务备份之外的专用目录，`PublisherID="sedge-local-test"`、`RepositoryID="1"`、`Repository="sedge-test/fixture"`、`Platform="linux/arm64"`。`Network.RootCAs` 使用仅包含该测试 TLS CA 的证书池，`Network.Rules` 按精确 HTTPS origin 登记 `CIDRs:["127.0.0.1/32"]`。不得通过跳过 TLS 验证启用本地测试。

profile 的形状如下，端口替换为测试 HTTPS 服务的实际端口，repository mapping 使用 `images.json` 中每个逻辑 repository 去掉 registry 主机后的精确路径：

```json
{
  "id": "local-fixture", "name": "本机隔离测试", "revision": 1,
  "mode": "sedge-static-v1", "publisherId": "sedge-local-test", "enabled": true,
  "metadata": [{"id": "local-metadata", "kind": "sedge-static-v1", "baseUrl": "https://127.0.0.1:9443"}],
  "artifacts": [{"id": "local-artifacts", "kind": "sedge-static-v1", "baseUrl": "https://127.0.0.1:9443"}],
  "images": [{
    "id": "local-images", "registryOrigin": "https://127.0.0.1:9443",
    "repositoryMappings": [
      {"logical": "ghcr.io/sorkai/sedgeblog-core", "physical": "sorkai/sedgeblog-core"},
      {"logical": "ghcr.io/sorkai/sedgeblog-runner", "physical": "sorkai/sedgeblog-runner"},
      {"logical": "ghcr.io/sorkai/sedgeblog-executor", "physical": "sorkai/sedgeblog-executor"},
      {"logical": "ghcr.io/sorkai/sedgeblog-media", "physical": "sorkai/sedgeblog-media"},
      {"logical": "ghcr.io/sorkai/sedgeblog-upload", "physical": "sorkai/sedgeblog-upload"}
    ]
  }],
  "policy": {"allowGithubFallback": false, "timeoutSeconds": 300, "maxDownloadBytes": 17179869184, "maxProbeBytes": 16777216}
}
```

## 维护者签名与目录晋级

`catalog` 接受预先核对的 root 文件、分离的 targets/system/theme/updater/snapshot/timestamp 私钥路径、制品验签策略、descriptor 文件清单与完整 OCI layouts。私钥使用 `0600` 的 PKCS8 PEM 文件。root 须启用 consistent snapshots，并已满足至少 2 个签名的阈值；此命令不会生成或替换生产根。

配置字段为 `rootFile`、`previousMetadata`、`policyFile`、`descriptorFiles`、`objectDirectory`、`imageDirectory`、`outputDirectory`、`snapshotId`、`version`、`keyFiles`。`imageDirectories` 可按 OCI index digest 为不同发行指定独立 layout，优先于 `imageDirectory/<role>`。objectDirectory 内使用原始 SHA256 文件名，descriptor 的 asset ID 应来自对应不可变发行。

```sh
python3 tools/update-release/release.py sign /path/release-manifest.json /private/artifact.pem /path/release-manifest.sig
python3 tools/update-release/release.py catalog /private/reviewed-catalog-job.json
python3 tools/update-release/release.py verify /path/prepared /path/independently-trusted-root.json
python3 tools/update-release/release.py mirror /path/prepared /path/mirror-root /path/independently-trusted-root.json
```

同步先按 TUF 根重新验签，复制并复验附件及完整 OCI 对象，最后原子替换 `index.json`。已有快照和根轮换文件保留，失败时不推进活动索引。将目的目录提供为 HTTPS 静态服务时，应配置所需读取权限与私有来源的访问控制。

手动 `Build online update candidate` 工作流要求确切提交、版本、渠道及仓库内的发行计划。计划引用独立升级/恢复/主题/两平台验收回执及其摘要，禁止根据版本号推断回退范围。工作流生成双架构候选、SBOM、宿主程序与固定 OCI 映射，主线提交不会触发发行。

宿主 updater 使用 `Dockerfile.updater` 单独构建。Linux amd64 与 arm64 各自在原生 runner 上使用锁定的 Go/Bookworm 镜像、CGO SQLite 和静态链接；不再使用 `CGO_ENABLED=0`。`netgo,osusergo,sqlite_omit_load_extension` 排除 glibc NSS 与动态 SQLite 扩展依赖。构建嵌入版本、提交及 updater 的比较版本，先检查导出 ELF 没有动态解释器/依赖，再运行该 binary 的 self-test，以及同编译配置下的真实 SQLite WAL 检查点测试；任何一步失败均不导出。

在相应架构的 Linux 宿主上可复验：

```sh
docker build --platform "linux/$RELEASE_ARCH" \
  --build-arg "SEDGE_RELEASE_VERSION=$RELEASE_VERSION" \
  --build-arg "SEDGE_RELEASE_COMMIT=$RELEASE_COMMIT" \
  -f Dockerfile.updater --output type=local,dest=.local/release .
python3 tools/update-release/check_updater.py \
  --binary ".local/release/sedge-updater-linux-$RELEASE_ARCH" \
  --arch "$RELEASE_ARCH" --version "$RELEASE_VERSION" \
  --commit "$RELEASE_COMMIT" --evidence-directory .local/release
```

提交身份写入 ELF 的 GNU build-id，版本由实际 binary 的 self-test 核对；不依赖可能被 `-trimpath` 省略的 linker 参数文本。`updater-sqlite-smoke-*.txt` 是 SQLite 检查点测试记录，`updater-build-*.txt` 保存编译设置；`updater-check-*.json` 将 ELF、身份和 smoke 结果关联到最终文件摘要。导出同时包含 Go 第三方许可清单。这些是构建证据，不能替代升级、恢复或两平台宿主验收，也不能用其他本机 binary 的测试代替此发行输出。


准备 GitHub 草稿、推送固定 OCI 字节和晋级是独立的维护者动作。先按计划完成本地验收，并用受保护凭据在维护者终端执行：

```sh
python3 tools/update-release/publish.py push-images --images /path/two-platform-layouts
python3 tools/update-release/publish.py prepare-draft --repo OWNER/REPO --version VERSION --commit COMMIT --assets /path/assets --notes /path/changes.md --output /path/asset-locators.json
```

草稿上传只增加缺失对象；已存在附件必须字节一致，不会覆盖。用返回的十进制 asset ID 填入清单，签清单后再上传，随后按上面的 `catalog` 命令签目录。根和 role 私钥由维护者另行管理，不进入 GitHub 附件或候选 artifact。

`Promote signed online update` 是另一次手动工作流，要求独立签好的 feed artifact、确切 source run、提交和发行计划，并检查 `online-update-publication` 环境确已配置 required reviewers。它先重验附件及所有 OCI 对象，再发布 Release；确认平台返回 immutable 后，才以一次 Git tree/commit 更新 `update-metadata` 分支。若平台不提供环境审批，可由维护者在独立审阅后本机运行同一 `publish.py promote` 命令。发布后未能确认 immutable 时保留发行记录并停止目录晋级，先核对平台状态，不覆盖原附件。
