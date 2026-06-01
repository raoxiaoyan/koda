产品完整性问题（优先级排序）
高优先级

internal/matrix/ 是空壳 — 矩阵逻辑（并发控制、版本范围解析、结果聚合）全部堆在 main.go 里，无法单元测试，也无法扩展。应提取为 Matrix 类型。

Python/JS 插件服务器未实现但已暴露 — koda.yaml 允许配置 type: python，但代码报 "not yet supported"，文档误导用户。应在 setup() 阶段尽早报错或从文档移除。

matrix.db_strategies 字段无效 — 定义了 postgres/cassandra/off 枚举，但矩阵测试始终只跑 postgres。配置字段悬空，要么实现要么删除。

中优先级

资产自动检测逻辑分散 — auto 模式的优先级逻辑分布在 config loader、runtime/environment.go、runtime/assets.go 三处。koda doctor 没有展示"本次将使用哪个 assets source"，调试困难。[DONE]

并发矩阵日志无前缀 — 4 个版本并行时日志交错，没有 [3.9.0] 前缀，排查失败版本费力。

runtime/environment.go 体积过大（~1300行）— PostgresManager、PluginServerManager、AssetManager 的职责混在一起，难以维护。[WIP]

低优先级

构建性能不透明 — 不报告镜像层缓存命中/未命中、资产缓存状态，用户无法判断慢在哪里。

迁移无幂等保障 — Postgres 迁移失败后环境处于半迁移状态，手动恢复麻烦。

