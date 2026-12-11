// Package audit 审计与风控模块（ 完整落地）：
// - 操作审计（）：变更类 admin 操作（POST/PUT/DELETE）自动落 audit_logs；
// before/after 快照经注册表采集（各模块声明聚合键）；异步落库失败不阻断
// - 安全审计（）：port.Auditor 埋点（登录/解密/导出/权限变更/黑名单变更/
// 取货）——写失败不阻断业务（1.x 纪律）；取货审计含谁/何时/IP/订单（零明文）
// - 风控闸门检查 IP 黑名单与取货密码失败锁。订单和支付限额在创建事务内执行。
// - 访问统计（）：VisitCounter 进程内聚合（阈值 100 批量落库 + cron 每分钟
// 兜底 Flush）——不逐请求写库
//
// 表：audit_logs / security_audit_logs / visit_logs / risk_lock_keys。
package audit
