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
