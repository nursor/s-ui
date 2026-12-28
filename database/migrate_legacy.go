package database

import "log"

// migrateLegacySchema 把本 fork 早期引入的 sui_ 表前缀 / s_ 列前缀 schema
// 迁移到上游(alireza0/s-ui)的裸命名。上游这 10 个月的新代码大量使用裸表名/
// 裸列名的 Raw SQL,保留前缀意味着每次合并都要改写上游查询,因此统一采用上游
// 命名,旧库在首次启动时由这里自动改名。
//
// 只在检测到旧表/旧列时才执行,新装环境一行都不会跑到。FRP 相关表
// (sui_frp_servers/proxies/logs)的表名是模型里显式指定的,不在迁移范围内。
//
// 兼容 MySQL 与 SQLite:gorm Migrator 的 RenameTable/RenameColumn 会按方言
// 生成对应的 ALTER 语句并自动加引号(key/value/desc/group 等保留字安全)。

var legacyTableRenames = []struct{ from, to string }{
	{"sui_settings", "settings"},
	{"sui_tls", "tls"},
	{"sui_inbounds", "inbounds"},
	{"sui_outbounds", "outbounds"},
	{"sui_services", "services"},
	{"sui_endpoints", "endpoints"},
	{"sui_users", "users"},
	{"sui_tokens", "tokens"},
	{"sui_stats", "stats"},
	{"sui_clients", "clients"},
	{"sui_changes", "changes"},
}

// 列改名清单:fork 早期为避开 MySQL 保留字(key/desc/group)而加的 s_ 前缀,
// 统一改回上游默认命名。clients.s_tag 改名为 remark——上游新版已把 Tag 字段
// 换成了 Remark,直接映射过去保住旧数据;AutoMigrate 随后会补齐其余新列。
var legacyColumnRenames = []struct{ table, from, to string }{
	{"settings", "s_key", "key"},
	{"settings", "s_value", "value"},
	{"clients", "s_desc", "desc"},
	{"clients", "s_group", "group"},
	{"clients", "s_tag", "remark"},
	{"changes", "s_key", "key"},
	{"changes", "s_action", "action"},
	{"tokens", "s_desc", "desc"},
	{"inbounds", "s_type", "type"},
	{"outbounds", "s_type", "type"},
	{"endpoints", "s_type", "type"},
}

func migrateLegacySchema() error {
	for _, r := range legacyTableRenames {
		if db.Migrator().HasTable(r.from) && !db.Migrator().HasTable(r.to) {
			if err := db.Migrator().RenameTable(r.from, r.to); err != nil {
				return err
			}
			log.Println("legacy migration: renamed table", r.from, "->", r.to)
		}
	}
	for _, c := range legacyColumnRenames {
		if db.Migrator().HasTable(c.table) &&
			db.Migrator().HasColumn(c.table, c.from) &&
			!db.Migrator().HasColumn(c.table, c.to) {
			if err := db.Migrator().RenameColumn(c.table, c.from, c.to); err != nil {
				return err
			}
			log.Println("legacy migration: renamed column", c.table+"."+c.from, "->", c.to)
		}
	}
	return nil
}
