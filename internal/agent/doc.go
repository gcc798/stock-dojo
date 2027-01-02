// Package agent 实现股道研习室的垂直领域 Agent 运行时引擎，包含全局只读单例 Runtime、
// ToolRegistry 统一白名单执行入口、磁盘 SKILL.md 三层渐进式热加载、
// 会话热窗口滚动摘要压缩（ContextManager）与 LLM 调用追踪记录。
//
// 并发约束：Runtime 启动装配后只读，每轮请求状态隔离在局部 RunState 中，多并发零串台。
package agent
