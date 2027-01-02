// Package market 是整个系统的数据与时间一等公民底座，负责权威交易日历与交易时段裁定、
// 统一数据质量与溯源契约（DataProvenance）、A 股任意标的多周期前复权 K 线、
// 实时报价共享缓存、分时粒度校验、情绪池计算与统一外部证据（ExternalEvidence）。
//
// 外部数据源协议适配器统一平级组织在 internal/market/provider/* 下；
// 本包不负责个人实盘账户与持仓流水核算（见 internal/portfolio）。
package market
