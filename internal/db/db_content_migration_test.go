package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

// TestInitDB_addsContentColumnsToLegacyRelayLogs 守住改前库的升级路径:
// 老库的 relay_logs 没有 content_kind / session_fingerprint, 启动时的 AutoMigrate
// 必须用 ALTER TABLE ADD COLUMN 补上(而不是重建表), 且历史行读出来是空串——
// 空串按 full 解释, 老日志因此在面板里仍显示完整正文。
//
// 线上那张表有 6.5G, 一旦走成"重建表"就是灾难, 所以这条路径值得有回归测试。
func TestInitDB_addsContentColumnsToLegacyRelayLogs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")

	// 用原生 SQL 造一张"改前形态"的表: 只有少数几列, 并预置一行历史日志。
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := raw.Exec(`CREATE TABLE relay_logs (
		id INTEGER PRIMARY KEY,
		time INTEGER,
		request_content TEXT,
		response_content TEXT
	)`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO relay_logs (id, time, request_content, response_content)
		VALUES (1, 1700000000, 'old-body', 'old-resp')`); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	if err := InitDB("sqlite", path, false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() { _ = Close() })

	for _, column := range []string{"content_kind", "session_fingerprint"} {
		if !db.Migrator().HasColumn(&model.RelayLog{}, column) {
			t.Fatalf("column %q should be added by AutoMigrate", column)
		}
	}

	var row model.RelayLog
	if err := db.First(&row, 1).Error; err != nil {
		t.Fatalf("load legacy row: %v", err)
	}
	if row.RequestContent != "old-body" || row.ResponseContent != "old-resp" {
		t.Errorf("legacy content = %q/%q, want old-body/old-resp", row.RequestContent, row.ResponseContent)
	}
	if row.ContentKind != "" {
		t.Errorf("legacy row content_kind = %q, want empty (interpreted as full)", row.ContentKind)
	}
	if row.SessionFingerprint != "" {
		t.Errorf("legacy row fingerprint = %q, want empty", row.SessionFingerprint)
	}
}
