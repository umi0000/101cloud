package catalog

import (
	"reflect"
	"slices"
	"testing"

	"101cloud/backend/internal/platform"
)

func TestMySQLQuoteDiskQuotaBreakdown(t *testing.T) {
	ctx, root := openCatalogMySQL(t, "ci_quote_disk_")
	db := root.WithContext(ctx).Begin()
	if db.Error != nil {
		t.Fatal(db.Error)
	}
	t.Cleanup(func() { db.Rollback() })
	for _, stmt := range []string{
		`CREATE TEMPORARY TABLE instances (id BIGINT PRIMARY KEY,user_id BIGINT,node_id BIGINT,logical_name VARCHAR(128),vcpus BIGINT,memory_bytes BIGINT,disk_bytes BIGINT,desired_state VARCHAR(24),observed_state VARCHAR(24),provisioning_state VARCHAR(24),incus_uuid VARCHAR(40),incus_config_snapshot JSON,creation_failed_at DATETIME(6),deleted_at DATETIME(6))`,
		`CREATE TEMPORARY TABLE user_limits (user_id BIGINT PRIMARY KEY,max_instances BIGINT,max_vcpus BIGINT,max_memory_bytes BIGINT,max_disk_bytes BIGINT,max_gpu_allocations BIGINT)`,
		`CREATE TEMPORARY TABLE gpu_allocations (user_id BIGINT,active_slot BIGINT)`,
		`CREATE TEMPORARY TABLE credit_accounts (user_id BIGINT)`,
		`CREATE TEMPORARY TABLE nodes (id BIGINT PRIMARY KEY,administrative_state VARCHAR(20),health VARCHAR(20),connection_verified_at DATETIME(6),resources_sampled_at DATETIME(6),allocatable_vcpus BIGINT,allocatable_memory_bytes BIGINT,allocatable_disk_bytes BIGINT,deleted_at DATETIME(6))`,
		`CREATE TEMPORARY TABLE ip_addresses (network_pool_id BIGINT,status VARCHAR(20))`,
		`INSERT INTO user_limits VALUES(1,20,20,100,9007199254741010,0)`,
		`INSERT INTO nodes VALUES(1,'active','online',NOW(6),NOW(6),20,100,9007199254741060,NULL)`,
		`INSERT INTO ip_addresses VALUES(1,'available')`,
		`INSERT INTO instances VALUES
			(1,1,1,'owner-running',1,1,10,'running','running','ready',NULL,NULL,NULL,NULL),
			(2,1,1,'owner-failed',1,1,9007199254740993,'deleted','error','failed',NULL,NULL,NOW(6),NULL),
			(3,1,1,'released',1,1,30,'deleted','error','failed',NULL,JSON_OBJECT('creation_reservations_released',true),NOW(6),NULL),
			(4,1,1,'deleted',1,1,40,'deleted','deleted','failed',NULL,NULL,NOW(6),NOW(6)),
			(5,2,1,'neighbor',1,1,50,'deleted','error','failed','retained-uuid',JSON_OBJECT('creation_reservations_released',true),NULL,NULL)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}

	a := platform.New(db, platform.Config{})
	spec := CreateElasticSpec{Resources: Resources{VCPUs: 1, MemoryBytes: "1", DiskBytes: "20"}}
	reasons, nodeDisk, err := quoteAvailability(ctx, db, a, spec, &ValidatedSpec{Network: platform.Row{"node_id": uint64(1), "network_pool_id": uint64(1)}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(reasons, "insufficient_disk_bytes") || !reflect.DeepEqual(nodeDisk, platform.Row{
		"used_bytes": "9007199254741053", "active_bytes": "10", "failed_awaiting_reclaim_bytes": "9007199254741043", "limit_bytes": "9007199254741060", "available_bytes": "7", "requested_bytes": "20",
	}) {
		t.Fatalf("unexpected shared-node quote: %v, %#v", reasons, nodeDisk)
	}
	q := platform.Row{"blocking_reasons": reasons}
	if err := quoteUserEligibility(ctx, db, a, 1, spec, q); err != nil {
		t.Fatal(err)
	}
	want := platform.Row{
		"used_bytes": "9007199254741003", "active_bytes": "10", "failed_awaiting_reclaim_bytes": "9007199254740993", "limit_bytes": "9007199254741010", "available_bytes": "7", "requested_bytes": "20",
		"instances": []platform.FailedDiskQuotaInstance{{ID: "2", Name: "owner-failed", DiskBytes: "9007199254740993"}},
	}
	if !slices.Contains(q["blocking_reasons"].([]string), "quota_exceeded_disk_bytes") || q["admissible"] != false || !reflect.DeepEqual(q["disk_quota"], want) {
		t.Fatalf("unexpected owner quote: %#v", q)
	}
}
