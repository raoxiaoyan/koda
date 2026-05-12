# Assets 配置方案

状态：**草案，待 review**
负责人：@raoxiaoyan
最后更新：2026-05-12

> 本文示例统一锁定同一目标：**Kong Gateway Enterprise 3.9.1.0**。

## 目标

用一种一致的方式告诉 koda：`/kong` spec 树（helpers、fixtures、`bin/busted`）从哪里来。三种 source；其中 `local` 凭 `ref` / `path` 是否设置自动派生出四种语义；同时提供与 YAML 对称的单字符串 CLI 语法糖。

## 三个 source

| Source | 做什么 | 何时选 |
|---|---|---|
| `registry` | 从 Docker registry 拉 `kong/kong-test-assets:<version>` 并抽取 `/kong` | 想用 Kong 官方 blessed 镜像；离线或没有 GitHub 出口 |
| `pongo`（默认） | 下载 `Kong/kong-pongo` 仓库 tarball,使用其中 `kong-versions/<v>/kong/` | 插件作者默认选项,无需本地 Kong 源码 |
| `local` | 本地 Kong git 仓库（仅 OSS 会回退到 GitHub codeload）；行为由 `ref` / `path` 是否设置决定 | 在 kong-ee 自己 CI 里集成 koda；矩阵测试；实时编辑 spec helpers |

## `local` 行为矩阵

| `path` | `ref` | 模式 | koda 做什么 |
|---|---|---|---|
| 设了 | 设了 | **snapshot** | `cd <path> && git archive --format=tar -- <ref>` → selector → cache → bind-mount |
| 设了 | — | **live** | 对 `<path>` 跑 selector,把过滤后的内容在每次 `koda run` 时同步进 Docker 管理的 assets volume。不走 `git archive`,未提交改动会被带上。容器侧永远不直接看到 host bind-mount,因此 VM 后端的 Docker daemon(Colima)依旧能用。 |
| — | 设了 | **remote**（仅 OSS） | `GET codeload.github.com/Kong/kong/tar.gz/<ref>` → selector → cache → assets volume；**kong-ee 直接报错**,私仓不能 codeload |
| — | — | **auto** | 按 `gateway.edition` 自动探测对应的 sibling Kong checkout；找到则进入 `live` 模式 |

> **为什么走 assets volume,不走 host bind-mount?** 早期版本把 host 缓存直接 bind-mount 到 `/kong`,但这在 VM 后端的 Docker daemon(Colima、某些模式下的 Docker Desktop on macOS)上会断 ——VM 看不到宿主机的任意路径。当前运行时(见 `internal/runtime/environment.go:kongMounts`)统一通过 Docker API 往一个受控 volume 里灌内容,上面四种模式都共用这个 volume。"live" 的差别只是在每次 `koda run` 时用 worktree 刷新 volume,而不是用 `git archive` 的 tar 刷新。

`path` 自动探测优先级(由高到低),按 edition 分:

| Edition | 环境变量 | sibling 兜底 |
|---|---|---|
| `enterprise` | `KODA_KONG_EE_SOURCE_DIR` | `<project>/../kong-ee/.git` |
| `oss` | `KODA_KONG_SOURCE_DIR` | `<project>/../kong/.git` |

## 不带任何 flag 跑 `koda build` / `koda run` 时的自动探测

只敲 `koda build`（或 `koda run`）时,koda 仍要把每一个轴敲定。每个轴遵循同一条优先级链：

```
CLI flag  >  环境变量(适用时)  >  koda.yaml  >  内置默认 / 自动探测
```

### Assets 轴的默认行为

| `koda.yaml` 里 `assets.source` | `gateway.version` | 实际 source | 实际 ref | 实际 path |
|---|---|---|---|---|
| 未设 | 发布版本(如 `3.9.1.0`) | `pongo` | `master` | — |
| 未设 | `dev` 别名 | `local`(snapshot) | 镜像的 `org.opencontainers.image.revision` label | `KODA_KONG_SOURCE_DIR` → `../kong` |
| 未设 | `dev-ee` 别名 | `local`(snapshot) | 镜像的 `org.opencontainers.image.revision` label | `KODA_KONG_EE_SOURCE_DIR` → `../kong-ee` |
| `local`（显式） | 任意 | `local`,模式按上面的 ref/path 矩阵 | (按矩阵) | (按矩阵) |
| `registry` / `pongo`（显式） | 任意 | 按声明 | 按声明 | n/a |

