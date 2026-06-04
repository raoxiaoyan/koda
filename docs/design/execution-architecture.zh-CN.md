# 命令解析与执行架构

状态：**草案，待评审**
负责人：@raoxiaoyan
最后更新：2026-06-02

## 目标

把 koda 重构成一条统一的决策流水线：

1. 只解析一次用户意图
2. 只推导一次资源决策
3. 命令执行阶段不再重新解释配置

这个设计用来替代当前 `cmd/koda`、`internal/runtime`、`internal/builder`、`koda doctor` 各自重复解释同一份配置的方式。

## 为什么现在要改

当前这轮重构虽然在局部上有进展，尤其是 assets detection，但整体上仍然有四个结构性问题：

1. 同一批输入在多个包里被重复解释
2. `runtime.Environment` 仍然承担了太多彼此无关的职责
3. `internal/cacert` 同时影响镜像身份和运行时行为，但现在却被挂成一个底层 runtime 选项
4. 文件拆分先于抽象稳定，导致 plugin server 这类半迁移面已经出现断裂

这份设计先收敛“决策边界”，然后才允许继续拆文件和拆包。

## 命名规则

不要默认给所有中间对象都加 `Plan` 后缀。

统一使用下面这套语义：

| 后缀 | 含义 | 示例 |
|---|---|---|
| `ResolvedConfig` | 完整合并后的用户输入；无副作用 | `ResolvedConfig` |
| `Resolution` | 某一条资源轴的决策结果 | `AssetsResolution`、`TrustResolution` |
| `Spec` | 交给执行器的冻结输入 | `ImageSpec`、`RuntimeSpec` |
| `ExecutionPlan` | 某个命令的步骤编排 | `RunExecutionPlan`、`BuildExecutionPlan` |

只有顶层命令编排对象才使用 `Plan`。

## 核心原则

1. 只解析一次。`resolve` 之后的任何包都不能再重新解释 flag、env、raw YAML。
2. 决策和副作用分离。`Resolution` 只放纯数据；执行器负责 I/O。
3. `internal/cacert` 只保留为基础能力包，不再负责编排。
4. `doctor` 必须展示和 `build` / `run` 完全一致的决策结果。
5. 优先引入窄执行器，而不是继续扩张一个大而全的 `Environment`。

## 目标流水线

```mermaid
flowchart LR
  CLI[CLI flags] --> R[Resolve]
  ENV[环境变量] --> R
  YAML[koda.yaml] --> R

  R --> RC[ResolvedConfig]
  RC --> AD[AssetsResolution]
  RC --> TD[TrustResolution]
  RC --> IS[ImageSpec]
  RC --> RS[RuntimeSpec]

  AD --> BP[BuildExecutionPlan]
  TD --> BP
  IS --> BP

  AD --> RP[RunExecutionPlan]
  TD --> RP
  IS --> RP
  RS --> RP

  BP --> B[builder 执行器]
  RP --> X[runtime 执行器]
  RC --> D[doctor 报告器]
  AD --> D
  TD --> D
  IS --> D
  RS --> D
```

## 包结构

### `cmd/koda`

职责：

- 定义 cobra 命令和 flags
- 每个命令只调用一次 app 层入口
- 把错误映射成退出码和终端输出

禁止继续承担：

- 决定 assets source
- 决定 custom CA 行为
- 直接拼 docker mounts
- 直接实现 matrix 编排逻辑

### `internal/app`

职责：

- 把 CLI、env、YAML、内建默认值合并成 `ResolvedConfig`
- 生成命令级 `ExecutionPlan`
- 暴露 `PrepareBuild`、`PrepareRun`、`PrepareDoctor` 之类的入口

建议文件：

- `resolve.go`
- `gateway.go`
- `build.go`
- `run.go`
- `doctor.go`
- `matrix.go`

### `internal/assets`

职责：

- 拥有 `AssetsResolution`
- 拥有 provider 实现和 materialization
- 提供纯 resolver 和纯 validator

禁止继续承担：

- 依赖未声明的 runtime 状态做决策
- 修改 config
- 在决策过程中直接打日志

### `internal/cacert`

职责：

- PEM 校验
- digest 计算
- mount path、label、build args 等常量

禁止继续承担：

- 决定 build/runtime 是否注入
- 直接读取 app 配置
- 修改配置里的路径

### `internal/trust`

职责：

- 拥有 `TrustResolution`
- 把 `internal/cacert` 的基础能力适配成 build 面和 runtime 面的决策结果
- 校验 trust 配置和注入行为是否兼容

custom CA 的编排归属应放在这里。

### `internal/builder`

职责：

- 消费 `ImageSpec`
- 构建或复用测试镜像
- 比较镜像身份元数据，例如 custom CA digest label

禁止继续承担：

- 从原始字符串重新解析 custom CA 配置
- 重新读取项目配置来决定 assets 或 runtime 选项

