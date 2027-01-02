// Package infra 提供跨业务包共享的运行时弹性与可观测基础原语，
// 包含统一上海时间（Asia/Shanghai）、有界并发限流池（Pool）、独立依赖熔断器（Breaker）、
// 接口耗时指标注册表（MetricsRegistry）、请求链路 ID 与优雅停机任务排空（TaskDrain）。
//
// 本包不得依赖任何业务域包，禁止向本包堆积无业务边界的杂项工具函数。
package infra