> sibling kong-ee 自动探测只有在 `source: local` 已经生效后才会启动(用户显式声明或 dev 别名隐含)。只写 `gateway.version: "3.9.1.0"` 的最简 `koda.yaml` 永远走 `pongo`,即便 `../kong-ee` 恰好存在——避免"我以为在跑 pongo,实际上 koda 默默捞了个 stale 的本地 clone"这种坑。

### Walk-through 1：最简 `koda.yaml`,Kong Enterprise 3.9.1.0

**`koda.yaml`：**
```yaml
gateway:
  version: "3.9.1.0"
```

**CLI：**
```bash
koda build
# 或
koda run
```

**决策链：**
1. 项目目录:cwd。
2. 从 cwd 加载 `koda.yaml`。
3. `gateway.version` = `3.9.1.0`(来自 yaml)。
4. `gateway.edition`:yaml 里没写、CLI 也没传 → 按 4 段版本号推断 → `enterprise`。
5. `gateway.image`:未设 → 版本注册表解析为 `kong/kong-gateway:3.9.1.0`。
6. 测试镜像 tag:`koda-b1-ee:3.9.1.0`。
7. `assets.source`:没 flag、没 env、yaml 里没写、版本不是 dev 别名 → 默认 **`pongo`**。
8. `assets.ref`:未设 → 默认 **`master`**。
9. `assets.path`:`pongo` 不用。
10. cache 落到 `~/.cache/koda/assets/3.9.1.0/pongo/master/kong/`。
11. `koda build` 产出测试镜像;`koda run` 会把对应的 cache entry 同步进一个 Docker 管理的 assets volume,再把这个 volume 挂到 `/kong`。

### Walk-through 2:显式声明 `source: local`,sibling 有 kong-ee checkout

**目录布局：**
```
~/code/
├── kong-ee/                # 当前在 release/3.9.1.x
│   └── .git/
└── my-plugin/              # cwd
    └── koda.yaml
```

**`koda.yaml`：**
```yaml
gateway:
  version: "3.9.1.0"
assets:
  source: local
```

**CLI：**
```bash
koda build
```

**决策链：**
1. ……(1–6 步同上;edition = `enterprise`)。
2. `assets.source` = `local`(显式)。
3. `assets.ref` 未设、`assets.path` 未设 → 进入 `local` 的 **auto** 模式。
4. 探测 `KODA_KONG_EE_SOURCE_DIR`(未设) → 探测 sibling `../kong-ee/.git`(找到)。
5. 解析得到 `~/code/kong-ee` 作为实际 path。
6. 落入 **live** 模式:每次 `koda run` 时都会重新用 selector 评估 `~/code/kong-ee/`,当筛选后的树发生变化时刷新 Kong 容器挂载的 assets volume。不走 host bind-mount,因此 Colima 用户不受影响。

如果 env 和 sibling 都没有,koda 立刻报错:`set --assets-path or KODA_KONG_EE_SOURCE_DIR`。

### Walk-through 3:`dev-ee` 别名,其他什么都不写

**`koda.yaml`：**
```yaml
gateway:
  version: dev-ee
```

**CLI：**
```bash
koda build
```

**决策链：**
1. `gateway.edition` = `enterprise`(由 `dev-ee` 隐含)。
2. `gateway.image` 从版本注册表解析为 dev kong-ee 镜像。
3. `assets.source`:`dev-ee` 别名把默认从 `pongo` 改成 **`local`**——dev 流程在 pongo / registry 上没意义。
4. `assets.path`:探测 `KODA_KONG_EE_SOURCE_DIR` → sibling `../kong-ee/.git`。找不到则同 Walk-through 2 报错。
5. `assets.ref`:未设 → koda 读 dev 镜像的 `org.opencontainers.image.revision` label,**自动 pin** 到那个 commit SHA。
6. `ref` 和 `path` 都解析完成 → 进入 **snapshot** 模式,跑那个 pin 住的 SHA。

