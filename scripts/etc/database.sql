CREATE DATABASE IF NOT EXISTS `ks-scmc`
CHARACTER SET utf8mb4 COLLATE utf8mb4_bin ;	-- utf8mb4_0900_ai_ci utf8_general_ci

USE `ks-scmc`;

CREATE TABLE IF NOT EXISTS `user_infos` (
  `id` bigint(20) unsigned NOT NULL AUTO_INCREMENT,
  `username` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
  `real_name` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
  `password_en` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
  `is_active` tinyint(1) NOT NULL DEFAULT '0',
  `is_editable` tinyint(1) NOT NULL DEFAULT '0',
  `role_id` int(10) NOT NULL DEFAULT '0',
  `fail_cnt` int(10) NOT NULL DEFAULT '0' COMMENT '登陆失败次数',
  `lock_until` bigint(20) NOT NULL DEFAULT '0' COMMENT '登陆解锁时间, 0表示未锁定',
  `created_at` bigint(20) NOT NULL DEFAULT '0',
  `updated_at` bigint(20) NOT NULL DEFAULT '0',
  PRIMARY KEY (`id`),
  UNIQUE KEY `username` (`username`),
  KEY `role_id` (`role_id`)
) ENGINE=InnoDB AUTO_INCREMENT=1000 DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin ;

CREATE TABLE IF NOT EXISTS `user_roles` (
  `id` bigint(20) unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
  `is_editable` tinyint(1) NOT NULL DEFAULT '0',
  `perms_json` text COLLATE utf8mb4_bin  NOT NULL COMMENT '权限数组 用JSON形式保存 [{"id":1, "name":"NODE", "read":1, "write":0}, ...]',
  `created_at` bigint(20) NOT NULL DEFAULT '0',
  `updated_at` bigint(20) NOT NULL DEFAULT '0',
  PRIMARY KEY (`id`),
  UNIQUE KEY `name` (`name`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin ;

CREATE TABLE IF NOT EXISTS `user_sessions` (
  `id` bigint(20) unsigned NOT NULL AUTO_INCREMENT,
  `user_id` bigint(20) unsigned NOT NULL,
  `session_key` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
  `source` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
  `expired_at` bigint(20) NOT NULL DEFAULT '0',
  `created_at` bigint(20) NOT NULL DEFAULT '0',
  `updated_at` bigint(20) NOT NULL DEFAULT '0',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin ;

CREATE TABLE IF NOT EXISTS `node_infos` (
  `id` bigint(20) unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
  `address` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
  `comment` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
  `unread_warn` bigint(20) NOT NULL DEFAULT '0' COMMENT '未读告警消息计数 ',
  `cpu_limit` decimal(10,1) NOT NULL DEFAULT '0.0' COMMENT 'CPU核心数',
  `memory_limit` decimal(20,1) NOT NULL DEFAULT '0.0' COMMENT '内存使用 单位MB',
  `disk_limit` decimal(20,1) NOT NULL DEFAULT '0.0' COMMENT '磁盘使用 单位MB',
  `deleted` tinyint(4) NOT NULL DEFAULT '0' COMMENT '删除标记位 0:未删除',
  `uuid` varchar(255) NOT NULL DEFAULT '' COMMENT '节点添加/删除时使用, 防止节点被不同集群的controller服务添加',
  `created_at` bigint(20) NOT NULL DEFAULT '0',
  `updated_at` bigint(20) NOT NULL DEFAULT '0',
  PRIMARY KEY (`id`),
  UNIQUE KEY `name` (`name`),
  UNIQUE KEY `address` (`address`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin ;

CREATE TABLE IF NOT EXISTS `image_infos` (
  `id` bigint(20) unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(255) COLLATE utf8mb4_bin  NOT NULL DEFAULT '',
