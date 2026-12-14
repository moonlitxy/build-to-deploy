# 前端静态压缩包部署设计

日期：2026-12-14
状态：已实现

## 背景与目标

平台目前只支持 `jar`、`go`、`binary` 三类应用，产物都是单个可执行文件或 jar。前端项目通常产出 `dist` 目录，需要打包成压缩包后再传到服务器。

目标：新增应用类型 `web`，支持把 zip / tar.gz 压缩包上传到服务器，在构建目录下解压，再执行用户自己维护的 Dockerfile 构建镜像，沿用现有 K8s / Docker 部署、一致性确认与回滚流程。

非目标：

- 平台不生成 nginx Dockerfile，也不内置 nginx 配置；Dockerfile、nginx.conf、端口、Deployment 全部由用户维护。
- 不自动调整压缩包内部结构，原样解压。
- 不新增独立的解压阶段，解压并入现有 `sync`（准备构建上下文）阶段。

## 配置变更

`AppConfig` 新增字段：

| 字段 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `type` | string | `jar` | 新增合法值 `web` |
| `webDistDir` | string | `dist` | 解压目录名，相对于 `buildDir`；只允许单层目录名 |

配置示例：

```yaml
apps:
  - id: admin-web
    name: 管理后台前端
    type: web
    serverId: srv-1
    artifactDir: /data/artifacts/admin-web
    buildDir: /data/docker-build/admin-web
    image: registry.example.com/admin-web
    localArtifactPath: /Users/mac/work/admin-web/dist.zip   # 可选，网页未选择文件时使用
    webDistDir: dist                                        # 解压到 {{.BuildDir}}/dist
    # Dockerfile 由用户维护在 buildDir（或 BuildCmd 用 -f 指定）
```

规则：

- `webDistDir` 只允许 `[A-Za-z0-9._-]`，不能是 `.`、`..`，不能包含 `/`、空格或 shell 特殊字符。校验失败直接拒绝保存。
- 压缩包解压到 `{{.BuildDir}}/<webDistDir>`。用户 Dockerfile 对应写 `COPY <webDistDir> ...`。
- 压缩包来源复用现有两条：发布页分片上传（`UploadID`）优先；未选择文件时使用 `localArtifactPath`（按 `LocalProjectDir` 解析相对路径）。`localBuildCmd` 同样可用于先生成压缩包。
- 现有文件选择器与文件名白名单不变，压缩包文件名可以不同，但必须带 `.zip` / `.tar.gz` / `.tgz` 扩展名。

## 产物校验

`validateArtifact` 增加 `web` 分支，在本机完成三项校验：

| 扩展名 | 魔数 | 解压命令 |
| --- | --- | --- |
| `.zip` | `PK\x03\x04` | `unzip` |
| `.tar.gz` / `.tgz` | `\x1f\x8b` | `tar -xzf` |

1. 扩展名不区分大小写，必须是上表之一。
2. 文件魔数必须与扩展名一致，不匹配时中止并提示重命名，不做猜测。
3. 用 Go 标准库（`archive/zip`、`compress/gzip` + `archive/tar`）读取成员列表，拒绝绝对路径、含 `..` 路径分量的条目和空成员列表。校验在本机进行，不依赖远程 `grep` 等工具，也便于单元测试。

其它类型行为不变。

## 流水线变更

阶段顺序不变：`local_build → validate → upload → verify → sync → build → consistency → [push] → deploy → rollout`。

只有 `sync` 阶段按类型分支：

- 非 `web`：保持现状，把产物拷成 `app.jar` / `app`。
- `web`：对 `{{.BuildDir}}/<webDistDir>` 执行：
  1. 删除旧目录并重建：`rm -rf <distDir> && mkdir -p <distDir>`，只清理这个子目录，不碰 `BuildDir` 里的 Dockerfile。
  2. 按扩展名执行 `unzip -o -q <archive> -d <distDir>` 或 `tar -xzf <archive> -C <distDir> --no-same-owner --no-same-permissions`。压缩包成员已在 `validate` 阶段于本机校验过，上传后又经过 SHA256 核对，远程只负责解压。
  3. 日志打印清理目录、解压命令和结果，失败时保留明确错误。

远程路径全部由配置和固定子目录拼接，经 `config.ValidateApp` / `upload.ValidateFileName` 校验后用 `shellQuote` 拼入命令。

构建输入指纹对 `web` 类型通常无法计算（Dockerfile 在远程机、本地不存在），沿用现状跳过；产物 SHA256 比对、远端 `sha256sum` 校验、镜像摘要一致性确认、复用镜像与回滚逻辑均不变。

## 安全约束

- 解压目标固定为 `BuildDir` 下的单层目录，不能通过配置逃逸到其它路径。
- 压缩包成员在解压前于本机做路径白名单检查；远程解压命令只处理已校验并通过 SHA256 核对的同一个文件。
- 压缩包是用户上传的不可信内容，不执行包内任何脚本；只做解压和 Docker 构建。
- 远程机依赖 `unzip` / `tar`，缺失时命令返回非零并给出清晰错误，不做降级或模拟。

## 前端改动

- 应用编辑表单的类型下拉增加“前端静态包 (zip / tar.gz)”。
- 类型为 `web` 时显示“解压目录”输入框（`webDistDir`，默认 `dist`），并提示 Dockerfile 需 `COPY` 该目录。
- 发布页文件选择器 `accept` 增加 `.zip`、`.tar.gz`、`.tgz`；产物提示文案按类型调整。
- 本地编译产物路径占位符在 `web` 类型下提示填压缩包路径。
- 上传大小沿用 `maxUploadMB`（默认 2048MB），分片上传已支持大文件，无需改动。

## 错误处理

| 场景 | 行为 |
| --- | --- |
| 压缩包扩展名不支持或魔数不匹配 | `validate` 阶段失败，中文提示 |
| 压缩包包含绝对路径或 `..` | `validate` 阶段在本机中止，不写文件、不上传 |
| 远端 `unzip` / `tar` 不存在 | `sync` 阶段失败，提示安装或改用另一种格式 |
| `webDistDir` 不合法 | 保存应用配置时拒绝 |
| Dockerfile 不存在 / COPY 路径不对 | 构建阶段 `docker build` 报错，流水线失败 |

## 测试

- `config.ValidateApp`：接受 `web` 与合法 `webDistDir`；拒绝未知类型、非法目录名。
- `validateArtifact`：zip、tar.gz 通过；伪造扩展名、空文件、含绝对路径或 `..` 成员、空压缩包失败。
- `sync` 命令构造拆成可单测函数：断言清理目录、解压命令与 `shellQuote` 结果。
- 发布流程测试：用 fake runner 跑一个 `web` 类型发布，验证阶段顺序与解压命令下发。
- 覆盖率维持各内部包 80% 及以上。

## 兼容性

- 现有 `jar` / `go` / `binary` 应用行为不变。
- 新增类型白名单后，未知 `type` 会在保存时报错；空 `type` 保持原样，视为 jar 校验但不改变产物名（仍为 `app`）。
- 不修改现有 `localArtifactPath`、上传、构建、部署与回滚语义。