效果:spec assets 来自构建 kong-ee 时的精确 commit,helpers 和二进制保持锁步一致。

## 详细示例

### 示例 1 — `registry`

**场景**：内网 CI,没有 GitHub 出口;锁定 Kong Enterprise 3.9.1.0 的 blessed 预构建 assets 镜像。

**`koda.yaml`：**
```yaml
gateway:
  version: "3.9.1.0"
  edition: enterprise
assets:
  source: registry
```

**CLI：**
```bash
koda up --kong-version 3.9.1.0 --edition enterprise --assets registry
```

**koda 做了什么：**
1. `docker pull kong/kong-test-assets:3.9.1.0`
2. 创建一个 stopped 辅助容器,`docker cp <container>:/kong -` 把 `/kong` 抽成 tar 流。
3. 跑 selector,过滤 `spec/01-unit/`、`spec-ee/kong-api-tests/` 等。
4. 写入 host cache `~/.cache/koda/assets/3.9.1.0/registry/default/kong/`。

**容器内的结果**：Kong 官方 blessed 的 3.9.1.0 spec 树。

---

### 示例 2 — `pongo`（默认）

**场景**：插件作者在本地为 Kong Enterprise 3.9.1.0 开发 `my-plugin`,磁盘上没有 Kong checkout。

**目录布局：**
```
~/code/my-plugin/
├── koda.yaml
├── kong/plugins/my-plugin/
└── spec/01-smoke_spec.lua
```

**`koda.yaml`：**
```yaml
gateway:
  version: "3.9.1.0"
  edition: enterprise
```

**等价 CLI(显式形式)：**
```bash
koda up --kong-version 3.9.1.0 --edition enterprise --assets pongo@master
```

**koda 做了什么：**
1. `GET https://codeload.github.com/Kong/kong-pongo/tar.gz/master`
2. 在 tarball 里定位 `kong-pongo-master/kong-versions/3.9.1.0/kong/`。
3. Selector + cache 写到 `~/.cache/koda/assets/3.9.1.0/pongo/master/kong/`。

**容器内的结果**：由 kong-pongo `master` 分支精选的 3.9.1.0 spec 树。

---

### 示例 3a — `local` snapshot（path + ref）

**场景**：kong-ee 自己的 CI 在 `release/3.9.1.x` 分支上跑 kong-ee 仓库里的插件 spec;CI 只能测当前 commit 的已提交内容。

**目录布局(在 CI runner 上)：**
```
$GITHUB_WORKSPACE = /home/runner/work/kong-ee/kong-ee/
├── kong/                         # Kong Lua 源码
├── spec/
├── spec-ee/
├── plugins-ee/my-plugin/         # 测试目标
└── .git/
```

**CI workflow：**
```yaml
- uses: actions/checkout@v4
  with:
    ref: release/3.9.1.x
- run: |
    koda up --edition enterprise --kong-version 3.9.1.0 \
            --assets local@${{ github.sha }} \
            --assets-path "$GITHUB_WORKSPACE" \
            -C "$GITHUB_WORKSPACE/plugins-ee/my-plugin"
- run: koda run -C "$GITHUB_WORKSPACE/plugins-ee/my-plugin"
```

**koda 做了什么：**
1. `ref` 设了 + `path` 设了 → snapshot 模式。
2. `cd $GITHUB_WORKSPACE && git archive --format=tar -- <sha>` 流式输出 tar。
3. Selector 过滤掉 Kong 自己的集成测试、`.git/`、构建产物、`plugins-ee/` 等。
4. 缓存到 `~/.cache/koda/assets/3.9.1.0/local/<sha>/kong/`。

**容器内的结果**：3.9.1.0 commit 的纯快照——没有 dirty 改动,没有 `.git/`,没有构建产物。

---

### 示例 3b — `local` live(path 设了,ref 不设)