### `internal/runtime`

职责：

- 消费 `RuntimeSpec`
- 执行 start / stop / test / shell / tail
- 管理容器、volume、network

禁止继续承担：

- 重新解释 flags 或 raw config
- 根据 `path` 和 `ref` 再次决定 assets mode
- 根据原始配置字符串再解析 custom CA

### `internal/matrix`

职责：

- 展开矩阵版本
- 管理并发
- 聚合结果
- 把结构化 summary 返回给 `cmd/koda`

## 核心数据模型

### `ResolvedConfig`

`ResolvedConfig` 是唯一的配置合并结果，对外不可变。

```go
type ResolvedConfig struct {
	ProjectRoot string
	ConfigFile  string

	Gateway GatewayInput
	Assets  AssetsInput
	Trust   TrustInput
	Runtime RuntimeInput
	Test    TestInput
	Matrix  MatrixInput
	Plugins PluginInput
	Output  OutputInput

	VersionsDir string
	DockerHost  string
}
```

规则：

- 路径在 resolve 阶段全部归一化成绝对路径
- 所有 deprecated alias 在这里统一归一
- CLI / env / YAML 的优先级在这里终结

### `AssetsResolution`

```go
type AssetsResolution struct {
	Source       assets.Source
	Mode         assets.LocalMode
	KongVersion  string
	Ref          string
	Path         string
	AutoDetected bool
	Reason       string
}
```

规则：

- 这是最终可执行的 assets 决策结果
- runtime 不再修改它
- doctor 直接打印它

### `TrustResolution`

```go
type TrustResolution struct {
	Enabled      bool
	ResolvedPath string
	Digest       string

	Build BuildTrustSpec
	Run   RuntimeTrustSpec

	Reason string
}

type BuildTrustSpec struct {
	ContextPath string
	StagePath   string
	BuildArgs   map[string]string
	Labels      map[string]string
}

type RuntimeTrustSpec struct {
	MountPath string
	Env       map[string]string
}
```

规则：

- PEM 校验和 digest 仍然由 `internal/cacert` 提供
- build/runtime 是否注入由 `internal/trust` 决定
- runtime 和 builder 只消费派生好的 spec

### `ImageSpec`

```go
type ImageSpec struct {
	BaseImage       string
	ResolvedVersion string
	Edition         string
	TestImage       string
	DockerfilePath  string
	Trust           BuildTrustSpec
}
```

规则：

- 镜像复用身份必须包含 custom CA digest
- build 执行器不能再从 config 里回头解析 trust

### `RuntimeSpec`

```go
type RuntimeSpec struct {
	Namespace Namespace
	ProjectRoot string

	Assets AssetsResolution
	Trust  RuntimeTrustSpec

	KongEnv    map[string]string
	Mounts     []MountSpec
	Volumes    []VolumeSpec
	Services   []ServiceSpec
	Operations RuntimeOperationsSpec
}
```

规则：

- runtime 从这个 spec 生成 docker API 结构
- runtime 不再直接检查原始 config 来决定 mounts 和 env

## 命令级计划

### `BuildExecutionPlan`

```go
type BuildExecutionPlan struct {
	Config ResolvedConfig
	Image  ImageSpec
	Trust  TrustResolution
	Checks []BuildCheck
}
```

这个 plan 有意保持轻量。`koda build` 不需要 runtime volume 编排。

### `RunExecutionPlan`

```go
type RunExecutionPlan struct {
	Config  ResolvedConfig
	Assets  AssetsResolution
	Trust   TrustResolution
	Image   ImageSpec
	Runtime RuntimeSpec
	Checks  []RunCheck
}
```

这是最核心的编排对象。`up`、`run`、`shell`、`tail` 都应该能归约成它的子集或者轻量变体。

### `DoctorExecutionPlan`

```go
type DoctorExecutionPlan struct {
	Config  ResolvedConfig
	Assets  AssetsResolution
	Trust   TrustResolution
	Image   ImageSpec
	Runtime RuntimeSpec
	Checks  []DoctorCheck
}
```

`doctor` 必须展示和 `build` / `run` 完全一致的有效决策。

## Custom CA 设计

custom CA 需要从 `runtime.RuntimeConfig.CustomCACert` 逐步升级成一等 trust 配置面。

目标用户模型：

```yaml
trust:
  custom_ca_cert: ./certs/internal-root.pem
```

迁移策略：

1. 保留 `runtime.custom_ca_cert` 作为 deprecated alias
2. 两者统一归一到 `ResolvedConfig.Trust`
3. 在 `doctor` 和命令执行路径中打出 deprecation 提示
4. 经过单独兼容窗口后再移除旧字段

为什么一定要这么做：

- 它会通过 build args 和 labels 影响镜像身份
- 它会通过 mount 和 env 影响运行时行为
- 它本质上不是一个狭义 runtime-only 选项

## Assets 设计

