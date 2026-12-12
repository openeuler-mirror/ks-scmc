-- 审计 Target 映射表（容器 ID→名、镜像 ID→展示串）
-- 与 server.toml 中 [sqlite] path 指向的库文件一致；程序启动时会执行等价 DDL（不用 GORM AutoMigrate）。
-- 用法示例：sqlite3 /var/lib/ks-scmc/data.db < sqlite_audit_mapping.sql

PRAGMA foreign_keys = OFF;