**场景**：插件作者在本地 kong-ee checkout 里改 `spec/helpers.lua`,希望每次保存后下一次针对 Kong Enterprise 3.9.1.0 的 `koda run` 都能看到改动。

**目录布局：**
```
~/code/
├── kong-ee/                      # 本地 kong-ee clone,当前在 release/3.9.1.x
│   ├── spec/helpers.lua          # ← 正在编辑
│   └── .git/
└── my-plugin/                    # cwd
    └── koda.yaml
```

**`koda.yaml`：**
```yaml
gateway:
  edition: enterprise
  version: "3.9.1.0"
assets:
  source: local
  path: ../kong-ee                # 也可以省略,由 sibling auto-detect 找到
```

**CLI：**
```bash
koda up --assets local --assets-path ../kong-ee
# 或最短形式,依赖 sibling auto-detect：
koda up --assets local
```

**koda 做了什么：**
1. `ref` 不设 + `path` 能解析 → live 模式。
2. 完全跳过 `git archive`;每次 `koda run` 时重新用 selector 评估 `~/code/kong-ee/`,并在筛选后的树发生变化时刷新 Docker 管理的 assets volume,容器在 `/kong` 上看到这个 volume。host bind-mount 被刻意避开,VM 后端的 Docker daemon(Colima)依旧可用。
3. Selector 决定哪些进 volume——`Makefile`、`bin/`、`spec/`、`spec-ee/` 保留;`docs/`、`.git/`、构建产物丢掉。host 端还有一道预检:`<path>` 看上去不像 Kong 布局就拒绝继续,避免静默错挂。

**容器内的结果**：容器看到 `~/code/kong-ee/` 经过滤后的视图。保存 `spec/helpers.lua` 后,下一次 `koda run` 会重新评估 worktree,并在需要时刷新 volume 再调 busted,所以改动会被带上,**无需重启 Kong 容器**。

---

### 示例 3c — `local` remote(kong-ee 快速失败)

**场景**：用户只传了 ref 就想驱动 Kong Enterprise 3.9.1.0,期望 koda 像 OSS 那样自动拉源码。

**`koda.yaml`：**
```yaml
gateway:
  edition: enterprise
  version: "3.9.1.0"
assets:
  source: local
  ref: release/3.9.1.x
```

**CLI：**
```bash
koda up --edition enterprise --kong-version 3.9.1.0 --assets local@release/3.9.1.x
```

**koda 做了什么：**
1. `ref` 设了 + `path` 不设 + `edition=enterprise` → remote 兜底**不被允许**。
2. kong-ee 是私仓;codeload 需要 koda 不处理的鉴权。
3. koda 立刻报错,提示如何修正：
   ```
   Error: kong-ee assets require a local checkout
          (set --assets-path or KODA_KONG_EE_SOURCE_DIR)
   ```

**修正办法**：补上 `--assets-path` 指向一个本地 kong-ee clone(见示例 3a)。

> 作为对照:对称的 OSS 场景(`edition: oss` + 只设 ref)**是可以成功的**,koda 会自动拉 `https://codeload.github.com/Kong/kong/tar.gz/<ref>`,因为 OSS 仓库公开。

---

### 示例 3d — `local` auto(path、ref 都不设)

**场景**：本地为 Kong Enterprise 3.9.1.0 做开发,按约定的 sibling 布局,除了 gateway 版本+edition 之外什么都不用声明。

**目录布局：**
```
~/code/
├── kong-ee/                      # auto-detect 目标
│   └── .git/
└── my-plugin/                    # cwd
    └── koda.yaml
```

**`koda.yaml`：**
```yaml
gateway:
  edition: enterprise
  version: "3.9.1.0"
assets:
  source: local
```

**CLI：**
```bash
koda up
```

**koda 做了什么：**
1. `ref` 不设 + `path` 不设 → auto 模式。
2. 解析 `KODA_KONG_EE_SOURCE_DIR`(未设) → 检查 sibling `../kong-ee/.git`(找到)。
3. 把解析出来的路径当成用户传了 `--assets-path` 一样,进入 live 模式(每次 run 时重新评估 worktree,并在需要时刷新 assets volume,机制见示例 3b)。