assets 仍然放在 `internal/assets`，但决策契约要再收紧一层。

当前方向应该保留：

- 显式的 `DetectInput` / `DetectResult`
- local mode matrix
- sibling checkout auto-detection

还需要继续收敛的点：

1. 最终生效的 `ref` 和 `path` 要在 resolution 层补全
2. `AssetsResolution` 必须包含最终可执行值
3. `buildLocalProvider` 只能是执行适配器，不能继续做第二轮决策

这意味着 dev alias auto-pin 不能再在 runtime 内静默修正部分状态，而应该由 resolution 层显式产出 pinned 结果。

## Runtime 拆分

`runtime.Environment` 应缩成一个薄执行门面，底下分给更窄的服务。

建议内部执行器：

- `NetworkExecutor`
- `VolumeExecutor`
- `ServiceExecutor`
- `ImageExecutor`
- `OperationExecutor`

例如：

- `prepare runtime volume` 属于 `VolumeExecutor`
- `start postgres` 属于 `ServiceExecutor`
- `run busted` 属于 `OperationExecutor`

迁移期可以暂时保留 `Environment` 作为兼容壳，但它应转成委托，而不是继续累积逻辑。

## Matrix 拆分

把矩阵编排从 `cmd/koda/run.go` 移到 `internal/matrix`。

目标 API 形态：

```go
type Runner interface {
	RunVersion(ctx context.Context, version string) (Result, error)
}

type Coordinator struct {
	Concurrency int
	Runner      Runner
}
```

这些职责必须离开 cobra 命令代码：

- 根据 compatibility range 展开版本
- 并发控制
- 带前缀的结果聚合
- 退出码判断

## 迁移顺序

### Phase 0：先止血

- 修复 plugin server 和当前 runtime 拆分造成的编译问题
- 在 build 重新变绿之前，不再继续搬抽象

### Phase 1：引入 `ResolvedConfig`

- 在 `internal/app` 中集中 CLI / env / YAML 合并
- 统一归一 project path、versions dir、gateway defaults、assets shortcut、trust input
- 去掉 runtime 对 config 的原地修改

### Phase 2：引入 `TrustResolution`

- 新增 `internal/trust`
- 把 custom CA 编排从 runtime 和 builder 入口移出去
- `internal/cacert` 保留为基础能力层

### Phase 3：引入 `AssetsResolution`

- provider 实现仍留在 `internal/assets`
- 最终生效 path/ref 的补全统一放到 resolution
- runtime 改成消费完成态 resolution

### Phase 4：引入 `ImageSpec` 和 `RuntimeSpec`

- builder 改成消费 `ImageSpec`
- runtime 改成消费 `RuntimeSpec`
- 低层执行器不再接触原始 config

### Phase 5：把命令编排收进 `ExecutionPlan`

- 引入 build/run/doctor 的执行计划
- cobra handler 缩成薄包装层

### Phase 6：抽离 matrix 并收缩 `Environment`

- 把 matrix 逻辑移动到 `internal/matrix`
- 用窄执行器替代 `Environment` 的直接大编排

## 测试策略

每个阶段都应该在新的边界上补测试。

1. `ResolvedConfig`：优先级和路径归一化测试
2. `TrustResolution`：deprecated alias、PEM 校验、digest 传播、build/runtime spec 生成测试
3. `AssetsResolution`：显式和隐式 source 选择测试，包括 dev alias pinning
4. `ImageSpec`：custom CA 变化导致镜像身份变化测试
5. `RuntimeSpec`：mount/env/service 组装测试
6. `ExecutionPlan`：命令级步骤选择测试
7. `internal/matrix`：并发和 summary 测试

## 非目标

- 引入一个通用 workflow framework
- 在同一阶段同时改用户可见的 assets 语义
- 在编译基线还没恢复前就重做 plugin server
- 立刻移除兼容 alias

## 第一批要动的文件

按顺序：

1. `cmd/koda/main.go`：先把 `ResolvedConfig` 构造抽到 `internal/app`
2. `internal/runtime/config.go`：去掉 config 原地修改和原始 custom CA 字符串消费
3. `internal/builder/builder.go`：切到 `ImageSpec` / build trust spec 输入
4. `internal/assets/detect.go` 和 `internal/runtime/assets.go`：收敛成唯一最终 `AssetsResolution`
5. `cmd/koda/run.go`：把 matrix 编排移到 `internal/matrix`

## 成功标准

重构完成时，需要满足下面五件事：

1. `build`、`run`、`doctor` 使用完全一致的 assets 和 custom CA 决策
2. builder 和 runtime 执行的是 spec，而不是重新读取 config
3. `runtime.Environment` 不再直接持有全部编排逻辑
4. matrix 行为可以脱离 cobra 单独测试
5. 新增一个资源轴时，只需要新增 `Resolution` 或 `Spec`，而不是在 setup/runtime/debug/builder 再复制一遍决策逻辑