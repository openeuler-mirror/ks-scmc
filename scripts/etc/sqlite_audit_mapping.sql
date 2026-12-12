-- 审计 Target 映射表（容器 ID→名、镜像 ID→展示串）
-- 与 server.toml 中 [sqlite] path 指向的库文件一致；程序启动时会执行等价 DDL（不用 GORM AutoMigrate）。
-- 用法示例：sqlite3 /var/lib/ks-scmc/data.db < sqlite_audit_mapping.sql

PRAGMA foreign_keys = OFF;

CREATE TABLE IF NOT EXISTS `runtime_audit_container_names` (
  `node_id` integer NOT NULL,
  `container_id` text NOT NULL,
  `container_name` text NOT NULL DEFAULT '',
  `is_deleted` integer NOT NULL DEFAULT 0,
  `deleted_at` integer NOT NULL DEFAULT 0,
  `created_at` integer NOT NULL DEFAULT 0,
  `updated_at` integer NOT NULL DEFAULT 0,
  PRIMARY KEY (`node_id`, `container_id`)
);

CREATE INDEX IF NOT EXISTS `idx_runtime_audit_container_deleted`
  ON `runtime_audit_container_names` (`is_deleted`, `deleted_at`);

CREATE TABLE IF NOT EXISTS `runtime_audit_image_targets` (
  `image_id` integer NOT NULL,
  `display` text NOT NULL DEFAULT '',
  `is_deleted` integer NOT NULL DEFAULT 0,
  `deleted_at` integer NOT NULL DEFAULT 0,
  `created_at` integer NOT NULL DEFAULT 0,
  `updated_at` integer NOT NULL DEFAULT 0,
  PRIMARY KEY (`image_id`)
);