**容器内的结果**：`/kong` 始终反映最近一次 `koda run` 时 `~/code/kong-ee/` 的状态。

> **设计说明**：auto 模式总是选 `live`,从不进 `snapshot`。理由:如果用户没指定 ref,他们几乎一定想用当前的 worktree,而不是 HEAD 的合成快照。

---

## CLI 语法糖

主 flag：`--assets <source>[@<ref>]`

| 长形式 | 语法糖 |
|---|---|
| `--assets-source registry` | `--assets registry` |
| `--assets-source pongo` | `--assets pongo` |
| `--assets-source pongo --assets-ref master` | `--assets pongo@master` |
| `--assets-source local` | `--assets local` |
| `--assets-source local --assets-ref release/3.9.1.x` | `--assets local@release/3.9.1.x` |
| `--assets-source local --assets-path ../kong-ee` | `--assets local --assets-path ../kong-ee` |
| `--assets-source local --assets-ref X --assets-path Y` | `--assets local@X --assets-path Y` |

规则：
- `--assets` 和 `--assets-source` 互斥(同时传则解析报错)。
- `--assets-path` 永远是独立 flag——路径可能含 `@`、`:`(Windows 盘符)以及其他会让打包字符串变脆的字符。
- `--assets-ref` 保留独立设置能力;同时传 `--assets foo@x` 和 `--assets-ref y` 报错。

## `koda.yaml` cheatsheet(Kong Enterprise 3.9.1.0)

```yaml
# 1) 默认：只写 gateway 段
gateway:
  version: "3.9.1.0"
  edition: enterprise
# → pongo at master

# 2) 锁定 registry 镜像(离线 CI / blessed 构建)
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: registry

# 3) pongo 锁定到某个 kong-pongo tag
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: pongo
  ref: 3.9.1.0

# 4) local snapshot(CI 单 commit)
#    注意:目前 koda.yaml 不会展开环境变量(见待定问题 §1)。
#    CI 里把会变的值放到命令行上传:
#      koda up --assets local@$GITHUB_SHA --assets-path "$GITHUB_WORKSPACE"
#    下面字面量只是示意结构,实际请替换成真实值,或干脆省略改用 CLI flag。
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: local
  ref: a1b2c3d4e5f6
  path: /home/runner/work/kong-ee/kong-ee

# 5) local live(插件作者改 spec helpers)
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: local
  path: ../kong-ee   # 或省略,让 auto-detect 找到

# 6) local auto(sibling 布局)
gateway: { version: "3.9.1.0", edition: enterprise }
assets:
  source: local
```

## 待定问题

1. **`koda.yaml` 是否支持环境变量插值**——示例 3a 写了 `ref: ${SHA}`,但 loader 当前不做 env 展开。值得加吗?没有的话 CI 用户只能从命令行传 `--assets-ref`。
2. **`local` auto 找不到 sibling 时：硬失败 vs 静默回退。** 两种选项：
    - **硬失败**,提示 `set --assets-path or KODA_KONG_EE_SOURCE_DIR`。可预期;避免"我以为在测本地 kong-ee,结果跑的是 pongo"的脚下踩坑。
    - **静默回退到 `pongo`**。对刚 checkout 出来的用户更友好,但掩盖了配置错误。
    建议:**硬失败**。
3. **`live` 模式下的 resync 成本**。由于 live 模式和 snapshot / remote 一样走 Docker 管理的 assets volume,每次 `koda run` 都会重新评估过 selector 之后的 worktree,并在筛选后的树发生变化时刷新 volume。kong-ee 过完 selector 通常只剩几 MB,远小于 Kong 启动开销;但在很大的 worktree 或慢盘上,刷新成本可能开始可感。若真有压力,可以:
    - 对 selector 输出算 hash,内容没变就跳过 copy(便宜,可作为默认)。
    - 提供 opt-in 的 host bind-mount,给确信 Docker daemon 本地运行(比如原生 Linux)的用户;远程 / VM daemon 上自动 fallback 回 volume-sync。这个开关应该挂在 `runtime` 段,不挂在 `assets` 段。
