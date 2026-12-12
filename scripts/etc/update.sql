-- ks-scmc MySQL 存量升级脚本（老库执行一次即可，可重复执行）
--
-- 用途：
--   已用旧版 database.sql 初始化过的库，补齐新版本程序依赖的表/列。
--   全新部署请直接用当前 database.sql，不必执行本文件。
--
-- 前提：MySQL/MariaDB；库名默认 ks-scmc（否则修改 USE）。
--
-- 说明：DDL 可能锁表，建议低峰期执行。

USE `ks-scmc`;

-- ---------------------------------------------------------------------
-- user_login_fails：登录失败/锁定（缺表会报 Error 1146）
-- ---------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS `user_login_fails` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '主键ID',
  `user_id` bigint NOT NULL COMMENT '用户ID（关联user_infos表的id）',
  `source` varchar(255) NOT NULL COMMENT '登录来源（如IP地址/客户端标识，用于维度锁定）',
  `fail_cnt` int NOT NULL DEFAULT '0' COMMENT '登录失败次数',
  `lock_until` bigint NOT NULL DEFAULT '0' COMMENT '锁定截止时间（毫秒级时间戳，0表示未锁定）',
  `created_at` bigint NOT NULL DEFAULT '0' COMMENT '创建时间（毫秒级时间戳，GORM自动填充）',
  `updated_at` bigint NOT NULL DEFAULT '0' COMMENT '更新时间（毫秒级时间戳，GORM自动填充）',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin COMMENT='用户登录失败记录表（按用户+来源维度锁定）';

-- ---------------------------------------------------------------------
-- user_sessions：若登录报 Error 1062 Duplicate entry for key 'user_sessions.user_id'
-- 说明线上表被加了「仅 user_id」唯一索引，与仓库 database.sql 不一致（标准结构无该唯一键）。
-- 请先执行：SHOW INDEX FROM `user_sessions`;
-- 确认索引名后删除，例如（名称以实际查询为准）：
--   ALTER TABLE `user_sessions` DROP INDEX `user_id`;
-- ---------------------------------------------------------------------

SET @col_exists := (
  SELECT COUNT(*)
  FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA = DATABASE()
    AND TABLE_NAME = 'image_infos'
    AND COLUMN_NAME = 'binary_hashes'
);
SET @sql := IF(
  @col_exists = 0,
  'ALTER TABLE `image_infos` ADD COLUMN `binary_hashes` longtext COLLATE utf8mb4_bin NULL COMMENT ''镜像签名metadata中的binary_hashes(JSON: path->md5Hex)'' AFTER `sign_path`',
  'SELECT ''skip: image_infos.binary_hashes already exists'' AS info'
);
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;
