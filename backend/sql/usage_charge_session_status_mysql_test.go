package migrations

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	driver "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func TestMySQLUsageChargeSessionStatusMigration(t *testing.T) {
	dsn := os.Getenv("CLOUD_TEST_MYSQL_ADMIN_DSN")
	if dsn == "" {
		t.Skip("set CLOUD_TEST_MYSQL_ADMIN_DSN for isolated migration regression")
	}
	cfg, err := driver.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cfg.DBName = ""
	owner, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	var nonce [8]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	cfg.DBName = "ci_charge_index_" + hex.EncodeToString(nonce[:])
	if _, err = owner.ExecContext(ctx, "CREATE DATABASE `"+cfg.DBName+"`"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := owner.ExecContext(cleanup, "DROP DATABASE `"+cfg.DBName+"`"); err != nil {
			t.Error(err)
		}
	}()
	db, err := gorm.Open(mysql.Open(cfg.FormatDSN()), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db = db.WithContext(ctx)
	if err = Up(ctx, db); err != nil {
		t.Fatal(err)
	}
	if ok, err := usageChargeSessionStatusIndex(db); err != nil || !ok {
		t.Fatalf("fresh install index: %v, %v", ok, err)
	}
	const migration = "migrations/20261129_00_usage_charge_session_status.sql"
	exec := func(q string, args ...any) {
		t.Helper()
		if err := db.Exec(q, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec("DELETE FROM backend_schema_migrations WHERE name=?", migration)
	exec("ALTER TABLE usage_charges DROP INDEX ix_usage_charges_session_status, ADD INDEX ix_usage_charges_session_status (status, session_id)")
	if err = Up(ctx, db); err == nil || !strings.Contains(err.Error(), "exists but is not") {
		t.Fatalf("wrong index should require operator action: %v", err)
	}
	if err = Ready(ctx, db); err == nil || !strings.Contains(err.Error(), migration) {
		t.Fatalf("wrong index should not mark migration applied: %v", err)
	}
	exec("ALTER TABLE usage_charges DROP INDEX ix_usage_charges_session_status, ADD INDEX ix_usage_charges_session_status (session_id, status)")
	indexID := func() uint64 {
		t.Helper()
		var id uint64
		q := `SELECT i.index_id FROM information_schema.innodb_indexes i JOIN information_schema.innodb_tables t USING(table_id)
			WHERE t.name=CONCAT(DATABASE(), '/usage_charges') AND i.name='ix_usage_charges_session_status'`
		if err := db.Raw(q).Scan(&id).Error; err != nil || id == 0 {
			t.Fatalf("cannot identify the index: %d, %v", id, err)
		}
		return id
	}
	before := indexID()
	for range 2 {
		if err = Up(ctx, db); err != nil {
			t.Fatal(err)
		}
		if err = Ready(ctx, db); err != nil {
			t.Fatal(err)
		}
		if got := indexID(); got != before {
			t.Fatalf("operator-created index was rebuilt: %d -> %d", before, got)
		}
	}
}
